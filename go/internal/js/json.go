package js

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"
)

// Parse is JSON.parse: object key order is kept and duplicate keys keep their
// first position with the last value.
func Parse(data []byte) (any, error) {
	if !json.Valid(data) {
		return nil, errors.New("Unexpected token in JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	return parseValue(d, 0)
}

const maxDepth = 5000

func parseValue(d *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("Maximum call stack size exceeded")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch v := t.(type) {
	case json.Delim:
		switch v {
		case '{':
			o := New()
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return nil, err
				}
				val, err := parseValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				o.Set(k.(string), val)
			}
			_, err := d.Token()
			return o, err
		case '[':
			a := []any{}
			for d.More() {
				val, err := parseValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				a = append(a, val)
			}
			_, err := d.Token()
			return a, err
		}
		return nil, fmt.Errorf("unexpected delimiter %v", v)
	case json.Number:
		f, _ := strconv.ParseFloat(string(v), 64) // out of range -> ±Inf, as in JS
		return f, nil
	}
	return t, nil
}

// Stringify is JSON.stringify(v).
func Stringify(v any) []byte {
	var b bytes.Buffer
	write(&b, v, "", "")
	return b.Bytes()
}

// Indented is JSON.stringify(v, null, 2).
func Indented(v any) []byte {
	var b bytes.Buffer
	write(&b, v, "  ", "")
	return b.Bytes()
}

func write(b *bytes.Buffer, v any, step, cur string) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			b.WriteString("null")
		} else {
			b.WriteString(FormatNumber(x))
		}
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case string:
		writeString(b, x)
	case []string:
		a := make([]any, len(x))
		for i, s := range x {
			a[i] = s
		}
		write(b, a, step, cur)
	case []*Object:
		a := make([]any, len(x))
		for i, s := range x {
			a[i] = s
		}
		write(b, a, step, cur)
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return
		}
		inner := cur + step
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			newline(b, step, inner)
			write(b, e, step, inner)
		}
		newline(b, step, cur)
		b.WriteByte(']')
	case *Object:
		if x == nil {
			b.WriteString("null")
			return
		}
		keys := x.Keys()
		if len(keys) == 0 {
			b.WriteString("{}")
			return
		}
		inner := cur + step
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			newline(b, step, inner)
			writeString(b, k)
			b.WriteByte(':')
			if step != "" {
				b.WriteByte(' ')
			}
			write(b, x.m[k], step, inner)
		}
		newline(b, step, cur)
		b.WriteByte('}')
	default:
		panic(fmt.Sprintf("js: cannot stringify %T", v))
	}
}

func newline(b *bytes.Buffer, step, indent string) {
	if step != "" {
		b.WriteByte('\n')
		b.WriteString(indent)
	}
}

// writeString escapes exactly what JSON.stringify escapes (unlike
// encoding/json it leaves <, >, &, U+2028 and U+2029 alone).
func writeString(b *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	if !utf8.ValidString(s) {
		s = DecodeUTF8([]byte(s))
	}
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			b.WriteString(`\"`)
		case c == '\\':
			b.WriteString(`\\`)
		case c >= 0x20:
			b.WriteByte(c)
		case c == '\b':
			b.WriteString(`\b`)
		case c == '\f':
			b.WriteString(`\f`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		default:
			b.WriteString(`\u00`)
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	b.WriteByte('"')
}
