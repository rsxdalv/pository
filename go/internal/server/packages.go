package server

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/rsxdalv/pository/go/internal/auth"
	"github.com/rsxdalv/pository/go/internal/debian"
	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
	"github.com/rsxdalv/pository/go/internal/store"
)

// jsDot is what "." matches in a JavaScript regular expression.
const jsDot = `[^\n\r\x{2028}\x{2029}]`

var (
	reDebName = regexp.MustCompile(`^(` + jsDot + `+?)_(` + jsDot + `+?)_(` + jsDot + `+?)\.deb$`)
	reRepoDeb = regexp.MustCompile(`^(` + jsDot + `+?)_(` + jsDot + `+?)\.deb$`)
)

var controlExtras = []struct{ field, key string }{
	{"Description", "description"}, {"Multi-Arch", "multiArch"}, {"Maintainer", "maintainer"},
	{"Pre-Depends", "preDepends"}, {"Depends", "depends"}, {"Suggests", "suggests"},
	{"Conflicts", "conflicts"}, {"Breaks", "breaks"}, {"Replaces", "replaces"},
	{"Provides", "provides"}, {"Homepage", "homepage"}, {"Section", "section"}, {"Priority", "priority"},
}

// mayUpload is the upload preHandler. OIDC scope is checked once the package
// name is known.
func (s *Server) mayUpload(c *request) bool {
	if c.claims != nil {
		return true
	}
	return s.require("write", "Write permission required")(c)
}

func (s *Server) uploadFailed(c *request, err error) {
	s.log.Error("Upload error", "error", errorString(err))
	c.errorBody(500, "Internal server error")
}

// errorString is String(error).
func errorString(err error) string {
	msg := err.Error()
	if strings.HasPrefix(msg, "Error: ") || strings.HasPrefix(msg, "FastifyError ") || strings.HasPrefix(msg, "TypeError: ") {
		return msg
	}
	if strings.HasSuffix(msg, "is not a function") || strings.HasPrefix(msg, "Cannot read properties") {
		return "TypeError: " + msg
	}
	return "Error: " + msg
}

// sanitize mirrors sanitizePath, which throws on non-strings.
func sanitize(v any) (string, error) {
	str, ok := v.(string)
	if !ok {
		return "", &store.Error{Message: "component.replace is not a function"}
	}
	return debian.SanitizePath(str), nil
}

func (s *Server) uploadPackage(c *request) {
	if !c.multipart {
		s.uploadFailed(c, errNotMultipart)
		return
	}
	maxSize := s.cfg.MaxUploadSize()
	maxFile := maxSize
	if !(maxFile > 0) {
		maxFile = 1 << 20
	}
	contentType, _ := c.header("Content-Type")
	form, err := parseMultipart(c.r.Body, contentType, maxFile)
	if err != nil {
		s.uploadFailed(c, err)
		return
	}

	var repo, distribution, component, architecture any = "default", "stable", "main", ""
	for _, f := range form.fields {
		switch f.name {
		case "repo":
			repo = f.value
		case "distribution":
			distribution = f.value
		case "component":
			component = f.value
		case "architecture":
			architecture = f.value
		}
	}
	if !form.hasFile {
		c.errorBody(400, "No file uploaded")
		return
	}
	file := form.file
	if float64(len(file)) > maxSize {
		c.errorBody(413, "File too large")
		return
	}
	validation := debian.Validate(file)
	if !validation.Valid {
		c.errorBody(400, validation.Error)
		return
	}
	control := validation.Control

	name, version := "", ""
	arch := architecture
	if control != nil {
		name, version = control.Str("Package"), control.Str("Version")
		if a := control.Str("Architecture"); a != "" {
			arch = a
		}
	}
	if name == "" || version == "" {
		if m := reDebName.FindStringSubmatch(form.filename); m != nil {
			if name == "" {
				name = m[1]
			}
			if version == "" {
				version = m[2]
			}
			if !js.Truthy(arch) {
				arch = m[3]
			}
		}
	}
	if name == "" {
		c.errorBody(400, "Could not determine package name")
		return
	}
	if version == "" {
		c.errorBody(400, "Could not determine package version")
		return
	}
	if !js.Truthy(arch) {
		arch = "all"
	}

	var loc store.Location
	for _, f := range []struct {
		dst *string
		v   any
	}{
		{&loc.Repo, repo}, {&loc.Distribution, distribution}, {&loc.Component, component},
		{&loc.Name, name}, {&loc.Version, version}, {&loc.Architecture, arch},
	} {
		if *f.dst, err = sanitize(f.v); err != nil {
			s.uploadFailed(c, err)
			return
		}
	}
	if !debian.IsValidPackageName(loc.Name) {
		c.errorBody(400, "Invalid package name")
		return
	}
	if !debian.IsValidVersion(loc.Version) {
		c.errorBody(400, "Invalid package version")
		return
	}
	if !debian.IsValidArchitecture(loc.Architecture) {
		c.errorBody(400, "Invalid architecture")
		return
	}

	allowed, present := s.cfg.Raw.Get("allowedRepos")
	if present && allowed == nil {
		s.uploadFailed(c, &store.Error{Message: "Cannot read properties of null (reading 'length')"})
		return
	}
	if js.ListLen(allowed) > 0 {
		ok, err := js.Includes(allowed, loc.Repo, "config.allowedRepos")
		if err != nil {
			s.uploadFailed(c, err)
			return
		}
		if !ok {
			c.errorBody(403, "Repository not allowed")
			return
		}
	}

	if c.claims != nil {
		ok, reason, err := auth.Allowed(c.claims, loc.Name, s.cfg, s.overrides.All())
		if err != nil {
			s.uploadFailed(c, err)
			return
		}
		if !ok {
			c.json(403, js.New("error", "OIDC authorization denied", "detail", reason))
			return
		}
	} else {
		ok, err := store.HasPermission(c.apiKey, "write", loc.Repo, loc.Distribution)
		if err != nil {
			s.uploadFailed(c, err)
			return
		}
		if !ok {
			c.errorBody(403, "No permission for this repository")
			return
		}
	}

	extra := js.New()
	if control != nil {
		for _, k := range controlExtras {
			if v := control.Str(k.field); v != "" {
				extra.Set(k.key, v)
			}
		}
		if raw := control.Str("Installed-Size"); raw != "" {
			if n := js.ParseInt(raw, 10); !math.IsNaN(n) {
				extra.Set("installedSize", n)
			}
		}
	}

	var identity string
	ref := any(nil)
	refField := logx.Undefined
	if c.claims != nil {
		identity = "oidc:" + c.claims.Field("repository")
		if v, ok := c.claims.Get("ref"); ok {
			ref, refField = v, v
		}
	} else {
		identity = c.apiKey.Field("id")
	}

	s.commit(c, loc, file, extra, identity, ref, refField)()
}

