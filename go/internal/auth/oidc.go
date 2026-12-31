package auth

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"math"
	"math/big"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rsxdalv/pository/go/internal/js"
)

const (
	jwksURI = "https://token.actions.githubusercontent.com/.well-known/jwks"
	issuer  = "https://token.actions.githubusercontent.com"
)

// Verifier checks GitHub Actions OIDC tokens.
type Verifier struct {
	client *http.Client

	mu            sync.Mutex
	loading       map[string]*keyLoad
	cache         map[string]cachedKey
	cacheOrder    []string
	intervalStart time.Time
	used          int
}

// keyLoad is a fetch other requests for the same key id can wait for, as
// jwks-rsa's cache does.
type keyLoad struct {
	done chan struct{}
	key  jwk
	err  error
}

type cachedKey struct {
	key     jwk
	expires time.Time
}

type jwk struct {
	kid, kty string
	rsa      *rsa.PublicKey
}

// NewVerifier returns a verifier with its own key cache.
func NewVerifier() *Verifier {
	t := http.DefaultTransport.(*http.Transport).Clone()
	// Node ignores HTTPS_PROXY unless NODE_USE_ENV_PROXY=1.
	if os.Getenv("NODE_USE_ENV_PROXY") != "1" {
		t.Proxy = nil
	}
	return &Verifier{
		client:        &http.Client{Transport: t, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cache:         map[string]cachedKey{},
		loading:       map[string]*keyLoad{},
		intervalStart: time.Now(),
	}
}

var reJWS = regexp.MustCompile(`^[a-zA-Z0-9\-_]+\.[a-zA-Z0-9\-_]+\.[a-zA-Z0-9\-_]*$`)

// b64 decodes base64url the way Buffer.from(s, "base64") does: leniently.
func b64(s string) []byte {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '-':
			return '+'
		case r == '_':
			return '/'
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '+', r == '/':
			return r
		}
		return -1
	}, s)
	if len(s)%4 == 1 {
		s = s[:len(s)-1]
	}
	b, _ := base64.RawStdEncoding.DecodeString(s)
	return b
}

// Verify returns the token's claims; the error text matches jsonwebtoken's.
func (v *Verifier) Verify(token, audience string) (*js.Object, error) {
	if token == "" {
		return nil, errors.New("jwt must be provided")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("jwt malformed")
	}
	if !reJWS.MatchString(token) {
		return nil, errors.New("invalid token")
	}
	hv, err := js.Parse([]byte(js.DecodeLatin1(string(b64(parts[0])))))
	if err != nil || !js.Truthy(hv) {
		return nil, errors.New("invalid token")
	}
	header, _ := hv.(*js.Object)
	if header == nil {
		header = js.New()
	}
	payloadText := js.DecodeUTF8(b64(parts[1]))
	pv, perr := js.Parse([]byte(payloadText))
	if perr != nil && header.Val("typ") == any("JWT") {
		return nil, errors.New("Unexpected token in JSON")
	}
	claims, _ := pv.(*js.Object)
	if claims == nil {
		claims = js.New()
	}

	var kid *string
	if k, ok := header.Get("kid"); ok && k != nil {
		s := js.ToString(k)
		kid = &s
	}
	key, err := v.signingKey(kid)
	if err != nil {
		return nil, errors.New("error in secret or public key callback: " + err.Error())
	}
	if js.Trim(parts[2]) == "" {
		return nil, errors.New("jwt signature is required")
	}
	if header.Val("alg") != any("RS256") {
		return nil, errors.New("invalid algorithm")
	}
	if key.rsa == nil {
		return nil, errors.New(`"alg" parameter for "` + strings.ToLower(key.kty) + `" key type must be one of: ES256, ES384, ES512.`)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig := b64(parts[2])
	if len(sig) < key.rsa.Size() {
		sig = append(make([]byte, key.rsa.Size()-len(sig)), sig...)
	}
	if rsa.VerifyPKCS1v15(key.rsa, crypto.SHA256, sum[:], sig) != nil {
		return nil, errors.New("invalid signature")
	}

	now := math.Floor(float64(time.Now().UnixMilli()) / 1000)
	if nbf, ok := claims.Get("nbf"); ok {
		n, isNum := nbf.(float64)
		if !isNum {
			return nil, errors.New("invalid nbf value")
		}
		if n > now {
			return nil, errors.New("jwt not active")
		}
	}
	if exp, ok := claims.Get("exp"); ok {
		e, isNum := exp.(float64)
		if !isNum {
			return nil, errors.New("invalid exp value")
		}
		if now >= e {
			return nil, errors.New("jwt expired")
		}
	}
	if audience != "" {
		targets, ok := claims.Val("aud").([]any)
		if !ok {
			targets = []any{claims.Val("aud")}
		}
		match := false
		for _, t := range targets {
			if s, ok := t.(string); ok && s == audience {
				match = true
			}
		}
		if !match {
			return nil, errors.New("jwt audience invalid. expected: " + audience)
		}
	}
	if claims.Val("iss") != any(issuer) {
		return nil, errors.New("jwt issuer invalid. expected: " + issuer)
	}
	return claims, nil
}

// signingKey caches up to 5 keys for 10 minutes and fetches at most 10 times a
// minute, like the jwks-rsa options in oidc-auth.ts.
func (v *Verifier) signingKey(kid *string) (jwk, error) {
	cacheKey := "\x00"
	if kid != nil {
		cacheKey = *kid
	}
	v.mu.Lock()
	if c, ok := v.cache[cacheKey]; ok && time.Now().Before(c.expires) {
		v.mu.Unlock()
		return c.key, nil
	}
	if l, ok := v.loading[cacheKey]; ok {
		v.mu.Unlock()
		<-l.done
		return l.key, l.err
	}
	l := &keyLoad{done: make(chan struct{}), err: errors.New("signing key lookup failed")}
	v.loading[cacheKey] = l
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		delete(v.loading, cacheKey)
		if l.err == nil {
			v.store(cacheKey, l.key)
		}
		v.mu.Unlock()
		close(l.done)
	}()
	l.key, l.err = v.load(kid)
	return l.key, l.err
}

