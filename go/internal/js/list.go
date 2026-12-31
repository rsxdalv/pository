package js

import (
	"fmt"
	"strings"
)

// Includes is list.includes(v) where list came from YAML or JSON and may be an
// array or (by mistake) a string, in which case JavaScript does a substring test.
func Includes(list any, v any, name string) (bool, error) {
	switch l := list.(type) {
	case []any:
		for _, e := range l {
			if same(e, v) {
				return true, nil
			}
		}
		return false, nil
	case []string:
		for _, e := range l {
			if s, ok := v.(string); ok && s == e {
				return true, nil
			}
		}
		return false, nil
	case string:
		return strings.Contains(l, ToString(v)), nil
	case nil:
		return false, fmt.Errorf("Cannot read properties of null (reading 'includes')")
	}
	return false, fmt.Errorf("%s.includes is not a function", name)
}

func same(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool, float64, string:
		return x == b
	}
	return false // objects compare by identity
}

// ListLen is list.length (0 when it has none).
func ListLen(list any) int {
	switch l := list.(type) {
	case []any:
		return len(l)
	case []string:
		return len(l)
	case string:
		return Length(l)
	}
	return 0
}
