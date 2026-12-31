// Package logx writes the same JSON log lines as src/utils/logger.ts.
package logx

import (
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rsxdalv/pository/go/internal/js"
)

// Logger appends to <logPath>/pository.log and mirrors to stdout/stderr.
type Logger struct {
	mu   sync.Mutex
	file *os.File
}

// ISOTime is Date.prototype.toISOString().
func ISOTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// New opens the log file (mode 0640).
func New(logPath string) (*Logger, error) {
	if err := os.MkdirAll(logPath, 0o777); err != nil {
		return nil, err
	}
	name := filepath.Join(logPath, "pository.log")
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return nil, err
	}
	// Not fatal: e.g. the file is owned by another user.
	_ = os.Chmod(name, 0o640)
	return &Logger{file: f}, nil
}

type undefined struct{}

// Undefined marks a field that JSON.stringify would leave out.
var Undefined any = undefined{}

func (l *Logger) log(level, message string, kv []any) {
	entry := js.New("timestamp", ISOTime(time.Now()), "level", level, "message", message)
	for i := 0; i+1 < len(kv); i += 2 {
		if _, skip := kv[i+1].(undefined); !skip {
			entry.Set(kv[i].(string), kv[i+1])
		}
	}
	line := append(js.Stringify(entry), '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_, _ = l.file.Write(line)
	}
	if level == "error" {
		_, _ = os.Stderr.Write(line)
	} else {
		_, _ = os.Stdout.Write(line)
	}
}

// Info, Warn and Error take alternating key/value pairs.
func (l *Logger) Info(msg string, kv ...any)  { l.log("info", msg, kv) }
func (l *Logger) Warn(msg string, kv ...any)  { l.log("warn", msg, kv) }
func (l *Logger) Error(msg string, kv ...any) { l.log("error", msg, kv) }

// Access records an audit entry.
func (l *Logger) Access(kv ...any) { l.log("info", "access", kv) }

// Close flushes and closes the file.
func (l *Logger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}
