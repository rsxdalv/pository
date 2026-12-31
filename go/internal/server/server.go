// Package server is the HTTP API, apt repository and metrics of Pository,
// behaving like the Fastify application in src/.
package server

import (
	"io"
	"math"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rsxdalv/pository/go/internal/auth"
	"github.com/rsxdalv/pository/go/internal/config"
	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
	"github.com/rsxdalv/pository/go/internal/store"
)

// Version is reported by GET /api/v1/info. It must match package.json; a test
// checks that, and build.sh sets it with -ldflags.
var Version = "0.6.1"

// Server implements http.Handler.
type Server struct {
	cfg       *config.Config
	log       *logx.Logger
	keys      *store.Keys
	storage   *store.Storage
	overrides *store.Overrides
	oidc      *auth.Verifier

	routes  []*route
	options *route
	trust   trustFunc
	limiter *limiter
	metrics *metrics
	apt     *aptCache

	// MappedIPv4 reports IPv4 peers as ::ffff:a.b.c.d, as Node does on a
	// dual-stack "::" socket.
	MappedIPv4 bool

	failMu   sync.Mutex
	failures map[string]*authFailure

	// writes serialises changes to stored packages.
	writes sync.Mutex
}

type authFailure struct {
	count   int
	resetAt time.Time
}

// New wires the services up exactly as src/index.ts does.
func New(cfg *config.Config, log *logx.Logger) (*Server, error) {
	keys, err := store.NewKeys(cfg.APIKeysPath(), cfg.AdminKey())
	if err != nil {
		return nil, err
	}
	storage, err := store.NewStorage(cfg.DataRoot())
	if err != nil {
		return nil, err
	}
	overrides, err := store.LoadOverrides(filepath.Join(filepath.Dir(cfg.APIKeysPath()), "oidc-overrides.json"))
	if err != nil {
		return nil, err
	}
	trust, err := compileTrust(cfg.Value("trustProxy"))
	if err != nil {
		return nil, err
	}
	max := 1000.0 // @fastify/rate-limit's default when max is not a number
	if n, ok := cfg.Value("rateLimitMax").(float64); ok && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 {
		max = math.Trunc(n)
	}
	s := &Server{
		cfg: cfg, log: log, keys: keys, storage: storage, overrides: overrides,
		oidc:     auth.NewVerifier(),
		trust:    trust,
		limiter:  newLimiter(max, time.Minute, 5000),
		metrics:  newMetrics(),
		apt:      &aptCache{entries: map[string]*aptEntry{}},
		failures: map[string]*authFailure{},
	}
	s.registerRoutes()
	return s, nil
}

// Backfill hashes packages that predate upload-time MD5s.
func (s *Server) Backfill() {
	defer func() {
		if p := recover(); p != nil {
			s.log.Warn("md5 backfill failed", "error", "panic")
		}
	}()
	if err := s.storage.BackfillMd5(); err != nil {
		s.log.Warn("md5 backfill failed", "error", "Error: "+err.Error())
	}
}

// request carries one exchange through the pipeline.
type request struct {
	s *Server
	w http.ResponseWriter
	r *http.Request

	method string
	url    string // raw request target
	params map[string]string
	query  map[string]any
	ip     string
	is404  bool

	apiKey *js.Object
	claims *js.Object
	sso    *auth.SSOIdentity

	body      any
	hasBody   bool
	multipart bool

	status  int
	sent    bool
	started time.Time
	bytes   float64
	upload  bool
}

// nodeMethods is http.METHODS. Node's parser answers anything else with a 400
// before the application sees it; without this, made-up method names would
// pile up as metrics labels.
var nodeMethods = func() map[string]bool {
	m := map[string]bool{}
	for _, v := range strings.Fields("ACL BIND CHECKOUT CONNECT COPY DELETE GET HEAD LINK LOCK M-SEARCH MERGE " +
		"MKACTIVITY MKCALENDAR MKCOL MOVE NOTIFY OPTIONS PATCH POST PROPFIND PROPPATCH PURGE PUT QUERY REBIND " +
		"REPORT SEARCH SOURCE SUBSCRIBE TRACE UNBIND UNLINK UNLOCK UNSUBSCRIBE") {
		m[v] = true
	}
	return m
}()

