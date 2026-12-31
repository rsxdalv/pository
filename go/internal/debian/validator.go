// Package debian mirrors src/services/debian-validator.ts, debian-version.ts
// and the dpkg-deb control extraction in storage.ts.
package debian

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"io"
	"math"
	"regexp"
	"strings"

	"github.com/rsxdalv/pository/go/internal/js"
)

// Result of validating an upload. Control is nil when it could not be parsed.
type Result struct {
	Valid   bool
	Control *js.Object
	Error   string
}

type arEntry struct {
	name string
	data []byte
}

func bad(msg string) Result { return Result{Error: msg} }

// Validate checks that buf is a Debian package and reads its control file.
func Validate(buf []byte) Result {
	if len(buf) < 8 || string(buf[:8]) != "!<arch>\n" {
		return bad("Invalid ar archive: missing magic header")
	}
	var entries []arEntry
	offset := 8
	for offset < len(buf) {
		if offset+60 > len(buf) {
			break
		}
		header := buf[offset : offset+60]
		name := js.Trim(js.DecodeUTF8(header[0:16]))
		size := js.ParseInt(js.Trim(js.DecodeUTF8(header[48:58])), 10)
		// A negative size would never advance.
		if math.IsNaN(size) || size < 0 {
			break
		}
		offset += 60
		if float64(offset)+size > float64(len(buf)) {
			break
		}
		n := int(size)
		entries = append(entries, arEntry{name, buf[offset : offset+n]})
		offset += n
		if offset%2 != 0 {
			offset++
		}
		// A member list this long is not a package; bound the memory it takes.
		if len(entries) > 10000 {
			break
		}
	}

	find := func(prefix string) *arEntry {
		for i := range entries {
			if strings.HasPrefix(entries[i].name, prefix) {
				return &entries[i]
			}
		}
		return nil
	}
	binary := find("debian-binary")
	if binary == nil {
		return bad("Not a Debian package: missing debian-binary")
	}
	version := js.Trim(js.DecodeUTF8(binary.data))
	if !strings.HasPrefix(version, "2.") {
		return bad("Unsupported Debian package format: " + version)
	}
	control := find("control.tar")
	if control == nil {
		return bad("Not a Debian package: missing control.tar")
	}
	if find("data.tar") == nil {
		return bad("Not a Debian package: missing data.tar")
	}
	return Result{Valid: true, Control: extractControl(control.data, control.name)}
}

// maxControlTar bounds gzip expansion of control.tar.
const maxControlTar = 128 << 20

// gunzip behaves like zlib.gunzipSync: further gzip members are appended and
// other trailing bytes are ignored.
func gunzip(data []byte) ([]byte, bool) {
	br := bufio.NewReader(bytes.NewReader(data))
	zr, err := gzip.NewReader(br)
	if err != nil {
		return nil, false
	}
	var out bytes.Buffer
	for {
		zr.Multistream(false)
		if _, err := io.Copy(&out, io.LimitReader(zr, maxControlTar+1-int64(out.Len()))); err != nil {
			return nil, false
		}
		if out.Len() > maxControlTar {
			return nil, false
		}
		next, _ := br.Peek(2)
		if len(next) < 2 || next[0] != 0x1f || next[1] != 0x8b {
			return out.Bytes(), true
		}
		if err := zr.Reset(br); err != nil {
			return nil, false
		}
	}
}

func extractControl(data []byte, name string) *js.Object {
	var tar []byte
	switch {
	case strings.HasSuffix(name, ".gz"):
		var ok bool
		if tar, ok = gunzip(data); !ok {
			return nil
		}
	case strings.HasSuffix(name, ".xz"), strings.HasSuffix(name, ".zst"):
		return nil // name/version come from the filename, fields from dpkg-deb
	default:
		tar = data
	}
	file, ok := fileFromTar(tar, "control")
	if !ok || file == nil {
		return nil
	}
	return ParseControlFile(js.DecodeUTF8(file))
}

func tarField(b []byte) string {
	return js.Trim(strings.ReplaceAll(js.DecodeUTF8(b), "\x00", ""))
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func fileFromTar(tar []byte, filename string) ([]byte, bool) {
	offset := 0
	for offset < len(tar) {
		if offset+512 > len(tar) {
			break
		}
		header := tar[offset : offset+512]
		if allZero(header) {
			break
		}
		name := tarField(header[0:100])
		size := js.ParseInt(tarField(header[124:136]), 8)
		if math.IsNaN(size) {
			size = 0
		}
		offset += 512
		if size < 0 {
			break
		}
		if name == filename || name == "./"+filename {
			end := len(tar)
			if float64(offset)+size < float64(end) {
				end = offset + int(size)
			}
			return tar[offset:end], true
		}
		next := float64(offset) + math.Ceil(size/512)*512
		if next > float64(len(tar)) {
			break
		}
		offset = int(next)
	}
	return nil, false
}

// ParseControlFile is the upload-time control parser.
func ParseControlFile(content string) *js.Object {
	fields := newFields()
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			fields.continueWith(line)
		} else if i := strings.Index(line, ":"); i > 0 {
			fields.set(line[:i], js.Trim(line[i+1:]))
		}
	}
	return fields.object()
}

// fields collects "key: value" lines with continuations in linear time.
type fields struct {
	keys    []string
	values  map[string]*strings.Builder
	current string
}

func newFields() *fields { return &fields{values: map[string]*strings.Builder{}} }

func (f *fields) set(key, value string) {
	if _, ok := f.values[key]; !ok {
		f.keys = append(f.keys, key)
	}
	b := &strings.Builder{}
	b.WriteString(value)
	f.values[key], f.current = b, key
}

func (f *fields) continueWith(line string) {
	if f.current != "" {
		f.values[f.current].WriteByte('\n')
		f.values[f.current].WriteString(line)
	}
}

func (f *fields) get(key string) string {
	if b := f.values[key]; b != nil {
		return b.String()
	}
	return ""
}

func (f *fields) object() *js.Object {
	o := js.New()
	for _, k := range f.keys {
		o.Set(k, f.values[k].String())
	}
	return o
}

var (
	reSeparators  = regexp.MustCompile(`[/\\]`)
	reLeadingDots = regexp.MustCompile(`^\.+`)
	reName        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9+.-]*$`)
	reVersion     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+~:-]*$`)
	reArch        = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// SanitizePath removes separators, "..", and leading dots.
func SanitizePath(s string) string {
	s = reSeparators.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "..", "")
	return reLeadingDots.ReplaceAllString(s, "")
}

// IsValidPackageName reports whether name is acceptable.
func IsValidPackageName(name string) bool { return reName.MatchString(name) }

// IsValidVersion reports whether version is acceptable.
func IsValidVersion(version string) bool { return reVersion.MatchString(version) }

// IsValidArchitecture reports whether arch is acceptable.
func IsValidArchitecture(arch string) bool {
	switch strings.ToLower(arch) {
	case "all", "any", "amd64", "i386", "arm64", "armhf", "armel", "mips64el", "mipsel", "ppc64el", "riscv64", "s390x":
		// Only ASCII spellings: ToLower also folds e.g. U+212A into "k".
		if isASCII(arch) {
			return true
		}
	}
	return reArch.MatchString(arch)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
