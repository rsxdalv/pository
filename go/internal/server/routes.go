package server

import (
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
	"github.com/rsxdalv/pository/go/internal/store"
)

const pkgRoute = "/api/v1/packages/:repo/:distribution/:component/:architecture/:name/:version"

func (s *Server) registerRoutes() {
	read := s.require("read", "Read permission required")
	admin := s.require("admin", "Admin permission required")

	s.add("GET", "/healthz", nil, func(c *request) { c.json(200, js.New("status", "ok")) })
	s.add("GET", "/readyz", nil, s.readyz)
	s.add("GET", "/metrics", nil, s.serveMetrics)

	s.add("POST", "/api/v1/packages", s.mayUpload, s.uploadPackage)
	s.add("GET", "/api/v1/packages", read, s.listPackages)
	s.add("GET", pkgRoute, read, s.getPackage)
	s.add("GET", "/repo/:distribution/:component/:architecture/:filename", read, s.downloadByFilename)
	s.add("GET", pkgRoute+"/download", read, s.downloadPackage)
	s.add("DELETE", pkgRoute, admin, s.deletePackage)

	s.add("POST", "/api/v1/keys", admin, s.createKey)
	s.add("GET", "/api/v1/keys", admin, s.listKeys)
	s.add("DELETE", "/api/v1/keys/:id", admin, s.deleteKey)

	s.add("GET", "/api/v1/whoami", nil, s.whoami)

	s.add("GET", "/api/v1/oidc-overrides", admin, s.listOverrides)
	s.add("PUT", "/api/v1/oidc-overrides/*", admin, s.putOverride)
	s.add("DELETE", "/api/v1/oidc-overrides/*", admin, s.deleteOverride)

	s.add("GET", "/api/v1/info", read, s.info)
	s.add("GET", "/api/v1/stats", read, s.stats)
	s.add("POST", "/api/v1/packages/prune", admin, s.prune)

	s.registerApt()

	// CORS registers "OPTIONS *" before the rate limiter, so it is unlimited.
	// Without a preflight (origin not allowed) it falls through to a 404.
	s.options = &route{method: "OPTIONS", unlimited: true, handle: func(c *request) { c.notFound() }}
}

func (s *Server) readyz(c *request) {
	if !s.storage.Ready() {
		c.json(503, js.New("status", "not ready", "checks", js.New("storage", false)))
		return
	}
	c.json(200, js.New("status", "ready", "checks", js.New("storage", true)))
}

func (s *Server) listPackages(c *request) {
	q := c.query
	packages, err := s.storage.ListPackages(store.Filter{
		Repo: q["repo"], Distribution: q["distribution"], Component: q["component"],
		Architecture: q["architecture"], Name: q["name"], Version: q["version"],
	})
	if err != nil {
		c.thrown(err)
		return
	}
	c.json(200, js.New("packages", packages))
}

func (s *Server) listKeys(c *request) {
	keys, err := s.keys.List()
	if err != nil {
		c.thrown(err)
		return
	}
	c.json(200, js.New("keys", keys))
}

func (s *Server) createKey(c *request) {
	// The TypeScript destructures request.body.
	if !c.hasBody {
		c.fail(500, "", "Cannot destructure property 'role' of 'request.body' as it is undefined.")
		return
	}
	if c.body == nil {
		c.fail(500, "", "Cannot destructure property 'role' of 'request.body' as it is null.")
		return
	}
	field := func(name string) any {
		if v, ok := c.field(name); ok {
			return v
		}
		return logx.Undefined
	}
	role, _ := field("role").(string)
	if role != "admin" && role != "write" && role != "read" {
		c.errorBody(400, "Invalid role")
		return
	}
	description, scope := field("description"), field("scope")
	id, key, err := s.keys.Create(role, description, scope)
	if err != nil {
		s.log.Error("Failed to create API key", "error", "Error: "+err.Error())
		c.errorBody(500, "Failed to create API key")
		return
	}
	s.log.Info("API key created", "keyId", id, "role", role, "createdBy", c.apiKey.Val("id"))
	res := js.New("id", id, "key", key, "role", role)
	if description != logx.Undefined {
		res.Set("description", description)
	}
	if scope != logx.Undefined {
		res.Set("scope", scope)
	}
	res.Set("message", "Store this key securely. It will not be shown again.")
	c.json(201, res)
}

func (s *Server) deleteKey(c *request) {
	id := c.params["id"]
	deleted, err := s.keys.Delete(id)
	if err != nil {
		c.thrown(err)
		return
	}
	if !deleted {
		c.errorBody(404, "API key not found")
		return
	}
	s.log.Info("API key deleted", "keyId", id, "deletedBy", c.apiKey.Val("id"))
	c.empty(204)
}

func (s *Server) whoami(c *request) {
	if c.apiKey == nil && c.claims == nil {
		c.errorBody(401, "Authentication required")
		return
	}
	if c.sso != nil {
		res := js.New("authType", "sso", "user", c.sso.User)
		if c.sso.Name != "" {
			res.Set("name", c.sso.Name)
		}
		res.Set("groups", c.sso.Groups)
		res.Set("role", c.apiKey.Val("role"))
		c.json(200, res)
		return
	}
	if c.claims != nil {
		res := js.New("authType", "oidc")
		if v, ok := c.claims.Get("repository"); ok {
			res.Set("user", v)
		}
		c.json(200, res)
		return
	}
	res := js.New("authType", "apikey")
	for _, f := range [][2]string{{"user", "id"}, {"role", "role"}} {
		if v, ok := c.apiKey.Get(f[1]); ok {
			res.Set(f[0], v)
		}
	}
	c.json(200, res)
}

