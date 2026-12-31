package debian

import (
	"context"
	"math"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/rsxdalv/pository/go/internal/js"
)

// controlKeys maps control fields to metadata keys, in the order storage.ts
// assigns them.
var controlKeys = []struct{ field, key string }{
	{"Description", "description"},
	{"Multi-Arch", "multiArch"},
	{"Maintainer", "maintainer"},
	{"Depends", "depends"},
	{"Pre-Depends", "preDepends"},
	{"Suggests", "suggests"},
	{"Conflicts", "conflicts"},
	{"Breaks", "breaks"},
	{"Replaces", "replaces"},
	{"Provides", "provides"},
	{"Homepage", "homepage"},
	{"Section", "section"},
	{"Priority", "priority"},
}

// ExtractControl reads control metadata with `dpkg-deb --field`. It returns nil
// if the file is missing or dpkg-deb fails.
func ExtractControl(debPath string) *js.Object {
	if _, err := os.Stat(debPath); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "dpkg-deb", "--field", debPath)
	cmd.Stderr = os.Stderr
	raw, err := cmd.Output()
	if err != nil || len(raw) > 1<<20 {
		return nil
	}

	parsed := newFields()
	for _, line := range strings.Split(js.DecodeUTF8(raw), "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			parsed.continueWith(line)
		} else if i := strings.Index(line, ": "); i > 0 {
			parsed.set(line[:i], line[i+2:])
		}
	}

	out := js.New()
	for _, k := range controlKeys {
		if v := parsed.get(k.field); v != "" {
			if k.key == "description" {
				v = js.TrimEnd(v)
			}
			out.Set(k.key, v)
		}
	}
	if v := parsed.get("Installed-Size"); v != "" {
		if n := js.ParseInt(v, 10); !math.IsNaN(n) {
			out.Set("installedSize", n)
		}
	}
	return out
}