// commit applies the overwrite policy and stores the package. It returns the
// response instead of writing it, so the lock is never held while a client
// reads.
func (s *Server) commit(c *request, loc store.Location, file []byte, extra *js.Object, identity string, ref, refField any) func() {
	failed := func(err error) func() { return func() { s.uploadFailed(c, err) } }

	// One writer at a time, so the overwrite decision cannot go stale.
	s.writes.Lock()
	defer s.writes.Unlock()

	path := loc.String()
	existing, err := s.storage.Metadata(loc)
	if err != nil {
		return failed(err)
	}
	existingMeta, _ := existing.(*js.Object)
	sum := sha256.Sum256(file)
	newSha := hex.EncodeToString(sum[:])
	policy := s.cfg.Raw.Str("overwritePolicy")
	decision, err := store.DecideOverwrite(existingMeta.Val("sha256"), newSha, policy, ref, s.cfg.Value("overwriteAllowedRefs"))
	if err != nil {
		return failed(err)
	}
	if decision == store.Unchanged {
		s.log.Access("action", "upload-unchanged", "keyId", identity, "ip", c.ip, "path", path)
		return func() {
			c.w.Header()["x-pository-unchanged"] = []string{"true"}
			c.send(200, existing)
		}
	}
	if decision == store.Conflict {
		s.log.Access("action", "upload-rejected-overwrite", "keyId", identity, "ip", c.ip, "path", path, "ref", refField)
		detail := "Published versions are immutable on this server. Bump the package version."
		if policy != "reject" {
			refs := []string{}
			switch l := s.cfg.Value("overwriteAllowedRefs").(type) {
			case []any:
				for _, r := range l {
					if r == nil {
						refs = append(refs, "")
					} else {
						refs = append(refs, js.ToString(r))
					}
				}
			case nil:
			default:
				return failed(&store.Error{Message: "(config.overwriteAllowedRefs ?? []).join is not a function"})
			}
			from := ""
			if js.Truthy(ref) {
				from = " (this upload is from " + js.ToString(ref) + ")"
			}
			detail = "Only uploads from " + strings.Join(refs, ", ") + " may replace a published version" + from +
				". Bump the package version, or upload from the default branch."
		}
		conflict := js.New(
			"error", loc.Name+" "+loc.Version+" ("+loc.Architecture+") already exists in "+loc.Repo+"/"+loc.Distribution+"/"+loc.Component+" with different content",
			"detail", detail,
			"existingSha256", existingMeta.Val("sha256"),
			"uploadedSha256", newSha,
		)
		return func() { c.json(409, conflict) }
	}
	if existing != nil {
		previous := logx.Undefined
		if v, ok := existingMeta.Get("sha256"); ok {
			previous = v
		}
		s.log.Warn("Overwriting existing package version",
			"path", path, "keyId", identity, "ref", refField, "previousSha256", previous, "newSha256", newSha)
	}

	meta, err := s.storage.StorePackage(loc, file, identity, extra)
	if err != nil {
		return failed(err)
	}
	s.log.Access("action", "upload", "keyId", identity, "ip", c.ip, "path", path)
	c.bytes, c.upload = float64(len(file)), true
	s.retain(c, loc, identity)
	return func() { c.json(201, meta) }
}

