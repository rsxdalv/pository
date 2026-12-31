// Package store mirrors src/services: storage, api-keys, oidc-overrides, prune
// and overwrite-policy. It reads and writes the same files as the TypeScript.
package store

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rsxdalv/pository/go/internal/debian"
	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
)

// Error carries the Node error code and message that end up in a 500 body.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func typeError(msg string) error { return &Error{Message: msg} }

// Location identifies one stored package version.
type Location struct {
	Repo, Distribution, Component, Architecture, Name, Version string
}

func (l Location) String() string {
	return l.Repo + "/" + l.Distribution + "/" + l.Component + "/" + l.Architecture + "/" + l.Name + "/" + l.Version
}

// Filter narrows ListPackages. A nil field is unset; query strings may also
// supply []any, which (as in JavaScript) matches nothing or raises.
type Filter struct {
	Repo, Distribution, Component, Architecture, Name, Version any
}

// Storage is the filesystem backend.
type Storage struct {
	root string

	mu    sync.Mutex
	cache map[string]*js.Object
	revs  map[string]int
}

// NewStorage creates the data root if needed.
func NewStorage(root string) (*Storage, error) {
	if _, err := os.Stat(root); err != nil {
		if err := os.MkdirAll(root, 0o777); err != nil {
			return nil, err
		}
	}
	return &Storage{root: root, cache: map[string]*js.Object{}, revs: map[string]int{}}, nil
}

// Root is the data root as configured.
func (s *Storage) Root() string { return s.root }

func (s *Storage) packagePath(l Location) string {
	return filepath.Join(s.root, l.Repo, l.Distribution, l.Component, l.Architecture, l.Name, l.Version)
}

// LocationOf reads the location fields of an index entry. It fails, as
// path.join does, unless all six are strings: a missing one must never turn into
// a shorter path.
func LocationOf(p *js.Object) (Location, error) {
	var v [6]string
	for i, k := range []string{"repo", "distribution", "component", "architecture", "name", "version"} {
		s, ok := p.Val(k).(string)
		if !ok {
			return Location{}, &Error{"ERR_INVALID_ARG_TYPE", `The "path" argument must be of type string.`}
		}
		v[i] = s
	}
	return Location{v[0], v[1], v[2], v[3], v[4], v[5]}, nil
}

// Revision changes whenever a repo's index changes.
func (s *Storage) Revision(repo string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revs[repo]
}

func (s *Storage) indexPath(repo string) string { return filepath.Join(s.root, repo, "index.json") }

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func writeJSON(path string, v any) error { return os.WriteFile(path, js.Indented(v), 0o666) }

func packagesOf(index *js.Object) ([]any, error) {
	p, ok := index.Val("packages").([]any)
	if !ok {
		return nil, typeError("Cannot read properties of undefined (reading 'length')")
	}
	return p, nil
}

