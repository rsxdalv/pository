package server

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/rsxdalv/pository/go/internal/js"
)

// A port of the parts of @fastify/busboy (dicer) and @fastify/multipart that
// shape what the upload route sees, including how they treat truncated input.

const (
	maxParts      = 1000
	maxFieldSize  = 1 << 20
	maxHeaderSize = 80 * 1024
)

// The messages are what the TypeScript writes to its log for the same input.
var (
	errBoundary     = errors.New("Error: Multipart: Boundary not found")
	errLongBoundary = errors.New("Error: The needle cannot have a length bigger than 256.")
	errNotMultipart = errors.New("FastifyError [FST_INVALID_MULTIPART_CONTENT_TYPE]: the request is not multipart")
	errTerminated   = errors.New("Error: Part terminated early due to unexpected end of multipart data")
	errJSONField    = errors.New("FastifyError [FST_INVALID_JSON_FIELD_ERROR]: a request field is not a valid JSON as declared by its Content-Type")
	errPrototype    = errors.New("FastifyError [FST_PROTO_VIOLATION]: prototype property is not allowed as field name")
	errFileTooLarge = errors.New("FastifyError [FST_REQ_FILE_TOO_LARGE]: request file too large")
	errTooManyParts = errors.New("FastifyError [FST_PARTS_LIMIT]: reach parts limit")
	reBoundary      = regexp.MustCompile(`(?i)^boundary$`)
	reMultipart     = regexp.MustCompile(`(?i)^multipart/form-data`)
	reFormData      = regexp.MustCompile(`(?i)^form-data$`)
	reName          = regexp.MustCompile(`(?i)^name$`)
	reFilename      = regexp.MustCompile(`(?i)^filename$`)
	reCharset       = regexp.MustCompile(`(?i)^charset$`)
)

// objectProperties are names @fastify/multipart refuses.
var objectProperties = map[string]bool{
	"constructor": true, "__defineGetter__": true, "__defineSetter__": true, "hasOwnProperty": true,
	"__lookupGetter__": true, "__lookupSetter__": true, "isPrototypeOf": true, "propertyIsEnumerable": true,
	"toString": true, "valueOf": true, "__proto__": true, "toLocaleString": true,
}

type upload struct {
	file     []byte
	hasFile  bool
	filename string
	fields   []formField
}

type formField struct {
	name  string
	value any
}

// splitter yields the bytes between delimiters.
type splitter struct {
	src   io.Reader
	buf   []byte
	delim []byte
	eof   bool
	chunk []byte
}

func (s *splitter) fill() error {
	if s.eof {
		return io.EOF
	}
	n, err := s.src.Read(s.chunk)
	s.buf = append(s.buf, s.chunk[:n]...)
	if err != nil {
		s.eof = true
		if err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
	}
	return nil
}

// next streams data up to the next delimiter into sink. found is false when
// the input ends first (all of it has then been delivered).
func (s *splitter) next(sink func([]byte)) (found bool, err error) {
	for {
		if i := bytes.Index(s.buf, s.delim); i >= 0 {
			sink(s.buf[:i])
			s.buf = s.buf[i+len(s.delim):]
			return true, nil
		}
		// Keep what could be the start of a delimiter.
		keep := min(len(s.delim)-1, len(s.buf))
		for keep > 0 && !bytes.HasPrefix(s.delim, s.buf[len(s.buf)-keep:]) {
			keep--
		}
		if n := len(s.buf) - keep; n > 0 {
			sink(s.buf[:n])
			s.buf = append(s.buf[:0], s.buf[n:]...)
		}
		if s.eof {
			sink(s.buf)
			s.buf = nil
			return false, nil
		}
		if err := s.fill(); err != nil && err != io.EOF {
			return false, err
		}
	}
}

// atEnd reports whether the delimiter just found was the closing one.
func (s *splitter) atEnd() (closing, truncated bool, err error) {
	for len(s.buf) < 2 && !s.eof {
		if err := s.fill(); err != nil && err != io.EOF {
			return false, false, err
		}
	}
	switch {
	case len(s.buf) == 0:
		return false, true, nil
	case s.buf[0] != '-':
		return false, false, nil
	case len(s.buf) < 2:
		return false, true, nil
	}
	return s.buf[1] == '-', false, nil
}

type part struct {
	header   []byte
	inData   bool
	skip     bool
	isFile   bool
	name     string
	hasName  bool
	filename string
	contype  string
	charset  string
	data     chunks
	tooLarge bool
}

// chunks holds received data in blocks, so memory follows what has actually
// arrived and large files are copied only once.
type chunks struct {
	blocks [][]byte
	size   int
}

func (c *chunks) write(p []byte) {
	c.size += len(p)
	for len(p) > 0 {
		if n := len(c.blocks); n > 0 {
			last := c.blocks[n-1]
			if room := cap(last) - len(last); room > 0 {
				take := min(room, len(p))
				c.blocks[n-1] = append(last, p[:take]...)
				p = p[take:]
				continue
			}
		}
		want := max(len(p), 512)
		if n := len(c.blocks); n > 0 {
			want = max(want, 2*cap(c.blocks[n-1]))
		}
		c.blocks = append(c.blocks, make([]byte, 0, min(want, 1<<20)))
	}
}

