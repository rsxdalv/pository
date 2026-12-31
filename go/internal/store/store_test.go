package store

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
)

// Hashes written by node-argon2 for the made-up key "made-up-test-key".
func TestVerifyNodeArgon2Hashes(t *testing.T) {
	for _, h := range []string{
		"$argon2id$v=19$m=65536,t=3,p=4$vzTKtPMQuiV+YscdfKPiuQ$cm7o1Qxa8M2+5SQfvOQf7nD/9ymzC3393wJWXPbnz/I",
		"$argon2i$v=19$m=1024,t=2,p=1$JmZPn9Qu99+hsd0LeYCYNQ$mZimrqkB4ZoawEcukRqDa2R+Q/FYHJ2C/5QE1GhQ99g",
	} {
		if !VerifyHash(h, "made-up-test-key") {
			t.Errorf("should verify %s", h)
		}
		if VerifyHash(h, "another") {
			t.Errorf("should not verify %s", h)
		}
	}
	for _, bad := range []string{"", "x", "$argon2id$v=19$m=1,t=0,p=0$aa$bb", "$2b$10$abc"} {
		if VerifyHash(bad, "k") {
			t.Errorf("accepted %q", bad)
		}
	}
}

// Cases from tests/api-keys.test.ts.
func TestKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-keys.json")
	keys, err := NewKeys(path, "admin-key")
	if err != nil {
		t.Fatal(err)
	}
	id, key, err := keys.Create("write", "d", js.New("repos", []any{"repo1"}))
	if err != nil {
		t.Fatal(err)
	}
	got, err := keys.Validate(key)
	if err != nil || got == nil || got.Str("id") != id || got.Str("lastUsed") == "" {
		t.Fatalf("validate: %v %v", got, err)
	}
	if k, _ := keys.Validate("invalid-key"); k != nil {
		t.Error("invalid key accepted")
	}
	if k, _ := keys.Validate("admin-key"); k == nil || k.Str("role") != "admin" {
		t.Error("admin key rejected")
	}
	for _, c := range []struct {
		role, repo string
		want       bool
	}{{"read", "", true}, {"write", "repo1", true}, {"write", "repo2", false}, {"admin", "", false}} {
		if ok, _ := HasPermission(got, c.role, c.repo, ""); ok != c.want {
			t.Errorf("HasPermission(%s, %s) = %v", c.role, c.repo, ok)
		}
	}
	list, _ := keys.List()
	if _, has := list[0].(*js.Object).Get("hash"); has {
		t.Error("hash listed")
	}

	again, err := NewKeys(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if k, _ := again.Validate(key); k == nil {
		t.Error("persisted key rejected")
	}
	if ok, _ := again.Delete(id); !ok {
		t.Error("delete failed")
	}
	if ok, _ := again.Delete(id); ok {
		t.Error("deleted twice")
	}
	if k, _ := again.Validate(key); k != nil {
		t.Error("deleted key accepted")
	}
	if _, _, err := again.Create("read", logx.Undefined, logx.Undefined); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "description") {
		t.Errorf("undefined fields written: %s", data)
	}
}