// store caches a key. v.mu must be held.
func (v *Verifier) store(cacheKey string, k jwk) {
	if _, ok := v.cache[cacheKey]; !ok {
		v.cacheOrder = append(v.cacheOrder, cacheKey)
		if len(v.cacheOrder) > 5 {
			delete(v.cache, v.cacheOrder[0])
			v.cacheOrder = v.cacheOrder[1:]
		}
	}
	v.cache[cacheKey] = cachedKey{k, time.Now().Add(10 * time.Minute)}
}

// load fetches the key set, within the rate limit, and picks a key.
func (v *Verifier) load(kid *string) (jwk, error) {
	v.mu.Lock()
	if time.Since(v.intervalStart) >= time.Minute {
		v.intervalStart, v.used = time.Now(), 0
	}
	if v.used >= 10 {
		v.mu.Unlock()
		return jwk{}, errors.New("Too many requests to the JWKS endpoint")
	}
	v.used++
	v.mu.Unlock()

	keys, err := v.fetch()
	if err != nil {
		return jwk{}, err
	}
	if kid == nil && len(keys) > 1 {
		return jwk{}, errors.New("No KID specified and JWKS endpoint returned more than 1 key")
	}
	for _, k := range keys {
		if kid == nil || k.kid == *kid {
			return k, nil
		}
	}
	name := "undefined"
	if kid != nil {
		name = *kid
	}
	return jwk{}, errors.New("Unable to find a signing key that matches '" + name + "'")
}

func (v *Verifier) fetch() ([]jwk, error) {
	res, err := v.client.Get(jwksURI)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, errors.New(http.StatusText(res.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	doc, err := js.Parse(body)
	if err != nil {
		return nil, err
	}
	obj, _ := doc.(*js.Object)
	list, _ := obj.Val("keys").([]any)
	if len(list) == 0 {
		return nil, errors.New("The JWKS endpoint did not contain any keys")
	}
	var keys []jwk
	for _, e := range list {
		o, ok := e.(*js.Object)
		if !ok {
			continue
		}
		if use, ok := o.Get("use"); ok && use != any("sig") {
			continue
		}
		k := jwk{kid: o.Str("kid"), kty: o.Str("kty")}
		switch k.kty {
		case "RSA":
			if alg := o.Str("alg"); alg != "" && alg != "RS256" && alg != "RS384" && alg != "RS512" &&
				alg != "PS256" && alg != "PS384" && alg != "PS512" {
				continue
			}
			n, e := b64(o.Str("n")), new(big.Int).SetBytes(b64(o.Str("e")))
			if len(n) == 0 || !e.IsInt64() || e.Int64() < 3 || o.Str("d") != "" {
				continue
			}
			k.rsa = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(e.Int64())}
		case "EC", "OKP":
		default:
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, errors.New("The JWKS endpoint did not contain any signing keys")
	}
	return keys, nil
}