var bodyMethods = map[string]bool{"POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}

// ServeHTTP runs CORS, authentication, body parsing, the route's permission
// check, the rate limit and the handler, in Fastify's order.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !nodeMethods[r.Method] {
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(400)
		return
	}
	raw := js.DecodeLatin1(r.RequestURI)
	t, err := splitURL(r.RequestURI)
	if err != nil {
		body := js.Stringify(js.New(
			"error", "Bad Request",
			"code", "FST_ERR_BAD_URL",
			"message", "'"+raw+"' is not a valid url component",
			"statusCode", 400,
		))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(400)
		_, _ = w.Write(body)
		return
	}

	c := &request{s: s, w: w, r: r, method: r.Method, url: raw, ip: s.clientIP(r), query: parseQuery(t.query)}
	// Answer before the request body has been read, as Node does.
	_ = http.NewResponseController(w).EnableFullDuplex()
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			s.log.Error("panic", "error", js.ToString(toMessage(p)))
			if !c.sent {
				c.fail(500, "", "Internal Server Error")
			}
		}
		s.onResponse(c)
		s.drain(c)
	}()

	var rt *route
	if r.Method == "OPTIONS" {
		rt = s.options
	} else {
		rt, c.params = s.match(r.Method, t)
	}
	c.is404 = rt == nil

	if s.cors(c) {
		return
	}
	c.started = time.Now()

	if !c.is404 && !isPublicPath(raw) && !s.authenticate(c) {
		return
	}
	if bodyMethods[r.Method] && !s.parseBody(c) {
		return
	}
	if rt == nil {
		if !s.serveStatic(c) {
			c.notFound()
		}
		return
	}
	if rt.pre != nil && !rt.pre(c) {
		return
	}
	if !rt.unlimited && !isPublicPath(raw) && !s.rateLimit(c) {
		return
	}
	rt.handle(c)
}

func toMessage(p any) any {
	if err, ok := p.(error); ok {
		return err.Error()
	}
	if s, ok := p.(string); ok {
		return s
	}
	return "unknown"
}

// drain consumes what is left of the request body after the response is out,
// so a client still uploading gets to read it.
func (s *Server) drain(c *request) {
	if c.r.Body == nil || c.r.ContentLength == 0 || c.r.Header.Get("Expect") != "" {
		return
	}
	_ = http.NewResponseController(c.w).Flush()
	limit := s.cfg.MaxUploadSize()
	if !(limit > 0 && limit < 1<<40) {
		limit = 100 << 20
	}
	_, _ = io.CopyN(io.Discard, c.r.Body, int64(limit)+1<<20)
}

func pathOnly(url string) string {
	p, _, _ := strings.Cut(url, "?")
	return p
}

// isPublicPath lists what bypasses authentication and rate limiting.
func isPublicPath(url string) bool {
	p := pathOnly(url)
	return p == "/healthz" || p == "/readyz" || p == "/metrics" || strings.HasPrefix(p, "/apt/")
}

func (s *Server) onResponse(c *request) {
	latency := math.NaN()
	if !c.started.IsZero() {
		latency = float64(time.Now().UnixMilli() - c.started.UnixMilli())
	}
	if c.status == 0 {
		c.status = 200
	}
	s.metrics.track(c.method, c.status, latency, c.bytes, c.upload)

	if p := pathOnly(c.url); p == "/healthz" || p == "/readyz" {
		return
	}
	keyID := logx.Undefined
	if c.apiKey != nil {
		if v, ok := c.apiKey.Get("id"); ok {
			keyID = v
		}
	}
	s.log.Info("request",
		"method", c.method, "url", c.url, "status", c.status, "latency", latency, "ip", c.ip, "keyId", keyID)
}

// header returns a request header the way Node does.
func (c *request) header(name string) (string, bool) { return auth.Header(c.r.Header, name) }

func (c *request) hdr(name string) string {
	v, _ := c.header(name)
	return v
}

// write sends a complete response.
func (c *request) write(status int, contentType string, body []byte) {
	if c.sent {
		return
	}
	c.sent, c.status = true, status
	h := c.w.Header()
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	c.w.WriteHeader(status)
	if c.method != "HEAD" {
		_, _ = c.w.Write(body)
	}
}

func (c *request) json(status int, v any) {
	c.write(status, "application/json; charset=utf-8", js.Stringify(v))
}

// send is reply.send(value) for a value parsed from a file.
func (c *request) send(status int, v any) {
	if s, ok := v.(string); ok {
		c.write(status, "text/plain; charset=utf-8", []byte(s))
		return
	}
	c.json(status, v)
}

// errorBody replies {error: message}, the shape route handlers use.
func (c *request) errorBody(status int, message string) { c.json(status, js.New("error", message)) }

// fail replies in Fastify's default error shape.
func (c *request) fail(status int, code, message string) {
	body := js.New("statusCode", status)
	if code != "" {
		body.Set("code", code)
	}
	body.Set("error", statusText(status))
	body.Set("message", message)
	c.json(status, body)
}

// statusText is Node's reason phrase.
func statusText(status int) string {
	switch status {
	case 413:
		return "Payload Too Large"
	case 414:
		return "URI Too Long"
	}
	return http.StatusText(status)
}

// thrown is an exception that reached Fastify's error handler.
func (c *request) thrown(err error) {
	code := ""
	if e, ok := err.(*store.Error); ok {
		code = e.Code
	}
	c.fail(500, code, err.Error())
}

func (c *request) empty(status int) {
	if c.sent {
		return
	}
	c.sent, c.status = true, status
	c.w.WriteHeader(status)
}