// Cases from tests/storage.test.ts.
func TestStorage(t *testing.T) {
	s, err := NewStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	loc := Location{"default", "stable", "main", "amd64", "test-pkg", "1.0.0"}
	meta, err := s.StorePackage(loc, []byte("test content"), "k", js.New())
	if err != nil {
		t.Fatal(err)
	}
	if meta.Val("size") != any(float64(12)) || meta.Str("sha256") == "" || meta.Str("uploadedAt") == "" {
		t.Errorf("metadata %s", js.Stringify(meta))
	}
	if _, ok := s.PackageFile(loc); !ok {
		t.Error("no package file")
	}
	other := loc
	other.Name = "other-pkg"
	if _, err := s.StorePackage(other, []byte("x"), "k", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StorePackage(loc, []byte("updated content"), "k", nil); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListPackages(Filter{}); len(all) != 2 {
		t.Errorf("%d packages", len(all))
	}
	if f, _ := s.ListPackages(Filter{Name: "TEST"}); len(f) != 1 {
		t.Errorf("filtered %d", len(f))
	}
	if ok, _ := s.DeletePackage(loc); !ok {
		t.Error("delete failed")
	}
	if ok, _ := s.DeletePackage(loc); ok {
		t.Error("deleted twice")
	}
	size, count, _ := s.StorageStats()
	if count != 1 || size != 1 || !s.Ready() {
		t.Errorf("stats %v %v", size, count)
	}
}

// Cases from tests/overwrite-policy.test.ts.
func TestDecideOverwrite(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	check := func(existing any, sha, policy string, ref, allowed any, want Decision) {
		t.Helper()
		got, err := DecideOverwrite(existing, sha, policy, ref, allowed)
		if err != nil || got != want {
			t.Errorf("%v %s %s %v: got %s %v, want %s", existing != nil, sha[:1], policy, ref, got, err, want)
		}
	}
	for _, p := range []string{"allow", "default-branch", "reject"} {
		check(nil, a, p, "refs/pull/1/merge", nil, Store)
		check(a, a, p, "refs/pull/1/merge", nil, Unchanged)
	}
	check(a, b, "allow", "refs/pull/9/merge", nil, Store)
	check(a, b, "reject", "refs/heads/main", nil, Conflict)
	check(a, b, "reject", nil, nil, Conflict)
	for _, ref := range []string{"refs/heads/main", "refs/heads/master"} {
		check(a, b, "default-branch", ref, nil, Store)
	}
	for _, ref := range []string{"refs/pull/8/merge", "refs/heads/feat/x", "refs/tags/v1.0.0"} {
		check(a, b, "default-branch", ref, nil, Conflict)
	}
	check(a, b, "default-branch", nil, nil, Store)
	check(a, b, "default-branch", "refs/heads/release", []any{"refs/heads/release"}, Store)
	check(a, b, "default-branch", "refs/heads/main", []any{"refs/heads/release"}, Conflict)
}

// Cases from tests/debian-version.test.ts (selectPrunable).
func TestSelectPrunable(t *testing.T) {
	mk := func(version, uploaded, name string) *js.Object {
		return js.New("name", name, "version", version, "architecture", "amd64", "uploadedAt", uploaded,
			"repo", "default", "distribution", "stable", "component", "main")
	}
	old := "2024-01-01T00:00:00.000Z"
	versions := func(p []*js.Object) string {
		var v []string
		for _, x := range p {
			v = append(v, x.Str("version"))
		}
		sort.Strings(v)
		return strings.Join(v, " ")
	}
	check := func(pkgs []*js.Object, keep, age any, protect string, now time.Time, want string) {
		t.Helper()
		got, err := SelectPrunable(pkgs, keep, age, func(p *js.Object) bool { return p.Str("version") == protect }, now)
		if err != nil || versions(got) != want {
			t.Errorf("got %q %v, want %q", versions(got), err, want)
		}
	}
	march := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	four := []*js.Object{mk("1.10", old, "a"), mk("1.2", old, "a"), mk("1.9", old, "a"), mk("1.0~rc1", old, "a")}
	check(four, 2.0, nil, "", march, "1.0~rc1 1.2")
	check([]*js.Object{mk("1", old, "a"), mk("2", old, "a"), mk("1", old, "b")}, 1.0, nil, "", march, "1")
	check([]*js.Object{mk("1", old, "a"), mk("2", old, "a"), mk("3", old, "a")}, 1.0, nil, "1", march, "2")
	check([]*js.Object{mk("1", old, "a"), mk("2", "2024-02-28T00:00:00Z", "a"), mk("3", "2024-02-29T00:00:00Z", "a")}, 1.0, 30.0, "", march, "1")
	check([]*js.Object{mk("1", old, "a"), mk("2", old, "a")}, nil, 30.0, "", march.AddDate(1, 0, 0), "1")
	check([]*js.Object{mk("1", old, "a"), mk("2", old, "a")}, nil, nil, "", march, "")

	broken := mk("1", old, "a")
	broken.Delete("version")
	if _, err := SelectPrunable([]*js.Object{mk("2", old, "a"), broken}, 1.0, nil, nil, march); err == nil {
		t.Error("an entry without a version must stop the prune")
	}
}

// A damaged index entry must never turn into a delete of a parent directory.
func TestLocationOfNeedsEveryField(t *testing.T) {
	p := js.New("repo", "r", "distribution", "d", "component", "c", "architecture", "a", "name", "n")
	if _, err := LocationOf(p); err == nil {
		t.Error("missing version accepted")
	}
}
