package server

import (
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/store"
)

// aptCache holds generated indexes until their repo's revision changes.
type aptCache struct {
	mu      sync.Mutex
	entries map[string]*aptEntry
}

type aptEntry struct {
	rev      int
	once     sync.Once
	buf, gz  []byte
	buildErr error
}

func (s *Server) cached(repo, key string, build func() (buf, gz []byte, err error)) ([]byte, []byte, error) {
	rev := s.storage.Revision(repo)
	s.apt.mu.Lock()
	e := s.apt.entries[key]
	if e == nil || e.rev != rev {
		e = &aptEntry{rev: rev}
		s.apt.entries[key] = e
	}
	s.apt.mu.Unlock()
	e.once.Do(func() { e.buf, e.gz, e.buildErr = build() })
	if e.buildErr != nil {
		s.apt.mu.Lock()
		if s.apt.entries[key] == e {
			delete(s.apt.entries, key)
		}
		s.apt.mu.Unlock()
	}
	return e.buf, e.gz, e.buildErr
}

var reLeadingSpace = regexp.MustCompile(`^[\t\n\v\f\r \x{a0}\x{feff}\x{2028}\x{2029}\p{Zs}]*`)

// packagesContent renders a Packages index.
func (s *Server) packagesContent(packages []*js.Object) ([]byte, error) {
	var out bytes.Buffer
	for _, pkg := range packages {
		arch := pkg.Field("architecture")
		filename := "pool/" + pkg.Field("distribution") + "/" + pkg.Field("component") + "/" + arch + "/" +
			pkg.Field("name") + "_" + pkg.Field("version") + "_" + arch + ".deb"
		sum, err := s.storage.EnsureMd5(pkg)
		if err != nil {
			return nil, err
		}
		line := func(label, value string) {
			out.WriteString(label)
			out.WriteString(": ")
			out.WriteString(value)
			out.WriteByte('\n')
		}
		optional := func(label, key string) {
			if v := pkg.Val(key); js.Truthy(v) {
				line(label, js.ToString(v))
			}
		}
		line("Package", pkg.Field("name"))
		line("Version", pkg.Field("version"))
		line("Architecture", arch)
		optional("Maintainer", "maintainer")
		// Multi-Arch only when the deb declares it; see src/routes/apt.ts.
		optional("Multi-Arch", "multiArch")
		optional("Homepage", "homepage")
		optional("Section", "section")
		optional("Priority", "priority")
		optional("Pre-Depends", "preDepends")
		optional("Depends", "depends")
		optional("Suggests", "suggests")
		optional("Conflicts", "conflicts")
		optional("Breaks", "breaks")
		optional("Replaces", "replaces")
		optional("Provides", "provides")
		if v := pkg.Val("installedSize"); v != nil {
			line("Installed-Size", js.ToString(v))
		}
		line("Filename", filename)
		line("Size", pkg.Field("size"))
		line("SHA256", pkg.Field("sha256"))
		if js.Truthy(sum) {
			line("MD5sum", js.ToString(sum))
		}

		raw := pkg.Field("name") + " " + pkg.Field("version")
		if v := pkg.Val("description"); v != nil {
			str, ok := v.(string)
			if !ok {
				return nil, &store.Error{Message: "rawDesc.split is not a function"}
			}
			raw = str
		}
		lines := strings.Split(raw, "\n")
		for i := 1; i < len(lines); i++ {
			lines[i] = " " + reLeadingSpace.ReplaceAllString(lines[i], "")
		}
		description := strings.Join(lines, "\n")
		line("Description", description)
		descSum := md5.Sum([]byte(description + "\n"))
		line("Description-md5", hex.EncodeToString(descSum[:]))
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

// packagesEntry is one component/arch index, including Architecture: all.
func (s *Server) packagesEntry(repo, distribution, component, arch string) ([]byte, []byte, error) {
	key := "packages|" + repo + "|" + distribution + "|" + component + "|" + arch
	return s.cached(repo, key, func() ([]byte, []byte, error) {
		list, err := s.storage.ListPackages(store.Filter{Repo: repo, Distribution: distribution, Component: component})
		if err != nil {
			return nil, nil, err
		}
		var matching []*js.Object
		for _, p := range list {
			if a := p.Val("architecture"); a == any(arch) || a == any("all") {
				matching = append(matching, p)
			}
		}
		buf, err := s.packagesContent(matching)
		if err != nil {
			return nil, nil, err
		}
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		if _, err := zw.Write(buf); err != nil {
			return nil, nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, nil, err
		}
		return buf, gz.Bytes(), nil
	})
}

func (s *Server) releaseContent(repo, distribution string) ([]byte, error) {
	packages, err := s.storage.ListPackages(store.Filter{Repo: repo, Distribution: distribution})
	if err != nil {
		return nil, err
	}
	var components, architectures []string
	seenComponent, seenArch := map[string]bool{}, map[string]bool{}
	add := func(list *[]string, seen map[string]bool, v string) {
		if !seen[v] {
			seen[v] = true
			*list = append(*list, v)
		}
	}
	for _, p := range packages {
		add(&components, seenComponent, p.Field("component"))
	}
	for _, p := range packages {
		if p.Val("architecture") != any("all") {
			add(&architectures, seenArch, p.Field("architecture"))
		}
	}
	add(&architectures, seenArch, "amd64")

	now := time.Now().UTC().Format(http.TimeFormat)
	var md5Lines, shaLines []string
	for _, component := range components {
		for _, arch := range architectures {
			buf, _, err := s.packagesEntry(repo, distribution, component, arch)
			if err != nil {
				return nil, err
			}
			if len(buf) == 0 {
				continue
			}
			m, h := md5.Sum(buf), sha256.Sum256(buf)
			tail := " " + strconv.Itoa(len(buf)) + " " + component + "/binary-" + arch + "/Packages"
			md5Lines = append(md5Lines, " "+hex.EncodeToString(m[:])+tail)
			shaLines = append(shaLines, " "+hex.EncodeToString(h[:])+tail)
		}
	}
	lines := []string{
		"Origin: Pository",
		"Label: Pository",
		"Suite: " + distribution,
		"Codename: pository-" + repo + "-" + distribution,
		"Date: " + now,
		"Architectures: " + strings.Join(architectures, " "),
		"Components: " + strings.Join(components, " "),
		"Description: Pository repository for " + repo,
		"MD5Sum:",
	}
	lines = append(lines, md5Lines...)
	lines = append(lines, "SHA256:")
	lines = append(lines, shaLines...)
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

func (s *Server) registerApt() {
	const text = "text/plain; charset=utf-8"
	s.add("GET", "/apt/:repo/dists/:distribution/Release", nil, func(c *request) {
		repo, distribution := c.params["repo"], c.params["distribution"]
		buf, _, err := s.cached(repo, "release|"+repo+"|"+distribution, func() ([]byte, []byte, error) {
			b, err := s.releaseContent(repo, distribution)
			return b, nil, err
		})
		if err != nil {
			c.thrown(err)
			return
		}
		c.write(200, text, buf)
	})
	index := func(gz bool) func(*request) {
		return func(c *request) {
			p := c.params
			buf, zipped, err := s.packagesEntry(p["repo"], p["distribution"], p["component"], p["arch"])
			if err != nil {
				c.thrown(err)
				return
			}
			if gz {
				c.write(200, "application/gzip", zipped)
				return
			}
			c.write(200, text, buf)
		}
	}
	s.add("GET", "/apt/:repo/dists/:distribution/:component/binary-:arch/Packages", nil, index(false))
	s.add("GET", "/apt/:repo/dists/:distribution/:component/binary-:arch/Packages.gz", nil, index(true))

	// Pool download, public like the rest of /apt. Params are used as the
	// TypeScript uses them.
	s.add("GET", "/apt/:repo/pool/:distribution/:component/:arch/:filename", nil, func(c *request) {
		p := c.params
		filename := p["filename"]
		m := reDebName.FindStringSubmatch(filename)
		if m == nil {
			c.errorBody(400, "Invalid filename format")
			return
		}
		path := filepath.Join(s.storage.Root(), p["repo"], p["distribution"], p["component"], p["arch"], m[1], m[2], "package.deb")
		st, err := os.Stat(path)
		if err != nil {
			c.errorBody(404, "Package not found")
			return
		}
		disposition, ok := headerValue(`attachment; filename="` + filename + `"`)
		if !ok {
			c.fail(500, "ERR_INVALID_CHAR", `Invalid character in header content ["content-disposition"]`)
			return
		}
		h := c.w.Header()
		h.Set("Content-Type", "application/vnd.debian.binary-package")
		h.Set("Content-Disposition", disposition)
		s.sendFile(c, path, st.Size())
	})
}