// loadIndex returns the cached index, healing entries without a description
// from their .deb on first load. s.mu must be held.
func (s *Storage) loadIndex(repo string) (*js.Object, error) {
	if c, ok := s.cache[repo]; ok {
		return c, nil
	}
	path := s.indexPath(repo)
	if !exists(path) {
		index := js.New("packages", []any{})
		s.cache[repo] = index
		return index, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := js.Parse([]byte(js.DecodeUTF8(data)))
	if err != nil {
		return nil, err
	}
	index, ok := v.(*js.Object)
	if !ok {
		return nil, typeError("Cannot read properties of undefined (reading 'length')")
	}
	packages, err := packagesOf(index)
	if err != nil {
		return nil, err
	}

	healed := false
	for i := range packages {
		pkg, ok := packages[i].(*js.Object)
		if !ok {
			return nil, typeError("Cannot read properties of null (reading 'description')")
		}
		if js.Truthy(pkg.Val("description")) {
			continue
		}
		loc, err := LocationOf(pkg)
		if err != nil {
			return nil, err
		}
		fields := debian.ExtractControl(filepath.Join(s.packagePath(loc), "package.deb"))
		if fields == nil {
			continue
		}
		merged := pkg.Clone().Assign(fields)
		packages[i] = merged
		_ = writeJSON(filepath.Join(s.packagePath(loc), "metadata.json"), merged) // best-effort
		healed = true
	}
	if healed {
		if err := s.saveIndex(repo, index); err != nil {
			return nil, err
		}
	} else {
		s.cache[repo] = index
	}
	return index, nil
}

func (s *Storage) saveIndex(repo string, index *js.Object) error {
	path := s.indexPath(repo)
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	if err := writeJSON(path, index); err != nil {
		return err
	}
	s.cache[repo] = index
	return nil
}

func matches(p *js.Object, l Location) bool {
	return p.Val("name") == any(l.Name) && p.Val("version") == any(l.Version) &&
		p.Val("distribution") == any(l.Distribution) && p.Val("component") == any(l.Component) &&
		p.Val("architecture") == any(l.Architecture)
}

func findEntry(packages []any, l Location) int {
	for i, e := range packages {
		if p, ok := e.(*js.Object); ok && matches(p, l) {
			return i
		}
	}
	return -1
}

// StorePackage writes package.deb, metadata.json and index.json.
func (s *Storage) StorePackage(l Location, file []byte, uploader string, extra *js.Object) (*js.Object, error) {
	dir := s.packagePath(l)
	deb := filepath.Join(dir, "package.deb")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(file)
	md := md5.Sum(file)
	if err := os.WriteFile(deb, file, 0o666); err != nil {
		return nil, err
	}

	if !js.Truthy(extra.Val("description")) {
		if extracted := debian.ExtractControl(deb); extracted != nil {
			extra = extra.Clone().Assign(extracted)
		}
	}

	meta := js.New(
		"name", l.Name,
		"version", l.Version,
		"architecture", l.Architecture,
		"size", float64(len(file)),
		"sha256", hex.EncodeToString(sum[:]),
		"md5", hex.EncodeToString(md[:]),
		"mime", "application/vnd.debian.binary-package",
		"uploadedAt", logx.ISOTime(time.Now()),
		"uploaderKeyId", uploader,
		"repo", l.Repo,
		"distribution", l.Distribution,
		"component", l.Component,
	).Assign(extra)

	// metadata.json is rewritten in place, so writes and reads share the lock.
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := writeJSON(filepath.Join(dir, "metadata.json"), meta); err != nil {
		return nil, err
	}
	index, err := s.loadIndex(l.Repo)
	if err != nil {
		return nil, err
	}
	packages, err := packagesOf(index)
	if err != nil {
		return nil, err
	}
	if i := findEntry(packages, l); i >= 0 {
		packages[i] = meta
	} else {
		index.Set("packages", append(packages, meta))
	}
	if err := s.saveIndex(l.Repo, index); err != nil {
		return nil, err
	}
	s.revs[l.Repo]++
	return meta, nil
}

// EnsureMd5 returns the entry's MD5, computing and persisting it once for
// entries that predate upload-time hashing.
func (s *Storage) EnsureMd5(pkg *js.Object) (any, error) {
	if v := pkg.Val("md5"); js.Truthy(v) {
		return v, nil
	}
	loc, err := LocationOf(pkg)
	if err != nil {
		return nil, err
	}
	dir := s.packagePath(loc)
	f, err := os.Open(filepath.Join(dir, "package.deb"))
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, nil
	}
	sum := hex.EncodeToString(h.Sum(nil))

	s.mu.Lock()
	defer s.mu.Unlock()
	repo := loc.Repo
	index, err := s.loadIndex(repo)
	if err != nil {
		return nil, err
	}
	packages, err := packagesOf(index)
	if err != nil {
		return nil, err
	}
	i := findEntry(packages, loc)
	if i < 0 {
		return sum, nil
	}
	entry := packages[i].(*js.Object)
	if entry.Val("sha256") != pkg.Val("sha256") {
		return sum, nil
	}
	if !js.Truthy(entry.Val("md5")) {
		updated := entry.Clone()
		updated.Set("md5", sum)
		packages[i] = updated
		_ = writeJSON(filepath.Join(dir, "metadata.json"), updated) // best-effort
		if err := s.saveIndex(repo, index); err != nil {
			return nil, err
		}
	}
	return sum, nil
}