// retain applies the retention policy to the uploaded package's group, never
// removing the version just uploaded.
func (s *Server) retain(c *request, loc store.Location, identity string) {
	r := s.cfg.Retention()
	if !js.Truthy(r.Val("enabled")) {
		return
	}
	fail := func(err error) { s.log.Error("Retention error", "error", "Error: "+err.Error()) }
	group, err := s.storage.ListPackages(store.Filter{
		Repo: loc.Repo, Distribution: loc.Distribution, Component: loc.Component, Architecture: loc.Architecture,
	})
	if err != nil {
		fail(err)
		return
	}
	var same []*js.Object
	for _, p := range group {
		if p.Val("name") == any(loc.Name) {
			same = append(same, p)
		}
	}
	protect := func(p *js.Object) bool { return p.Val("version") == any(loc.Version) }
	victims, err := store.SelectPrunable(same, r.Val("keepLastN"), r.Val("maxAgeDays"), protect, time.Now())
	if err != nil {
		fail(err)
		return
	}
	for _, v := range victims {
		victim, err := store.LocationOf(v)
		if err != nil {
			fail(err)
			return
		}
		deleted, err := s.storage.DeletePackage(victim)
		if err != nil {
			fail(err)
			return
		}
		if deleted {
			s.log.Access("action", "retention-delete", "keyId", identity, "ip", c.ip, "path", victim.String())
		}
	}
}

// location builds a sanitised location from route params.
func location(p map[string]string) store.Location {
	f := func(k string) string { return debian.SanitizePath(p[k]) }
	return store.Location{
		Repo: f("repo"), Distribution: f("distribution"), Component: f("component"),
		Architecture: f("architecture"), Name: f("name"), Version: f("version"),
	}
}

func (s *Server) getPackage(c *request) {
	meta, err := s.storage.Metadata(location(c.params))
	if err != nil {
		c.thrown(err)
		return
	}
	if !js.Truthy(meta) {
		c.errorBody(404, "Package not found")
		return
	}
	c.send(200, meta)
}

// download sends a stored .deb with its checksum header.
func (s *Server) download(c *request, loc store.Location, filename, accessPath string) {
	path, ok := s.storage.PackageFile(loc)
	if !ok {
		c.errorBody(404, "Package not found")
		return
	}
	meta, err := s.storage.Metadata(loc)
	if err != nil {
		c.thrown(err)
		return
	}
	st, err := os.Stat(path)
	if err != nil {
		c.thrown(err)
		return
	}
	s.log.Access("action", "download", "keyId", c.apiKey.Val("id"), "ip", c.ip, "path", accessPath)

	object, _ := meta.(*js.Object)
	disposition, okDisposition := headerValue(`attachment; filename="` + filename + `"`)
	checksum, okChecksum := "", true
	if v := object.Val("sha256"); js.Truthy(v) {
		checksum, okChecksum = headerValue(js.ToString(v))
	}
	if !okDisposition || !okChecksum {
		name := "content-disposition"
		if okDisposition {
			name = "x-checksum-sha256"
		}
		c.fail(500, "ERR_INVALID_CHAR", `Invalid character in header content ["`+name+`"]`)
		return
	}
	h := c.w.Header()
	h.Set("Content-Type", "application/vnd.debian.binary-package")
	h.Set("Content-Disposition", disposition)
	if checksum != "" {
		h["x-checksum-sha256"] = []string{checksum}
	}
	s.sendFile(c, path, st.Size())
}

// downloadByFilename serves /repo/…/name_version.deb.
func (s *Server) downloadByFilename(c *request) {
	m := reRepoDeb.FindStringSubmatch(c.params["filename"])
	if m == nil {
		c.errorBody(400, "Invalid filename format")
		return
	}
	name, version := m[1], m[2]
	repo := c.query["repo"]
	if !js.Truthy(repo) {
		repo = "default"
	}
	cleanRepo, err := sanitize(repo)
	if err != nil {
		c.thrown(err)
		return
	}
	d, comp, arch := c.params["distribution"], c.params["component"], c.params["architecture"]
	loc := store.Location{
		Repo: cleanRepo, Distribution: debian.SanitizePath(d), Component: debian.SanitizePath(comp),
		Architecture: debian.SanitizePath(arch), Name: debian.SanitizePath(name), Version: debian.SanitizePath(version),
	}
	s.download(c, loc, name+"_"+version+"_"+arch+".deb",
		loc.Repo+"/"+d+"/"+comp+"/"+arch+"/"+name+"/"+version)
}

func (s *Server) downloadPackage(c *request) {
	loc := location(c.params)
	s.download(c, loc, loc.Name+"_"+loc.Version+"_"+loc.Architecture+".deb", loc.String())
}

func (s *Server) deletePackage(c *request) {
	loc := location(c.params)
	s.writes.Lock()
	deleted, err := s.storage.DeletePackage(loc)
	s.writes.Unlock()
	if err != nil {
		c.thrown(err)
		return
	}
	if !deleted {
		c.errorBody(404, "Package not found")
		return
	}
	s.log.Access("action", "delete", "keyId", c.apiKey.Val("id"), "ip", c.ip, "path", loc.String())
	c.empty(204)
}
