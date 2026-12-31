// Package config mirrors src/utils/config-loader.ts and src/config.ts.
//
// The merged configuration is kept as an ordered JS-like object so that
// defaults, config.yaml and environment variables combine exactly as the
// object spreads in the TypeScript do.
package config

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rsxdalv/pository/go/internal/js"
)

// Config is the effective configuration.
type Config struct{ Raw *js.Object }

func list(s ...string) []any {
	a := []any{}
	for _, x := range s {
		a = append(a, x)
	}
	return a
}

// Defaults mirrors defaultConfig, in the same key order.
func Defaults() *js.Object {
	return js.New(
		"dataRoot", "/var/lib/pository",
		"logPath", "/var/log/pository",
		"port", float64(3222),
		"bindAddress", "127.0.0.1",
		"tls", js.New("enabled", false),
		"retention", js.New("enabled", false),
		"maxUploadSize", float64(100*1024*1024),
		"trustProxy", "127.0.0.1,::1",
		"rateLimitMax", float64(300),
		"overwritePolicy", "default-branch",
		"overwriteAllowedRefs", list("refs/heads/main", "refs/heads/master"),
		"allowedRepos", list("default"),
		"corsOrigins", list(),
		"apiKeysPath", "/etc/pository/api-keys.json",
		"oidcAudience", "pository",
		"oidcAllowedOwners", list("rsxdalv"),
		"oidcRequirePrivate", true,
		"oidcOverrides", js.New(),
		"oidcAllowedSuffixes", list(""),
		"ssoAdminGroups", list("admins"),
		"ssoWriteGroups", list(),
		"ssoDefaultRole", "read",
	)
}