// bytes joins the blocks and releases them.
func (c *chunks) bytes() []byte {
	if len(c.blocks) == 1 {
		return c.blocks[0]
	}
	out := make([]byte, 0, c.size)
	for i, b := range c.blocks {
		out = append(out, b...)
		c.blocks[i] = nil
	}
	c.blocks = [][]byte{out}
	return out
}

// parseMultipart reads a multipart/form-data body. An error means the upload
// route fails with a 500, as the TypeScript does.
func parseMultipart(body io.Reader, contentType string, maxFile float64) (*upload, error) {
	params := parseParams(contentType)
	if len(params) == 0 || !reMultipart.MatchString(params[0].key) {
		return nil, errBoundary
	}
	boundary, ok := "", false
	for _, p := range params {
		if p.pair && reBoundary.MatchString(p.key) {
			boundary, ok = p.val, p.set
			break
		}
	}
	if !ok {
		return nil, errBoundary
	}

	// streamsearch refuses longer delimiters.
	if len("\r\n--"+boundary) > 256 {
		return nil, errLongBoundary
	}

	s := &splitter{src: body, buf: []byte("\r\n"), delim: []byte("\r\n--" + boundary), chunk: make([]byte, 64<<10)}
	out := &upload{}
	var failed error // delivered once the whole body has been read

	found, err := s.next(func([]byte) {}) // preamble
	if err != nil {
		return nil, err
	}
	if !found {
		return out, nil
	}
	for count := 0; ; {
		closing, truncated, err := s.atEnd()
		if err != nil {
			return nil, err
		}
		if truncated {
			return out, nil
		}
		if closing {
			return out, failed
		}

		p := &part{}
		found, err := s.next(func(chunk []byte) {
			if !p.inData {
				from := max(0, len(p.header)-3)
				joined := append(p.header, chunk...)
				i := bytes.Index(joined[from:], []byte("\r\n\r\n"))
				if i < 0 {
					if len(joined) > maxHeaderSize+3 {
						// Keep the start, and the tail to find the terminator.
						joined = append(joined[:maxHeaderSize], joined[len(joined)-3:]...)
					}
					p.header = joined
					return
				}
				end := from + i
				chunk = joined[end+4:]
				count++
				if count > maxParts {
					p.skip = true
				} else {
					p.describe(joined[:min(end, maxHeaderSize)])
				}
				p.inData = true
				p.header = nil
			}
			p.write(chunk, maxFile)
		})
		if err != nil {
			return nil, err
		}
		if count > maxParts {
			return nil, errTooManyParts
		}
		if !found {
			// A file cut short fails the request; anything else is dropped.
			if p.inData && !p.skip && p.isFile && !(p.hasName && objectProperties[p.name]) {
				return nil, errTerminated
			}
			return out, nil
		}
		if !p.inData || p.skip {
			continue
		}
		if p.hasName && objectProperties[p.name] {
			failed = errPrototype
			continue
		}
		if p.isFile {
			if p.tooLarge {
				failed = errFileTooLarge
			}
			out.file, out.hasFile, out.filename = p.data.bytes(), true, p.filename
			continue
		}
		value, err := p.value()
		if err != nil {
			failed = err
			continue
		}
		out.fields = append(out.fields, formField{p.name, value})
	}
}

func (p *part) write(chunk []byte, maxFile float64) {
	if p.skip || len(chunk) == 0 {
		return
	}
	limit := float64(maxFieldSize)
	if p.isFile {
		limit = maxFile
	}
	if room := limit - float64(p.data.size); float64(len(chunk)) > room {
		p.tooLarge = true
		chunk = chunk[:int(max(room, 0))]
	}
	p.data.write(chunk)
}

var reHeader = regexp.MustCompile(`(?s)^([^:]+):[ \t]?(.*)$`)

func parseHeaderBlock(block []byte) map[string]string {
	first := map[string]*strings.Builder{}
	last := ""
	isFirst := false // whether folded lines belong to the value that is kept
	for _, line := range strings.Split(string(block), "\r\n") {
		if line == "" {
			continue
		}
		if (line[0] == '\t' || line[0] == ' ') && last != "" {
			if isFirst {
				first[last].WriteString(line)
			}
			continue
		}
		if i := strings.IndexByte(line, ':'); i <= 0 {
			break
		}
		m := reHeader.FindStringSubmatch(line)
		last = strings.ToLower(m[1])
		if _, seen := first[last]; seen {
			isFirst = false
		} else {
			b := &strings.Builder{}
			b.WriteString(m[2])
			first[last], isFirst = b, true
		}
	}
	out := map[string]string{}
	for k, b := range first {
		out[k] = b.String()
	}
	return out
}

