// Package js reproduces the parts of JavaScript that decide Pository's bytes:
// JSON.parse/JSON.stringify (object key order, number and string formatting),
// String(), truthiness, trim(), parseInt() and lossy UTF-8 decoding.
//
// Values are nil (null), bool, float64, string, []any and *Object. "undefined"
// is represented by a missing object key.
package js

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// Object is a JSON object that remembers insertion order, like a JS object.
type Object struct {
	keys []string
	m    map[string]any
}

// New returns an empty object, optionally filled from key/value pairs.
func New(kv ...any) *Object {
	o := &Object{m: map[string]any{}}
	for i := 0; i+1 < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

// Get returns the value and whether the key is present (absent means undefined).
func (o *Object) Get(k string) (any, bool) {
	if o == nil {
		return nil, false
	}
	v, ok := o.m[k]
	return v, ok
}

// Val returns the value, or nil when absent.
func (o *Object) Val(k string) any {
	v, _ := o.Get(k)
	return v
}

// Str returns the value when it is a string, else "".
func (o *Object) Str(k string) string {
	s, _ := o.Val(k).(string)
	return s
}

// Set stores a value, keeping the key's position when it already exists.
func (o *Object) Set(k string, v any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

// Delete removes a key.
func (o *Object) Delete(k string) {
	if _, ok := o.m[k]; !ok {
		return
	}
	delete(o.m, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

// Len is the number of keys.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// Keys returns keys in JavaScript property order: array indexes ascending
// first, then the rest in insertion order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	var idx []uint64
	var rest []string
	for _, k := range o.keys {
		if n, ok := arrayIndex(k); ok {
			idx = append(idx, n)
		} else {
			rest = append(rest, k)
		}
	}
	if len(idx) == 0 {
		return rest
	}
	sort.Slice(idx, func(i, j int) bool { return idx[i] < idx[j] })
	out := make([]string, 0, len(o.keys))
	for _, n := range idx {
		out = append(out, strconv.FormatUint(n, 10))
	}
	return append(out, rest...)
}

func arrayIndex(k string) (uint64, bool) {
	if k == "" || len(k) > 10 || (len(k) > 1 && k[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < '0' || k[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(k, 10, 64)
	if err != nil || n >= math.MaxUint32 {
		return 0, false
	}
	return n, true
}

// Clone is a shallow copy ({...o}).
func (o *Object) Clone() *Object {
	n := New()
	if o != nil {
		for _, k := range o.keys {
			n.Set(k, o.m[k])
		}
	}
	return n
}

// Assign copies src's keys into o ({...o, ...src}).
func (o *Object) Assign(src *Object) *Object {
	for _, k := range src.Keys() {
		o.Set(k, src.m[k])
	}
	return o
}

// Truthy is JavaScript truthiness.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case int:
		return x != 0
	case int64:
		return x != 0
	case string:
		return x != ""
	}
	return true
}

// FormatNumber is Number.prototype.toString().
func FormatNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	abs := math.Abs(f)
	if abs >= 1e-6 && abs < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	// Go pads exponents to two digits; JavaScript does not.
	if i := strings.IndexByte(s, 'e'); i >= 0 && len(s) == i+4 && s[i+2] == '0' {
		s = s[:i+2] + s[i+3:]
	}
	return s
}

// ToString is String(v). Pass present=false for undefined via Field.
func ToString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return FormatNumber(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case string:
		return x
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				parts[i] = ToString(e)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// Field is String(o[k]), "undefined" when the key is absent.
func (o *Object) Field(k string) string {
	v, ok := o.Get(k)
	if !ok {
		return "undefined"
	}
	return ToString(v)
}

// ToNumber is Number(v).
func ToNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		s := Trim(x)
		if s == "" {
			return 0
		}
		if len(s) > 2 && s[0] == '0' {
			base := 0
			switch s[1] {
			case 'x', 'X':
				base = 16
			case 'o', 'O':
				base = 8
			case 'b', 'B':
				base = 2
			}
			if base != 0 {
				n, err := strconv.ParseUint(s[2:], base, 64)
				if err != nil {
					return math.NaN()
				}
				return float64(n)
			}
		}
		if s == "Infinity" || s == "+Infinity" {
			return math.Inf(1)
		}
		if s == "-Infinity" {
			return math.Inf(-1)
		}
		if strings.Trim(s, "0123456789+-.eE") != "" {
			return math.NaN()
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil && !strings.Contains(err.Error(), "range") {
			return math.NaN()
		}
		return f
	case []any:
		return ToNumber(ToString(x))
	}
	return math.NaN()
}