// BackfillMd5 hashes entries that lack an MD5.
func (s *Storage) BackfillMd5() error {
	repos, err := s.listRepos()
	if err != nil {
		return err
	}
	for _, repo := range repos {
		list, err := s.ListPackages(Filter{Repo: repo})
		if err != nil {
			return err
		}
		for _, p := range list {
			if !js.Truthy(p.Val("md5")) {
				if _, err := s.EnsureMd5(p); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// PackageFile returns the .deb path if it exists.
func (s *Storage) PackageFile(l Location) (string, bool) {
	p := filepath.Join(s.packagePath(l), "package.deb")
	return p, exists(p)
}

// Metadata reads metadata.json; nil when there is none.
func (s *Storage) Metadata(l Location) (any, error) {
	p := filepath.Join(s.packagePath(l), "metadata.json")
	s.mu.Lock()
	var data []byte
	var err error
	found := exists(p)
	if found {
		data, err = os.ReadFile(p)
	}
	s.mu.Unlock()
	if !found {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return js.Parse([]byte(js.DecodeUTF8(data)))
}

// DeletePackage removes a version and its index entry.
func (s *Storage) DeletePackage(l Location) (bool, error) {
	dir := s.packagePath(l)
	if !exists(dir) {
		return false, nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	index, err := s.loadIndex(l.Repo)
	if err != nil {
		return false, err
	}
	packages, err := packagesOf(index)
	if err != nil {
		return false, err
	}
	if i := findEntry(packages, l); i >= 0 {
		index.Set("packages", append(packages[:i:i], packages[i+1:]...))
		if err := s.saveIndex(l.Repo, index); err != nil {
			return false, err
		}
	}
	s.revs[l.Repo]++
	s.cleanEmptyDirs(filepath.Dir(dir))
	return true, nil
}

func (s *Storage) cleanEmptyDirs(dir string) {
	for dir != s.root && strings.HasPrefix(dir, s.root) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			return
		}
		if syscall.Rmdir(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func (s *Storage) listRepos() ([]string, error) {
	if !exists(s.root) {
		return nil, nil
	}
	entries, err := os.ReadDir(s.root) // sorted by name, like readdirSync
	if err != nil {
		return nil, err
	}
	var repos []string
	for _, e := range entries {
		st, err := os.Stat(filepath.Join(s.root, e.Name()))
		if err != nil {
			return nil, err
		}
		if st.IsDir() {
			repos = append(repos, e.Name())
		}
	}
	return repos, nil
}

func strictMismatch(filter any, v any) bool {
	if !js.Truthy(filter) {
		return false
	}
	want, ok := filter.(string)
	if !ok {
		return true
	}
	got, ok := v.(string)
	return !ok || got != want
}

// ListPackages returns index entries matching the filter.
func (s *Storage) ListPackages(f Filter) ([]*js.Object, error) {
	var repos []string
	if js.Truthy(f.Repo) {
		repo, ok := f.Repo.(string)
		if !ok {
			return nil, &Error{"ERR_INVALID_ARG_TYPE", `The "path" argument must be of type string. Received an instance of Array`}
		}
		repos = []string{repo}
	} else {
		var err error
		if repos, err = s.listRepos(); err != nil {
			return nil, err
		}
	}

	results := []*js.Object{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, repo := range repos {
		index, err := s.loadIndex(repo)
		if err != nil {
			return nil, err
		}
		packages, err := packagesOf(index)
		if err != nil {
			return nil, err
		}
		for _, e := range packages {
			p, ok := e.(*js.Object)
			if !ok {
				return nil, typeError("Cannot read properties of null (reading 'distribution')")
			}
			if strictMismatch(f.Distribution, p.Val("distribution")) ||
				strictMismatch(f.Component, p.Val("component")) ||
				strictMismatch(f.Architecture, p.Val("architecture")) {
				continue
			}
			if js.Truthy(f.Name) {
				name, ok := p.Val("name").(string)
				if !ok {
					return nil, typeError("Cannot read properties of undefined (reading 'toLowerCase')")
				}
				want, ok := f.Name.(string)
				if !ok {
					return nil, typeError("filters.name.toLowerCase is not a function")
				}
				if !strings.Contains(strings.ToLower(name), strings.ToLower(want)) {
					continue
				}
			}
			if strictMismatch(f.Version, p.Val("version")) {
				continue
			}
			results = append(results, p)
		}
	}
	return results, nil
}

func dateMillis(v any) float64 {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return math.NaN()
	}
	return float64(t.UnixMilli())
}

// Stats is the body of GET /api/v1/stats.
func (s *Storage) Stats(now time.Time) (*js.Object, error) {
	all, err := s.ListPackages(Filter{})
	if err != nil {
		return nil, err
	}
	byRepo, byArch := js.New(), js.New()
	names := map[string]bool{}
	total := 0.0

	today := now.UTC().Truncate(24 * time.Hour)
	days := map[string]*js.Object{}
	byDay := []any{}
	for i := 29; i >= 0; i-- {
		date := today.AddDate(0, 0, -i).Format("2006-01-02")
		e := js.New("date", date, "count", float64(0), "size", float64(0))
		days[date] = e
		byDay = append(byDay, e)
	}
	add := func(o *js.Object, k string, n float64) { o.Set(k, js.ToNumber(o.Val(k))+n) }

	for _, p := range all {
		size := math.NaN()
		if v, ok := p.Get("size"); ok {
			size = js.ToNumber(v)
		}
		total += size
		names[p.Field("name")] = true
		repo := p.Field("repo")
		r, _ := byRepo.Val(repo).(*js.Object)
		if r == nil {
			r = js.New("count", float64(0), "size", float64(0))
			byRepo.Set(repo, r)
		}
		add(r, "count", 1)
		add(r, "size", size)
		add(byArch, p.Field("architecture"), 1)
		up := p.Field("uploadedAt")
		if len(up) > 10 {
			up = up[:10]
		}
		if day := days[up]; day != nil {
			add(day, "count", 1)
			add(day, "size", size)
		}
	}

	recent := append([]*js.Object{}, all...)
	sort.SliceStable(recent, func(i, j int) bool {
		return dateMillis(recent[i].Val("uploadedAt")) > dateMillis(recent[j].Val("uploadedAt"))
	})
	if len(recent) > 10 {
		recent = recent[:10]
	}
	return js.New(
		"totalSize", total,
		"versionCount", float64(len(all)),
		"packageCount", float64(len(names)),
		"byRepo", byRepo,
		"byArchitecture", byArch,
		"uploadsByDay", byDay,
		"recentUploads", recent,
	), nil
}

// StorageStats feeds /metrics.
func (s *Storage) StorageStats() (totalSize float64, count int, err error) {
	all, err := s.ListPackages(Filter{})
	if err != nil {
		return 0, 0, err
	}
	for _, p := range all {
		totalSize += js.ToNumber(p.Val("size"))
		count++
	}
	return totalSize, count, nil
}

// Ready reports whether the data root is readable and writable.
func (s *Storage) Ready() bool {
	const readWrite = 4 | 2
	return syscall.Access(s.root, readWrite) == nil
}