// describe reads the part headers.
func (p *part) describe(block []byte) {
	header := parseHeaderBlock(block)
	contype, charset := "", ""
	if v, ok := header["content-type"]; ok {
		parsed := parseParams(v)
		if len(parsed) > 0 {
			contype = strings.ToLower(parsed[0].key)
			for _, x := range parsed {
				if x.pair && reCharset.MatchString(x.key) {
					charset = strings.ToLower(x.val)
					break
				}
			}
		}
	}
	if contype == "" {
		contype = "text/plain"
	}
	disposition, ok := header["content-disposition"]
	if !ok {
		p.skip = true
		return
	}
	parsed := parseParams(disposition)
	if len(parsed) == 0 || !reFormData.MatchString(parsed[0].key) {
		p.skip = true
		return
	}
	hasFilename := false
	for _, x := range parsed {
		if !x.pair {
			continue
		}
		if reName.MatchString(x.key) {
			p.name, p.hasName = x.val, x.set
		} else if reFilename.MatchString(x.key) {
			p.filename, hasFilename = basename(x.val), x.set
		}
	}
	p.contype, p.charset = contype, charset
	p.isFile = contype == "application/octet-stream" || hasFilename
}

func basename(s string) string {
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	if s == ".." || s == "." {
		return ""
	}
	return s
}

// value decodes a text field, parsing it when declared as JSON.
func (p *part) value() (any, error) {
	text := decodeCharset(p.data.bytes(), p.charset)
	if !strings.HasPrefix(p.contype, "application/json") {
		return text, nil
	}
	if p.tooLarge {
		return nil, errJSONField
	}
	v, err := secureJSON(text)
	if err != nil {
		return nil, errJSONField
	}
	return v, nil
}

func decodeCharset(b []byte, charset string) string {
	if len(b) == 0 {
		return ""
	}
	switch charset {
	case "latin1", "ascii", "us-ascii", "iso-8859-1", "iso8859-1", "iso88591", "iso_8859-1",
		"windows-1252", "iso_8859-1:1987", "cp1252", "x-cp1252":
		return js.DecodeLatin1(string(b))
	case "utf16le", "utf-16le", "ucs2", "ucs-2":
		u := make([]uint16, len(b)/2)
		for i := range u {
			u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
		}
		return string(utf16.Decode(u))
	case "base64":
		return base64.StdEncoding.EncodeToString(b)
	}
	return js.DecodeUTF8(b)
}

// param is one entry of busboy's parseParams result: a bare token in key, or a
// key/value pair.
type param struct {
	key, val string
	pair     bool
	set      bool // the value was assigned
}

var reEncoded = regexp.MustCompile(`%[a-fA-F0-9][a-fA-F0-9]`)

func percentBytes(s string) string {
	return reEncoded.ReplaceAllStringFunc(s, func(m string) string {
		b, _ := hex.DecodeString(m[1:])
		return string(b)
	})
}

// parseParams works on the raw header bytes.
func parseParams(str string) []param {
	const (
		stateKey = iota
		stateValue
		stateCharset
		stateLang
	)
	var res []param
	state, p := stateKey, 0
	charset := ""
	inquote, escaping := false, false
	var tmp []byte

	decode := func() string {
		t := string(tmp)
		if charset != "" {
			if t != "" {
				t = decodeCharset([]byte(percentBytes(t)), charset)
			}
		} else if t != "" {
			t = js.DecodeUTF8([]byte(t))
		}
		return t
	}
	store := func(v string) {
		for len(res) <= p {
			res = append(res, param{})
		}
		if res[p].pair {
			res[p].val, res[p].set = v, true
		} else {
			res[p] = param{key: v}
		}
	}

	for i := 0; i < len(str); i++ {
		ch := str[i]
		if ch == '\\' && inquote {
			if escaping {
				escaping = false
			} else {
				escaping = true
				continue
			}
		} else if ch == '"' {
			if !escaping {
				if inquote {
					inquote = false
					state = stateKey
					for i+1 < len(str) && str[i+1] != ';' {
						i++
					}
				} else {
					inquote = true
				}
				continue
			}
			escaping = false
		} else {
			if escaping && inquote {
				tmp = append(tmp, '\\')
			}
			escaping = false
			if (state == stateCharset || state == stateLang) && ch == '\'' {
				if state == stateCharset {
					state = stateLang
					charset = ""
					if len(tmp) > 0 {
						charset = string(tmp[1:])
					}
				} else {
					state = stateValue
				}
				tmp = tmp[:0]
				continue
			} else if state == stateKey && (ch == '*' || ch == '=') && len(res) > 0 {
				if ch == '*' {
					state = stateCharset
				} else {
					state = stateValue
				}
				for len(res) <= p {
					res = append(res, param{})
				}
				res[p] = param{key: string(tmp), pair: true}
				tmp = tmp[:0]
				continue
			} else if !inquote && ch == ';' {
				state = stateKey
				v := decode()
				charset = ""
				store(v)
				tmp = tmp[:0]
				p++
				continue
			} else if !inquote && (ch == ' ' || ch == '\t') {
				continue
			}
		}
		tmp = append(tmp, ch)
	}
	v := decode()
	if p < len(res) || v != "" {
		store(v)
	}
	return res
}
