package store

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
)

// Keys is the API key store (api-keys.json).
type Keys struct {
	path     string
	adminKey string

	mu    sync.Mutex
	store *js.Object

	// argon2 takes 64 MiB per verification; node-argon2 is bounded by libuv's
	// four worker threads, so do the same.
	argon chan struct{}
}

// NewKeys loads the key file if it exists.
func NewKeys(path, adminKey string) (*Keys, error) {
	k := &Keys{path: path, adminKey: adminKey, store: js.New("keys", []any{}), argon: make(chan struct{}, 4)}
	if exists(path) {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		v, err := js.Parse([]byte(js.DecodeUTF8(data)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if o, ok := v.(*js.Object); ok {
			k.store = o
		}
	}
	return k, nil
}

func (k *Keys) entries() ([]any, error) {
	a, ok := k.store.Val("keys").([]any)
	if !ok {
		return nil, typeError("this.store.keys is not iterable")
	}
	return a, nil
}

func (k *Keys) save() error { return writeJSON(k.path, k.store) }

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// HashKey produces a node-argon2 compatible argon2id hash with its defaults.
func HashKey(key string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	sum := argon2.IDKey([]byte(key), salt, 3, 65536, 4, 32)
	b64 := base64.RawStdEncoding
	return "$argon2id$v=19$m=65536,t=3,p=4$" + b64.EncodeToString(salt) + "$" + b64.EncodeToString(sum), nil
}

// VerifyHash checks key against a PHC-format argon2id or argon2i hash.
func VerifyHash(encoded, key string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) < 5 || parts[0] != "" {
		return false
	}
	variant := parts[1]
	i := 2
	if v, ok := strings.CutPrefix(parts[i], "v="); ok {
		if v != "19" {
			return false
		}
		i++
	}
	if len(parts) != i+3 {
		return false
	}
	params := map[string]uint64{}
	for _, kv := range strings.Split(parts[i], ",") {
		name, val, ok := strings.Cut(kv, "=")
		if !ok {
			return false
		}
		if n, err := strconv.ParseUint(val, 10, 32); err == nil {
			params[name] = n
		}
	}
	m, t, p := params["m"], params["t"], params["p"]
	// Bounds keep a damaged file from exhausting memory or panicking.
	if t < 1 || t > 1000 || p < 1 || p > 255 || m < 8*p || m > 1<<21 {
		return false
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(strings.TrimRight(parts[i+1], "="))
	want, err2 := b64.DecodeString(strings.TrimRight(parts[i+2], "="))
	if err1 != nil || err2 != nil || len(salt) < 8 || len(want) < 4 || len(want) > 1024 {
		return false
	}
	var got []byte
	switch variant {
	case "argon2id":
		got = argon2.IDKey([]byte(key), salt, uint32(t), uint32(m), uint8(p), uint32(len(want)))
	case "argon2i":
		got = argon2.Key([]byte(key), salt, uint32(t), uint32(m), uint8(p), uint32(len(want)))
	default:
		return false // argon2d is not available; Pository never writes it
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// withArgon bounds concurrent argon2 runs and returns each one's memory before
// the next starts. Left to the garbage collector, finished 64 MiB buffers pile
// up, which small ARM devices cannot afford.
func (k *Keys) withArgon(f func()) {
	k.argon <- struct{}{}
	defer func() { <-k.argon }()
	f()
	debug.FreeOSMemory()
}

// Create adds a key. description and scope are stored as sent; pass
// logx.Undefined to leave them out.
func (k *Keys) Create(role, description, scope any) (id, key string, err error) {
	if id, err = randomHex(8); err != nil {
		return
	}
	if key, err = randomHex(32); err != nil {
		return
	}
	var hash string
	k.withArgon(func() { hash, err = HashKey(key) })
	if err != nil {
		return
	}
	entry := js.New("id", id, "hash", hash, "role", role)
	if scope != logx.Undefined {
		entry.Set("scope", scope)
	}
	entry.Set("createdAt", logx.ISOTime(time.Now()))
	if description != logx.Undefined {
		entry.Set("description", description)
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	a, err := k.entries()
	if err != nil {
		return
	}
	k.store.Set("keys", append(a, entry))
	err = k.save()
	return
}

// Validate returns a copy of the matching key, or nil.
func (k *Keys) Validate(key string) (*js.Object, error) {
	if k.adminKey != "" && subtle.ConstantTimeCompare([]byte(key), []byte(k.adminKey)) == 1 {
		return js.New(
			"id", "admin",
			"hash", "",
			"role", "admin",
			"createdAt", logx.ISOTime(time.Now()),
			"description", "Bootstrap admin key",
		), nil
	}
	k.mu.Lock()
	a, err := k.entries()
	a = append([]any(nil), a...)
	k.mu.Unlock()
	if err != nil {
		return nil, err
	}
	for _, e := range a {
		entry, ok := e.(*js.Object)
		if !ok {
			return nil, typeError("Cannot read properties of null (reading 'hash')")
		}
		k.mu.Lock()
		hash := entry.Str("hash")
		k.mu.Unlock()
		k.withArgon(func() { ok = VerifyHash(hash, key) })
		if !ok {
			continue
		}
		k.mu.Lock()
		entry.Set("lastUsed", logx.ISOTime(time.Now()))
		err := k.save()
		out := entry.Clone()
		k.mu.Unlock()
		if err != nil {
			continue // as in the TypeScript, an unwritable file rejects the key
		}
		return out, nil
	}
	return nil, nil
}

// Delete removes a key by id.
func (k *Keys) Delete(id string) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	a, err := k.entries()
	if err != nil {
		return false, err
	}
	for i, e := range a {
		if entry, ok := e.(*js.Object); ok && entry.Val("id") == any(id) {
			k.store.Set("keys", append(a[:i:i], a[i+1:]...))
			return true, k.save()
		}
	}
	return false, nil
}

// List returns every key without its hash.
func (k *Keys) List() ([]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	a, err := k.entries()
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, e := range a {
		entry, ok := e.(*js.Object)
		if !ok {
			return nil, typeError("Cannot destructure property 'hash' of 'k' as it is null.")
		}
		c := entry.Clone()
		c.Delete("hash")
		out = append(out, c)
	}
	return out, nil
}

var roleLevel = map[string]int{"admin": 3, "write": 2, "read": 1}

// HasPermission mirrors ApiKeyService.hasPermission, including how it treats
// empty values and unfamiliar roles.
func HasPermission(key *js.Object, required, repo, distribution string) (bool, error) {
	role := "undefined"
	if v, ok := key.Get("role"); ok {
		role = js.ToString(v)
	}
	if level, known := roleLevel[role]; known && level < roleLevel[required] {
		return false, nil
	}
	scope, _ := key.Val("scope").(*js.Object)
	if scope == nil {
		return true, nil
	}
	for _, c := range []struct{ value, field string }{{repo, "repos"}, {distribution, "distributions"}} {
		list := scope.Val(c.field)
		if c.value == "" || !js.Truthy(list) {
			continue
		}
		ok, err := js.Includes(list, c.value, "keyData.scope."+c.field)
		if err != nil {
			return false, typeError(err.Error())
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}
