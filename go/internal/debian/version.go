package debian

import (
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/rsxdalv/pository/go/internal/js"
)

// Version is [epoch:]upstream[-revision].
type Version struct {
	Epoch    float64
	Upstream string
	Revision string
}

var reDigits = regexp.MustCompile(`^[0-9]+$`)

// ParseVersion splits a version string (deb-version(7)).
func ParseVersion(v string) Version {
	rest := js.Trim(v)
	p := Version{}
	if i := strings.Index(rest, ":"); i > 0 && reDigits.MatchString(rest[:i]) {
		p.Epoch = js.ParseInt(rest[:i], 10)
		rest = rest[i+1:]
	}
	if i := strings.LastIndex(rest, "-"); i >= 0 {
		p.Upstream, p.Revision = rest[:i], rest[i+1:]
	} else {
		p.Upstream = rest
	}
	return p
}

func isDigit(c uint16) bool { return c >= '0' && c <= '9' }

// order is the sort weight in a non-digit run; ok is false past the end.
func order(c uint16, ok bool) int {
	switch {
	case !ok || isDigit(c):
		return 0
	case c == '~':
		return -1
	case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
		return int(c)
	}
	return int(c) + 256
}

func compareFragment(as, bs string) int {
	a, b := utf16.Encode([]rune(as)), utf16.Encode([]rune(bs))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for (i < len(a) && !isDigit(a[i])) || (j < len(b) && !isDigit(b[j])) {
			aok := i < len(a) && !isDigit(a[i])
			bok := j < len(b) && !isDigit(b[j])
			var ac, bc uint16
			if aok {
				ac = a[i]
			}
			if bok {
				bc = b[j]
			}
			oa, ob := order(ac, aok), order(bc, bok)
			if oa != ob {
				if oa < ob {
					return -1
				}
				return 1
			}
			if aok {
				i++
			}
			if bok {
				j++
			}
		}
		si := i
		for si < len(a) && a[si] == '0' {
			si++
		}
		sj := j
		for sj < len(b) && b[sj] == '0' {
			sj++
		}
		ei := si
		for ei < len(a) && isDigit(a[ei]) {
			ei++
		}
		ej := sj
		for ej < len(b) && isDigit(b[ej]) {
			ej++
		}
		if ei-si != ej-sj {
			if ei-si < ej-sj {
				return -1
			}
			return 1
		}
		for k := 0; k < ei-si; k++ {
			if a[si+k] != b[sj+k] {
				if a[si+k] < b[sj+k] {
					return -1
				}
				return 1
			}
		}
		i, j = ei, ej
	}
	return 0
}

// CompareVersions returns <0, 0 or >0.
func CompareVersions(a, b string) int {
	pa, pb := ParseVersion(a), ParseVersion(b)
	if pa.Epoch != pb.Epoch {
		if pa.Epoch < pb.Epoch {
			return -1
		}
		return 1
	}
	if up := compareFragment(pa.Upstream, pb.Upstream); up != 0 {
		return up
	}
	return compareFragment(pa.Revision, pb.Revision)
}
