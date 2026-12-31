package server

import (
	"errors"
	"io"
	"math"
	"strings"

	"github.com/rsxdalv/pository/go/internal/js"
)

var parsers = []string{"multipart/form-data", "application/json", "text/plain"}

func parserFor(contentType string) string {
	for _, p := range parsers {
		if contentType == p {
			return p
		}
	}
	lower := strings.ToLower(contentType)
	for _, p := range parsers {
		if strings.HasPrefix(lower, p) && (len(lower) == len(p) || strings.IndexByte("; \t", lower[len(p)]) >= 0) {
			return p
		}
	}
	return ""
}

// parseBody is Fastify's content-type parsing. It returns false after replying
// with an error.
func (s *Server) parseBody(c *request) bool {
	contentType, ok := c.header("Content-Type")
	if !ok && len(c.r.TransferEncoding) == 0 && c.r.ContentLength <= 0 {
		return true
	}
	kind := parserFor(contentType)
	switch kind {
	case "":
		if c.is404 {
			return true
		}
		name := contentType
		if name == "" {
			name = "undefined"
		}
		c.fail(415, "FST_ERR_CTP_INVALID_MEDIA_TYPE", "Unsupported Media Type: "+name)
		return false
	case "multipart/form-data":
		c.multipart = true
		return true
	}

	limit := s.cfg.MaxUploadSize()
	if !(limit > 0) {
		limit = 1 << 20
	}
	limit = math.Min(limit, 1<<40)
	length := c.r.ContentLength // -1 when chunked
	reject := func(status int, code, message string) bool {
		c.w.Header().Set("Connection", "close")
		c.fail(status, code, message)
		return false
	}
	tooLarge := func() bool { return reject(413, "FST_ERR_CTP_BODY_TOO_LARGE", "Request body is too large") }
	if float64(length) > limit {
		return tooLarge()
	}
	data, err := io.ReadAll(io.LimitReader(c.r.Body, int64(limit)+1))
	if err != nil {
		return reject(400, "", err.Error())
	}
	if float64(len(data)) > limit {
		return tooLarge()
	}
	text := js.DecodeUTF8(data)
	if length >= 0 && int64(len(text)) != length {
		return reject(400, "FST_ERR_CTP_INVALID_CONTENT_LENGTH", "Request body size did not match Content-Length")
	}
	if kind == "text/plain" {
		c.body, c.hasBody = text, true
		return true
	}
	if text == "" {
		return reject(400, "FST_ERR_CTP_EMPTY_JSON_BODY", "Body cannot be empty when content-type is set to 'application/json'")
	}
	v, err := secureJSON(text)
	if err != nil {
		return reject(400, "FST_ERR_CTP_INVALID_JSON_BODY", "Body is not valid JSON but content-type is set to 'application/json'")
	}
	c.body, c.hasBody = v, true
	return true
}

var errForbiddenKey = errors.New("object contains forbidden prototype property")

// secureJSON is secure-json-parse with both actions set to "error".
func secureJSON(text string) (any, error) {
	v, err := js.Parse([]byte(strings.TrimPrefix(text, "\uFEFF")))
	if err != nil {
		return nil, err
	}
	var walk func(any) error
	walk = func(v any) error {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				if err := walk(e); err != nil {
					return err
				}
			}
		case *js.Object:
			if _, bad := x.Get("__proto__"); bad {
				return errForbiddenKey
			}
			if ctor, ok := x.Val("constructor").(*js.Object); ok {
				if _, bad := ctor.Get("prototype"); bad {
					return errForbiddenKey
				}
			}
			for _, k := range x.Keys() {
				if err := walk(x.Val(k)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return v, walk(v)
}

// field reads body[name] for an object body.
func (c *request) field(name string) (any, bool) {
	o, _ := c.body.(*js.Object)
	return o.Get(name)
}
