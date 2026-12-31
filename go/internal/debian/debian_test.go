package debian

import (
	"strings"
	"testing"
	"time"
)

// Cases from tests/debian-version.test.ts.
func TestCompareVersions(t *testing.T) {
	less := [][2]string{
		{"1.2", "1.10"}, {"9", "10"}, {"1.0.9", "1.0.10"}, {"1.002", "1.3"},
		{"9.9", "1:0.1"}, {"1:1.0", "2:0.1"},
		{"1.0-1", "1.0-2"}, {"1.0-2", "1.0-10"}, {"1.0-9", "1.1-1"}, {"1.0", "1.0-1"},
		{"1.0~rc1", "1.0"}, {"1.0~rc1", "1.0~rc2"}, {"1.0~~", "1.0~"}, {"1.0~", "1.0"},
		{"1.0~rc1-1", "1.0-1"}, {"1.0-1~bpo1", "1.0-1"},
		{"1.0", "1.0a"}, {"1.0a", "1.0+"}, {"1.0a", "1.0b"}, {"1.0+dfsg", "1.0+dfsg1"}, {"1.0", "1.0+git1"},
		{"2.36.1-8+deb11u1", "2.36.1-8+deb11u2"}, {"1.2.3", "1.2.3+b1"}, {"0.9.9", "0.10.0"},
		{"1.0.0-1ubuntu1", "1.0.0-1ubuntu2"}, {"2.0~beta1-1", "2.0-1"},
		{"1.99999999999999999999", "1.100000000000000000000"},
	}
	for _, c := range less {
		if CompareVersions(c[0], c[1]) >= 0 || CompareVersions(c[1], c[0]) <= 0 {
			t.Errorf("want %s < %s", c[0], c[1])
		}
	}
	for _, c := range [][2]string{{"1.01", "1.1"}, {"0:1.0", "1.0"}, {"1.2.3-4", "1.2.3-4"}} {
		if CompareVersions(c[0], c[1]) != 0 {
			t.Errorf("want %s == %s", c[0], c[1])
		}
	}
}

func TestParseVersion(t *testing.T) {
	for in, want := range map[string]Version{
		"1:2.3-4": {1, "2.3", "4"}, "2.3": {0, "2.3", ""}, "1.2-3-4": {0, "1.2-3", "4"}, "a:1": {0, "a:1", ""},
	} {
		if got := ParseVersion(in); got != want {
			t.Errorf("ParseVersion(%q) = %+v, want %+v", in, got, want)
		}
	}
}

// Cases from tests/debian-validator.test.ts.
func TestSanitizeAndValidators(t *testing.T) {
	for in, want := range map[string]string{
		"foo/bar": "foobar", `foo\bar`: "foobar", "..": "", "../foo": "foo", "foo/../bar": "foobar",
		".hidden": "hidden", "...foo": "foo", "normal-name": "normal-name", "....//x": "x",
	} {
		if got := SanitizePath(in); got != want {
			t.Errorf("SanitizePath(%q) = %q, want %q", in, got, want)
		}
	}
	check := func(name string, f func(string) bool, good, bad []string) {
		for _, s := range good {
			if !f(s) {
				t.Errorf("%s(%q) should be true", name, s)
			}
		}
		for _, s := range bad {
			if f(s) {
				t.Errorf("%s(%q) should be false", name, s)
			}
		}
	}
	check("name", IsValidPackageName, []string{"package", "lib-foo", "lib+foo", "lib.foo", "0ad"}, []string{"", "-foo", ".foo", "foo bar", "foo/bar", "\u212a"})
	check("version", IsValidVersion, []string{"1.0.0", "1.0.0-1", "1:1.0.0", "1.0.0~beta1", "2.0+dfsg1"}, []string{"", "-1.0.0", "1.0.0 ", "1\n"})
	check("arch", IsValidArchitecture, []string{"all", "amd64", "arm64", "i386", "armhf", "custom-arch", "AMD64"}, []string{"", "123", "-invalid"})
}

func TestValidateRejects(t *testing.T) {
	for in, want := range map[string]string{
		"not an ar": "ar archive",
		"":          "ar archive",
		"!<arch>\n" + "testfile        0           0     0     100644  4         `\ntest": "debian-binary",
		// A negative member size must terminate.
		"!<arch>\n" + "testfile        0           0     0     100644  -60       `\n": "debian-binary",
	} {
		r := Validate([]byte(in))
		if r.Valid || !strings.Contains(r.Error, want) {
			t.Errorf("Validate(%q) = %+v, want error containing %q", in, r, want)
		}
	}
}

// A tiny compressed control file can hold a great many continuation lines.
func TestControlParsingIsLinear(t *testing.T) {
	content := "Package: p\nDescription: d\n" + strings.Repeat(" x\n", 500_000)
	start := time.Now()
	c := ParseControlFile(content)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("parsing took %v", d)
	}
	if got := len(c.Str("Description")); got != 1+3*500_000 {
		t.Fatalf("description length %d", got)
	}
}
