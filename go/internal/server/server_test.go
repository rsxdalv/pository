package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rsxdalv/pository/go/internal/auth"
	"github.com/rsxdalv/pository/go/internal/config"
	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
)

func TestVersionMatchesPackageJSON(t *testing.T) {
	data, err := os.ReadFile("../../../package.json")
	if err != nil {
		t.Skip("package.json is gone")
	}
	var pkg struct{ Version string }
	if err := json.Unmarshal(data, &pkg); err != nil || pkg.Version != Version {
		t.Errorf("server.Version %q, package.json %q", Version, pkg.Version)
	}
}

// Cases from tests/redact.test.ts.
func TestRedact(t *testing.T) {
	in := js.New("port", 3222.0, "adminKey", "admin-123", "ssoSecret", "sso-456",
		"tls", js.New("key", "/etc/pository/server.key"),
		"nested", []any{js.New("dbPassword", "pw", "name", "x")}, "apiToken", "")
	got := string(js.Stringify(config.Redact(in)))
	want := `{"port":3222,"adminKey":"***","ssoSecret":"***","tls":{"key":"/etc/pository/server.key"},"nested":[{"dbPassword":"***","name":"x"}],"apiToken":""}`
	if got != want {
		t.Errorf("got %s", got)
	}
	if in.Str("ssoSecret") != "sso-456" {
		t.Error("input changed")
	}
}

// Cases from tests/sso.test.ts.
func TestSSO(t *testing.T) {
	cfg := func(kv ...any) *config.Config {
		c := &config.Config{Raw: config.Defaults()}
		c.Raw.Set("ssoSecret", "s3cret")
		c.Raw.Assign(js.New(kv...))
		return c
	}
	headers := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return h
	}
	full := headers("x-pository-sso-secret", "s3cret", "remote-user", "rob", "remote-groups", "dev,admins")
	if k, _, _ := auth.SSO(full, &config.Config{Raw: config.Defaults()}); k != nil {
		t.Error("SSO is off without a secret")
	}
	for _, h := range []http.Header{
		headers("remote-user", "rob", "remote-groups", "admins"),
		headers("x-pository-sso-secret", "nope", "remote-user", "rob", "remote-groups", "admins"),
		headers("x-pository-sso-secret", "s3cret"),
	} {
		if k, _, _ := auth.SSO(h, cfg()); k != nil {
			t.Errorf("accepted %v", h)
		}
	}
	if k, _, _ := auth.SSO(full, cfg()); k == nil || k.Str("role") != "admin" || k.Str("id") != "sso:rob" {
		t.Error("admin group")
	}
	dev := headers("x-pository-sso-secret", "s3cret", "remote-user", "bob", "remote-groups", "dev")
	if k, _, _ := auth.SSO(dev, cfg()); k == nil || k.Str("role") != "read" {
		t.Error("default role")
	}
	if k, _, _ := auth.SSO(dev, cfg("ssoDefaultRole", "none")); k != nil {
		t.Error("none")
	}
	if role, _ := auth.SSORole(cfg("ssoWriteGroups", []any{"ci"}), []string{"ci"}); role != "write" {
		t.Error("write group")
	}
}

func testServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{Raw: config.Defaults()}
	cfg.Raw.Assign(js.New("dataRoot", filepath.Join(dir, "data"), "logPath", dir, "apiKeysPath", filepath.Join(dir, "api-keys.json"), "adminKey", "adm"))
	log, err := logx.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	s, err := New(cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestUnknownMethodsLeaveNoTrace(t *testing.T) {
	s := testServer(t)
	for _, m := range []string{"ZZZ1", "get", strings.Repeat("A", 1000)} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(m, "/healthz", nil))
		if w.Code != 400 {
			t.Errorf("%.10s: %d", m, w.Code)
		}
	}
	if len(s.metrics.byMethod) != 0 {
		t.Errorf("recorded %d methods", len(s.metrics.byMethod))
	}
}

func TestDecodeURL(t *testing.T) {
	for in, want := range map[string]string{
		"/a%20b": "/a b", "/a%2Fb": "/a%2Fb", "/%61pt/x?y=%zz": "/apt/x", "/%C3%A9": "/é", "/a%2541": "/a%2541",
	} {
		got, err := splitURL(in)
		if err != nil || got.path != want {
			t.Errorf("splitURL(%q) = %q %v, want %q", in, got.path, err, want)
		}
	}
	for _, in := range []string{"/%ff", "/%C3", "/%C3x", "/%ED%A0%80", "/a%2", "/%C0%AF"} {
		if _, err := splitURL(in); err == nil {
			t.Errorf("splitURL(%q) should fail", in)
		}
	}
}

// The forms proxy-addr accepts, as ipaddr.js parses them.
func TestTrustProxyAddresses(t *testing.T) {
	for in, want := range map[string]string{
		"1": "0.0.0.1", "127.1": "127.0.0.1", "0x7f.1": "127.0.0.1", "010.0.0.1": "8.0.0.1", "1.2.3": "1.2.0.3", "::1": "::1",
	} {
		got, err := parseIP(in)
		if err != nil || got != netip.MustParseAddr(want) {
			t.Errorf("parseIP(%q) = %v %v, want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"256.1.1.1", "09.1.1.1", " 1", "nonsense"} {
		if _, err := parseIP(in); err == nil {
			t.Errorf("parseIP(%q) should fail", in)
		}
	}
}

func FuzzMultipart(f *testing.F) {
	f.Add("--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.deb\"\r\n\r\nabc\r\n--B--\r\n")
	f.Add("--B\r\n\r\n\r\n--B-")
	f.Add("--B\r\nContent-Disposition: form-data; filename*=utf-8''%41\r\n\r\n")
	f.Fuzz(func(t *testing.T, body string) {
		_, _ = parseMultipart(strings.NewReader(body), "multipart/form-data; boundary=B", 1<<20)
	})
}

func FuzzURL(f *testing.F) {
	f.Add("/apt/%2e%2e/dists/x%2F%25/Release?a=b")
	f.Fuzz(func(t *testing.T, raw string) {
		if target, err := splitURL(raw); err == nil {
			decodeParam(target.path)
		}
		parseQuery(raw)
		parseParams(raw)
	})
}