func (s *Server) listOverrides(c *request) {
	c.json(200, js.New("overrides", s.overrides.All()))
}

func (s *Server) putOverride(c *request) {
	repo := c.params["*"]
	if repo == "" {
		c.errorBody(400, "Repository path is required")
		return
	}
	v, _ := c.field("packages")
	packages, ok := v.([]any)
	for _, p := range packages {
		if _, isString := p.(string); !isString {
			ok = false
		}
	}
	if !ok {
		c.errorBody(400, "packages must be an array of strings")
		return
	}
	if err := s.overrides.Upsert(repo, packages); err != nil {
		c.thrown(err)
		return
	}
	s.log.Info("OIDC override upserted", "repo", repo, "packages", packages, "by", c.apiKey.Val("id"))
	c.json(200, js.New("repo", repo, "packages", packages))
}

func (s *Server) deleteOverride(c *request) {
	repo := c.params["*"]
	if repo == "" {
		c.errorBody(400, "Repository path is required")
		return
	}
	if err := s.overrides.Remove(repo); err != nil {
		c.thrown(err)
		return
	}
	s.log.Info("OIDC override removed", "repo", repo, "by", c.apiKey.Val("id"))
	c.json(200, js.New("success", true))
}

func (s *Server) info(c *request) {
	r := s.cfg.Retention()
	retention := js.New("enabled", js.Truthy(r.Val("enabled")))
	for _, k := range []string{"keepLastN", "maxAgeDays"} {
		if v := r.Val(k); v != nil {
			retention.Set(k, v)
		}
	}
	res := js.New("version", Version)
	for _, k := range []string{"allowedRepos", "maxUploadSize"} {
		if v, ok := s.cfg.Raw.Get(k); ok {
			res.Set(k, v)
		}
	}
	res.Set("retention", retention)
	c.json(200, res)
}

func (s *Server) stats(c *request) {
	stats, err := s.storage.Stats(time.Now())
	if err != nil {
		c.thrown(err)
		return
	}
	c.json(200, stats)
}

func (s *Server) prune(c *request) {
	keepLastN, _ := c.field("keepLastN")
	keep, ok := keepLastN.(float64)
	if !ok || math.IsInf(keep, 0) || math.Trunc(keep) != keep || keep < 1 {
		c.errorBody(400, "keepLastN must be an integer >= 1")
		return
	}
	filter := map[string]string{}
	for _, f := range []string{"name", "repo", "distribution"} {
		v, present := c.field(f)
		if !present {
			continue
		}
		str, ok := v.(string)
		if !ok {
			c.errorBody(400, f+" must be a string")
			return
		}
		filter[f] = str
	}
	dry, _ := c.field("dryRun")
	dryRun := dry == any(true)

	deleted, freed, err := s.pruneVersions(c, filter, keep, dryRun)
	if err != nil {
		c.thrown(err)
		return
	}
	c.json(200, js.New("dryRun", dryRun, "deleted", deleted, "freedBytes", freed))
}

// pruneVersions deletes (or, for a dry run, lists) what the request selects.
// The lock is released before the response is written.
func (s *Server) pruneVersions(c *request, filter map[string]string, keep float64, dryRun bool) ([]*js.Object, float64, error) {
	s.writes.Lock()
	defer s.writes.Unlock()
	list, err := s.storage.ListPackages(store.Filter{Repo: filter["repo"], Distribution: filter["distribution"]})
	if err != nil {
		return nil, 0, err
	}
	var candidates []*js.Object
	for _, p := range list {
		if filter["name"] != "" && p.Val("name") != any(filter["name"]) {
			continue
		}
		repo, distribution := "", ""
		if js.Truthy(p.Val("repo")) {
			repo = p.Field("repo")
		}
		if js.Truthy(p.Val("distribution")) {
			distribution = p.Field("distribution")
		}
		allowed, err := store.HasPermission(c.apiKey, "admin", repo, distribution)
		if err != nil {
			return nil, 0, err
		}
		if allowed {
			candidates = append(candidates, p)
		}
	}

	victims, err := store.SelectPrunable(candidates, keep, nil, nil, time.Now())
	if err != nil {
		return nil, 0, err
	}
	deleted := []*js.Object{}
	freed := 0.0
	for _, v := range victims {
		if !dryRun {
			loc, err := store.LocationOf(v)
			if err != nil {
				return nil, 0, err
			}
			ok, err := s.storage.DeletePackage(loc)
			if err != nil {
				return nil, 0, err
			}
			if !ok {
				continue
			}
			s.log.Access("action", "delete", "keyId", c.apiKey.Val("id"), "ip", c.ip, "path", loc.String(), "reason", "prune")
		}
		deleted = append(deleted, v)
		freed += js.ToNumber(v.Val("size"))
	}
	return deleted, freed, nil
}

func (s *Server) sendFile(c *request, path string, size int64) {
	c.bytes, c.upload = float64(size), false
	h := c.w.Header()
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	if c.method == "HEAD" {
		c.sent, c.status = true, 200
		c.w.WriteHeader(200)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		h.Del("Content-Length")
		c.fail(500, "", err.Error())
		return
	}
	defer f.Close()
	c.sent, c.status = true, 200
	c.w.WriteHeader(200)
	_, _ = f.WriteTo(c.w)
}

// headerValue encodes a header value as Node does (latin1); ok is false for
// characters Node refuses.
func headerValue(s string) (string, bool) {
	var b strings.Builder
	for _, r := range s {
		if r != '\t' && (r < 0x20 || r == 0x7f || r > 0xff) {
			return "", false
		}
		b.WriteByte(byte(r))
	}
	return b.String(), true
}