func (c *request) notFound() {
	c.json(404, js.New(
		"message", "Route "+c.method+":"+c.url+" not found",
		"error", "Not Found",
		"statusCode", 404,
	))
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if s.MappedIPv4 {
		if ip := net.ParseIP(host); ip != nil && ip.To4() != nil && !strings.Contains(host, ":") {
			host = "::ffff:" + host
		}
	}
	if s.trust == nil {
		return host
	}
	xff, _ := auth.Header(r.Header, "X-Forwarded-For")
	addrs := append([]string{host}, forwarded(xff)...)
	for i := 0; i < len(addrs)-1; i++ {
		if !s.trust(addrs[i], i) {
			return addrs[i]
		}
	}
	return addrs[len(addrs)-1]
}

// cors reproduces @fastify/cors with the origin function in src/index.ts. It
// returns true when it has replied.
func (s *Server) cors(c *request) bool {
	h := c.w.Header()
	h.Set("Vary", "Origin")
	origin := c.hdr("Origin")
	if origin != "" {
		configured := s.cfg.Value("corsOrigins")
		if configured == nil {
			c.thrown(&store.Error{Message: "Cannot read properties of null (reading 'length')"})
			return true
		}
		if js.ListLen(configured) > 0 {
			ok, err := js.Includes(configured, origin, "extraOrigins")
			if err != nil {
				c.thrown(err)
				return true
			}
			if !ok {
				return false
			}
		} else if !strings.Contains(origin, "localhost") && !strings.Contains(origin, "127.0.0.1") {
			return false
		}
		h.Set("Access-Control-Allow-Origin", c.r.Header.Get("Origin"))
	}
	if c.method != "OPTIONS" {
		return false
	}
	if origin == "" || c.hdr("Access-Control-Request-Method") == "" {
		c.write(400, "text/plain", []byte("Invalid Preflight Request"))
		return true
	}
	h.Set("Access-Control-Allow-Methods", "GET,HEAD,POST")
	h.Set("Vary", "Origin, Access-Control-Request-Headers")
	if v := c.r.Header.Values("Access-Control-Request-Headers"); len(v) > 0 {
		h.Set("Access-Control-Allow-Headers", strings.Join(v, ", "))
	}
	h.Set("Content-Length", "0")
	c.empty(204)
	return true
}

// authenticate is the onRequest hook, including the failed-attempt budget.
func (s *Server) authenticate(c *request) bool {
	now := time.Now()
	s.failMu.Lock()
	f := s.failures[c.ip]
	blocked := f != nil && f.resetAt.After(now) && float64(f.count) >= js.ToNumber(s.cfg.Value("rateLimitMax"))
	s.failMu.Unlock()
	if blocked {
		c.errorBody(429, "Too many failed authentication attempts")
		return false
	}

	ok := s.identify(c)

	if c.status == 401 {
		s.failMu.Lock()
		cur := s.failures[c.ip]
		if cur == nil || !cur.resetAt.After(now) {
			cur = &authFailure{resetAt: now.Add(time.Minute)}
			s.failures[c.ip] = cur
		}
		cur.count++
		if len(s.failures) > 10000 {
			for k, v := range s.failures {
				if !v.resetAt.After(now) {
					delete(s.failures, k)
				}
			}
		}
		s.failMu.Unlock()
	}
	return ok
}

// identify is createAuthMiddleware: SSO, then OIDC, then API key.
func (s *Server) identify(c *request) bool {
	key, who, err := auth.SSO(c.r.Header, s.cfg)
	if err != nil {
		c.thrown(err)
		return false
	}
	if key != nil {
		c.apiKey, c.sso = key, who
		return true
	}

	if token, ok := strings.CutPrefix(c.hdr("Authorization"), "Bearer "); ok {
		claims, err := s.oidc.Verify(token, js.ToString(s.cfg.Or("oidcAudience", "pository")))
		if err != nil {
			c.json(401, js.New("error", "Invalid or expired OIDC token", "detail", err.Error()))
			return false
		}
		c.claims = claims
		return true
	}

	apiKey := c.hdr("X-Api-Key")
	if apiKey == "" {
		c.errorBody(401, "Missing authentication: provide X-Api-Key or Authorization: Bearer <oidc-token>")
		return false
	}
	data, err := s.keys.Validate(apiKey)
	if err != nil {
		c.thrown(err)
		return false
	}
	if data == nil {
		c.errorBody(401, "Invalid API key")
		return false
	}
	c.apiKey = data
	return true
}

// require is the preHandler role check; message is used for the 403.
func (s *Server) require(role, message string) func(*request) bool {
	return func(c *request) bool {
		if c.apiKey == nil {
			c.errorBody(401, "Authentication required")
			return false
		}
		ok, err := store.HasPermission(c.apiKey, role, "", "")
		if err != nil {
			c.thrown(err)
			return false
		}
		if !ok {
			c.errorBody(403, message)
			return false
		}
		return true
	}
}