// Load reads configPath (else $POSITORY_CONFIG, else /etc/pository/config.yaml),
// applies environment overrides and creates the directories it names.
func Load(configPath string) (*Config, error) {
	file := configPath
	if file == "" {
		file = os.Getenv("POSITORY_CONFIG")
	}
	if file == "" {
		file = "/etc/pository/config.yaml"
	}

	fileCfg := js.New()
	if _, err := os.Stat(file); err == nil {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		v, err := parseYAML(data)
		if err != nil {
			return nil, err
		}
		if o, ok := v.(*js.Object); ok {
			fileCfg = o
		}
	}

	def := Defaults()
	raw := def.Clone().Assign(fileCfg)
	for _, k := range []string{"tls", "retention", "oidcOverrides"} {
		base, _ := def.Val(k).(*js.Object)
		over, _ := fileCfg.Val(k).(*js.Object)
		raw.Set(k, base.Clone().Assign(over))
	}
	c := &Config{Raw: raw}
	if err := c.applyEnv(); err != nil {
		return nil, err
	}

	for _, dir := range []string{c.DataRoot(), c.LogPath(), filepath.Dir(c.APIKeysPath())} {
		if _, err := os.Stat(dir); err != nil {
			if err := os.MkdirAll(dir, 0o777); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

func splitList(s string) []any {
	a := []any{}
	for _, x := range strings.Split(s, ",") {
		if x = js.Trim(x); x != "" {
			a = append(a, x)
		}
	}
	return a
}

func (c *Config) applyEnv() error {
	r := c.Raw
	str := func(env, key string) {
		if v := os.Getenv(env); v != "" {
			r.Set(key, v)
		}
	}
	tls := r.Val("tls").(*js.Object)

	str("POSITORY_DATA_ROOT", "dataRoot")
	str("POSITORY_LOG_PATH", "logPath")
	if v := os.Getenv("POSITORY_PORT"); v != "" {
		r.Set("port", js.ParseInt(v, 10))
	}
	str("POSITORY_BIND_ADDRESS", "bindAddress")
	str("POSITORY_ADMIN_KEY", "adminKey")
	str("POSITORY_API_KEYS_PATH", "apiKeysPath")
	if v := os.Getenv("POSITORY_TLS_CERT"); v != "" {
		tls.Set("cert", v)
		tls.Set("enabled", true)
	}
	if v := os.Getenv("POSITORY_TLS_KEY"); v != "" {
		tls.Set("key", v)
		tls.Set("enabled", true)
	}
	if v := os.Getenv("POSITORY_MAX_UPLOAD_SIZE"); v != "" {
		r.Set("maxUploadSize", js.ParseInt(v, 10))
	}
	if v := os.Getenv("POSITORY_TRUST_PROXY"); v != "" {
		switch t := js.Trim(v); t {
		case "true":
			r.Set("trustProxy", true)
		case "false":
			r.Set("trustProxy", false)
		default:
			r.Set("trustProxy", t)
		}
	}
	if v := os.Getenv("POSITORY_RATE_LIMIT_MAX"); v != "" {
		if n := js.ParseInt(v, 10); !math.IsNaN(n) && !math.IsInf(n, 0) && n > 0 {
			r.Set("rateLimitMax", n)
		}
	}
	if v := os.Getenv("POSITORY_OVERWRITE_POLICY"); v != "" {
		r.Set("overwritePolicy", js.Trim(v))
	}
	switch r.Str("overwritePolicy") {
	case "allow", "default-branch", "reject":
	default:
		return fmt.Errorf("Invalid overwritePolicy %q (expected allow | default-branch | reject)", r.Field("overwritePolicy"))
	}
	if v := os.Getenv("POSITORY_CORS_ORIGINS"); v != "" {
		r.Set("corsOrigins", splitList(v))
	}
	str("POSITORY_OIDC_AUDIENCE", "oidcAudience")
	if v := os.Getenv("POSITORY_OIDC_ALLOWED_OWNERS"); v != "" {
		r.Set("oidcAllowedOwners", splitList(v))
	}
	if v := os.Getenv("POSITORY_OIDC_REQUIRE_PRIVATE"); v != "" {
		r.Set("oidcRequirePrivate", v != "false")
	}
	str("POSITORY_SSO_SECRET", "ssoSecret")
	if v := os.Getenv("POSITORY_SSO_ADMIN_GROUPS"); v != "" {
		r.Set("ssoAdminGroups", splitList(v))
	}
	if v := os.Getenv("POSITORY_SSO_WRITE_GROUPS"); v != "" {
		r.Set("ssoWriteGroups", splitList(v))
	}
	// Go-only, opt-in: serve a static build of the dashboard.
	str("POSITORY_FRONTEND_DIR", "frontendDir")
	return nil
}

// String accessors. A missing or mistyped value is rendered with String().
func (c *Config) DataRoot() string    { return c.Raw.Field("dataRoot") }
func (c *Config) LogPath() string     { return c.Raw.Field("logPath") }
func (c *Config) APIKeysPath() string { return c.Raw.Field("apiKeysPath") }
func (c *Config) BindAddress() string { return c.Raw.Str("bindAddress") }
func (c *Config) Port() float64       { return js.ToNumber(c.Raw.Val("port")) }
func (c *Config) AdminKey() string    { return c.Raw.Str("adminKey") }
func (c *Config) SSOSecret() string {
	if v := c.Raw.Val("ssoSecret"); js.Truthy(v) {
		return js.ToString(v)
	}
	return ""
}
func (c *Config) FrontendDir() string { return c.Raw.Str("frontendDir") }

// MaxUploadSize is the byte limit; JavaScript comparison semantics apply.
func (c *Config) MaxUploadSize() float64 { return js.ToNumber(c.Raw.Val("maxUploadSize")) }

// TLS returns the certificate and key paths when TLS is switched on.
func (c *Config) TLS() (cert, key string, on bool) {
	t, _ := c.Raw.Val("tls").(*js.Object)
	if t == nil || !js.Truthy(t.Val("enabled")) || !js.Truthy(t.Val("cert")) || !js.Truthy(t.Val("key")) {
		return "", "", false
	}
	return t.Field("cert"), t.Field("key"), true
}

// Retention returns the retention object.
func (c *Config) Retention() *js.Object {
	o, _ := c.Raw.Val("retention").(*js.Object)
	return o
}

// Value returns a raw setting.
func (c *Config) Value(key string) any { return c.Raw.Val(key) }

// Or returns c[key] ?? def.
func (c *Config) Or(key string, def any) any {
	if v := c.Raw.Val(key); v != nil {
		return v
	}
	return def
}

var secretKey = regexp.MustCompile(`(?i)(secret|password|token|apikey|adminkey|privatekey)`)

// Redact returns a deep copy with secret-looking string values replaced.
func Redact(v any) any { return redact(v, "") }

func redact(v any, key string) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = redact(e, "")
		}
		return out
	case *js.Object:
		out := js.New()
		for _, k := range x.Keys() {
			out.Set(k, redact(x.Val(k), k))
		}
		return out
	case string:
		if key != "" && x != "" && secretKey.MatchString(key) {
			return "***"
		}
	}
	return v
}
