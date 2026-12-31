package store

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rsxdalv/pository/go/internal/debian"
	"github.com/rsxdalv/pository/go/internal/js"
)

// Overrides is the API-managed OIDC allowlist (oidc-overrides.json).
type Overrides struct {
	path string
	mu   sync.Mutex
	m    *js.Object
}

// LoadOverrides reads the file if it exists.
func LoadOverrides(path string) (*Overrides, error) {
	o := &Overrides{path: path, m: js.New()}
	if !exists(path) {
		return o, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := js.Parse([]byte(js.DecodeUTF8(data)))
	if err != nil {
		return nil, err
	}
	if m, ok := v.(*js.Object); ok {
		o.m = m
	}
	return o, nil
}

func (o *Overrides) save() error {
	if err := os.MkdirAll(filepath.Dir(o.path), 0o777); err != nil {
		return err
	}
	return writeJSON(o.path, o.m)
}

// All returns a copy of the map.
func (o *Overrides) All() *js.Object {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.m.Clone()
}

// Upsert sets a repository's allowed packages.
func (o *Overrides) Upsert(repo string, packages any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if repo != "__proto__" { // assigning it does not create a key in JavaScript
		o.m.Set(repo, packages)
	}
	return o.save()
}

// Remove drops a repository.
func (o *Overrides) Remove(repo string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.m.Delete(repo)
	return o.save()
}

// Decision on an upload whose version may already exist.
type Decision string

// Decisions.
const (
	Store     Decision = "store"
	Unchanged Decision = "unchanged"
	Conflict  Decision = "conflict"
)

// DecideOverwrite mirrors overwrite-policy.ts. ref is nil for API-key uploads;
// existing is nil when the version is new. allowedRefs nil means the default.
func DecideOverwrite(existing any, newSha256, policy string, ref any, allowedRefs any) (Decision, error) {
	if !js.Truthy(existing) {
		return Store, nil
	}
	if existing == any(newSha256) {
		return Unchanged, nil
	}
	switch policy {
	case "allow":
		return Store, nil
	case "reject":
		return Conflict, nil
	}
	if ref == nil {
		return Store, nil
	}
	if allowedRefs == nil {
		allowedRefs = []any{"refs/heads/main", "refs/heads/master"}
	}
	ok, err := js.Includes(allowedRefs, ref, "allowed")
	if err != nil {
		return "", typeError(err.Error())
	}
	if ok {
		return Store, nil
	}
	return Conflict, nil
}

func joinField(p *js.Object, k string) string {
	if v := p.Val(k); v != nil {
		return js.ToString(v)
	}
	return ""
}

// SelectPrunable returns the versions to delete. keepLastN and maxAgeDays are
// nil when unset; protect may be nil.
func SelectPrunable(packages []*js.Object, keepLastN, maxAgeDays any, protect func(*js.Object) bool, now time.Time) ([]*js.Object, error) {
	keep := keepLastN
	if keep == nil && maxAgeDays != nil {
		keep = float64(1)
	}
	result := []*js.Object{}
	if keep == nil {
		return result, nil
	}
	cutoff := math.NaN()
	if maxAgeDays != nil {
		cutoff = float64(now.UnixMilli()) - js.ToNumber(maxAgeDays)*86400000
	}

	var order []string
	groups := map[string][]*js.Object{}
	for _, p := range packages {
		key := strings.Join([]string{
			joinField(p, "repo"), joinField(p, "distribution"), joinField(p, "component"),
			joinField(p, "architecture"), joinField(p, "name"),
		}, "\x00")
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], p)
	}
	for _, key := range order {
		g := groups[key]
		for _, p := range g {
			// compareDebianVersions throws on these as soon as it has two to sort.
			if _, ok := p.Val("version").(string); !ok && len(g) > 1 {
				return nil, typeError("Cannot read properties of undefined (reading 'trim')")
			}
		}
		sort.SliceStable(g, func(i, j int) bool {
			return debian.CompareVersions(g[j].Str("version"), g[i].Str("version")) < 0
		})
		for _, p := range g[sliceStart(js.ToNumber(keep), len(g)):] {
			if protect != nil && protect(p) {
				continue
			}
			if maxAgeDays != nil && !(dateMillis(p.Val("uploadedAt")) < cutoff) {
				continue
			}
			result = append(result, p)
		}
	}
	return result, nil
}

// sliceStart is the start index Array.prototype.slice(n) would use.
func sliceStart(n float64, length int) int {
	switch {
	case math.IsNaN(n):
		return 0
	case n >= float64(length):
		return length
	case n >= 0:
		return int(n)
	case n <= -float64(length):
		return 0
	}
	return length + int(n)
}
