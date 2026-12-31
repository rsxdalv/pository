package server

import (
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/rsxdalv/pository/go/internal/js"
)

// URL decoding and matching as done by find-my-way (Fastify's router).

const maxParamLength = 100

// reserved characters stay encoded in the path and are decoded inside params.
func reservedEscape(h, l byte) (byte, bool) {
	switch strings.ToUpper(string([]byte{h, l})) {
	case "25":
		return '%', true
	case "23":
		return '#', true
	case "24":
		return '$', true
	case "26":
		return '&', true
	case "2B":
		return '+', true
	case "2C":
		return ',', true
	case "2F":
		return '/', true
	case "3A":
		return ':', true
	case "3B":
		return ';', true
	case "3D":
		return '=', true
	case "3F":
		return '?', true
	case "40":
		return '@', true
	}
	return 0, false
}

var errBadURL = errors.New("bad url")

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// decodeURI decodes every escape except those of reserved characters.
func decodeURI(s string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '%' {
			out.WriteByte(s[i])
			i++
			continue
		}
		var bytes []byte
		start := i
		for i < len(s) && s[i] == '%' {
			if i+2 >= len(s) {
				return "", errBadURL
			}
			h, ok1 := unhex(s[i+1])
			l, ok2 := unhex(s[i+2])
			if !ok1 || !ok2 {
				return "", errBadURL
			}
			b := h<<4 | l
			if len(bytes) == 0 && b < 0x80 {
				if _, res := reservedEscape(s[i+1], s[i+2]); res && b != '%' {
					out.WriteString(s[i : i+3])
				} else {
					out.WriteByte(b)
				}
				i += 3
				break
			}
			if len(bytes) > 0 && b&0xC0 != 0x80 {
				return "", errBadURL
			}
			bytes = append(bytes, b)
			i += 3
			if utf8.FullRune(bytes) {
				break
			}
		}
		if len(bytes) > 0 {
			r, n := utf8.DecodeRune(bytes)
			if (r == utf8.RuneError && n <= 1) || n != len(bytes) {
				return "", errBadURL
			}
			out.Write(bytes)
		}
		if i == start {
			return "", errBadURL
		}
	}
	return out.String(), nil
}

type target struct {
	path        string
	query       string
	decodeParam bool
}

// splitURL is safeDecodeURI.
func splitURL(raw string) (target, error) {
	path := raw
	query := ""
	decode, decodeParam := false, false
	for i := 1; i < len(path); i++ {
		switch path[i] {
		case '%':
			var h, l byte
			if i+2 < len(path) {
				h, l = path[i+1], path[i+2]
			}
			if _, ok := reservedEscape(h, l); !ok {
				decode = true
				continue
			}
			decodeParam = true
			if h == '2' && l == '5' {
				// Keep "%25" from being decoded twice.
				decode = true
				path = path[:i+1] + "25" + path[i+1:]
				i += 2
			}
			i += 2
		case '?', '#':
			query = path[i+1:]
			path = path[:i]
		}
	}
	if decode {
		var err error
		if path, err = decodeURI(path); err != nil {
			return target{}, err
		}
	}
	return target{path, query, decodeParam}, nil
}

func decodeParam(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if c, ok := reservedEscape(s[i+1], s[i+2]); ok {
				out.WriteByte(c)
				i += 2
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

type route struct {
	method   string
	segments []string // "lit", ":name", "lit-:name" or "*"
	// pre is the route's permission check; it has replied when it returns false.
	pre       func(*request) bool
	handle    func(*request)
	unlimited bool // not rate limited
}

func (s *Server) add(method, pattern string, pre func(*request) bool, handle func(*request)) {
	s.routes = append(s.routes, &route{method: method, segments: strings.Split(pattern[1:], "/"), pre: pre, handle: handle})
}

// match finds the route and params for a decoded path.
func (s *Server) match(method string, t target) (*route, map[string]string) {
	if method == "HEAD" {
		method = "GET"
	}
	if !strings.HasPrefix(t.path, "/") {
		return nil, nil
	}
	segs := strings.Split(t.path[1:], "/")
	param := func(v string) string {
		if t.decodeParam {
			return decodeParam(v)
		}
		return v
	}
next:
	for _, r := range s.routes {
		if r.method != method {
			continue
		}
		params := map[string]string{}
		tooLong := false
		for i, want := range r.segments {
			if want == "*" {
				if i >= len(segs) {
					continue next
				}
				params["*"] = param(strings.Join(segs[i:], "/"))
				return r, params
			}
			if i >= len(segs) {
				continue next
			}
			if c := strings.IndexByte(want, ':'); c >= 0 {
				if !strings.HasPrefix(segs[i], want[:c]) {
					continue next
				}
				v := param(segs[i][c:])
				if js.Length(v) > maxParamLength {
					tooLong = true
				}
				params[want[c+1:]] = v
			} else if segs[i] != want {
				continue next
			}
		}
		if len(segs) != len(r.segments) {
			continue
		}
		if tooLong {
			return nil, nil
		}
		return r, params
	}
	return nil, nil
}

// parseQuery is fast-querystring: repeated keys become arrays.
func parseQuery(q string) map[string]any {
	out := map[string]any{}
	for _, pair := range strings.Split(q, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		k, v = unescapeQuery(k), unescapeQuery(v)
		switch prev := out[k].(type) {
		case nil:
			out[k] = v
		case string:
			out[k] = []any{prev, v}
		case []any:
			out[k] = append(prev, v)
		}
	}
	return out
}

func unescapeQuery(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if d, err := url.PathUnescape(s); err == nil {
		return js.DecodeUTF8([]byte(d))
	}
	return s
}
