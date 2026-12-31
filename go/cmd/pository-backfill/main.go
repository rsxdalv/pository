// Command pository-backfill is scripts/backfill-metadata.mjs: it re-reads every
// stored package.deb, writes its control fields into metadata.json and rebuilds
// index.json. Usage: pository-backfill [dataRoot]
//
// Unlike the script it runs dpkg directly instead of through a shell.
package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/store"
)

func dpkg(name string, args ...string) (string, bool) {
	cmd := exec.Command(name, args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil || len(out) > 1<<20 {
		return "", false
	}
	return js.DecodeUTF8(out), true
}

func dpkgField(deb, field string) string {
	out, _ := dpkg("dpkg", "-f", deb, field)
	return js.Trim(out)
}

const line = `[^\n\r\x{2028}\x{2029}]+`

var (
	reDescription = regexp.MustCompile(`Description: (` + line + `(?:\n ` + line + `)*)`)
	reMultiArch   = regexp.MustCompile(`(?im)^\s+Multi-Arch:`)
)

func description(deb string) string {
	out, ok := dpkg("dpkg", "-I", deb)
	if !ok {
		return ""
	}
	if m := reDescription.FindStringSubmatch(out); m != nil {
		return js.TrimEnd(m[1])
	}
	return ""
}

// walk lists dir breadth-first, like readdirSync(dir, {recursive: true}).
func walk(root string) ([]string, error) {
	var out []string
	queue := []string{""}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		entries, err := os.ReadDir(filepath.Join(root, rel))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			child := filepath.Join(rel, e.Name())
			out = append(out, child)
			isDir := e.IsDir()
			if e.Type()&os.ModeSymlink != 0 { // followed, as readdirSync does
				st, err := os.Stat(filepath.Join(root, child))
				isDir = err == nil && st.IsDir()
			}
			if isDir {
				queue = append(queue, child)
			}
		}
	}
	return out, nil
}

func readObject(path string) (*js.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := js.Parse([]byte(js.DecodeUTF8(data)))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	o, ok := v.(*js.Object)
	if !ok {
		return nil, fmt.Errorf("%s: not a JSON object", path)
	}
	return o, nil
}

func write(path string, v any) error { return os.WriteFile(path, js.Indented(v), 0o666) }

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func run(root string) error {
	files, err := walk(root)
	if err != nil {
		return err
	}
	total, updated, skipped := 0, 0, 0
	for _, rel := range files {
		if !strings.HasSuffix(rel, "package.deb") {
			continue
		}
		deb := filepath.Join(root, rel)
		metaPath := strings.Replace(deb, "package.deb", "metadata.json", 1)
		if !exists(metaPath) {
			skipped++
			continue
		}
		meta, err := readObject(metaPath)
		if err != nil {
			return err
		}
		total++

		desc := description(deb)
		multiArch := dpkgField(deb, "Multi-Arch")
		info, ok := dpkg("dpkg-deb", "--info", deb)
		explicit := ok && reMultiArch.MatchString(info)
		set := func(key, value string) {
			if value != "" {
				meta.Set(key, value)
			}
		}
		maintainer, depends := dpkgField(deb, "Maintainer"), dpkgField(deb, "Depends")
		homepage, section := dpkgField(deb, "Homepage"), dpkgField(deb, "Section")
		priority, size := dpkgField(deb, "Priority"), dpkgField(deb, "Installed-Size")

		set("description", desc)
		if explicit && multiArch != "" {
			meta.Set("multiArch", multiArch)
		} else {
			meta.Delete("multiArch")
		}
		set("maintainer", maintainer)
		set("depends", depends)
		set("homepage", homepage)
		set("section", section)
		set("priority", priority)
		if size != "" {
			if n := js.ParseInt(size, 10); !math.IsNaN(n) {
				meta.Set("installedSize", n)
			}
		} else {
			meta.Delete("installedSize")
		}

		if err := write(metaPath, meta); err != nil {
			return err
		}
		updated++
		first, _, _ := strings.Cut(desc, "\n")
		fmt.Printf("Updated %s %s: \"%s\"\n", meta.Field("name"), meta.Field("version"), first)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		st, err := os.Stat(filepath.Join(root, e.Name()))
		if err != nil {
			return err
		}
		indexPath := filepath.Join(root, e.Name(), "index.json")
		if !st.IsDir() || !exists(indexPath) {
			continue
		}
		index, err := readObject(indexPath)
		if err != nil {
			return err
		}
		packages, ok := index.Val("packages").([]any)
		if !ok {
			return fmt.Errorf("%s: no packages array", indexPath)
		}
		changed := false
		for i, entry := range packages {
			p, ok := entry.(*js.Object)
			if !ok {
				return fmt.Errorf("%s: entry %d is not an object", indexPath, i)
			}
			l, err := store.LocationOf(p)
			if err != nil {
				return fmt.Errorf("%s: entry %d: %w", indexPath, i, err)
			}
			metaPath := filepath.Join(root, l.Repo, l.Distribution, l.Component, l.Architecture, l.Name, l.Version, "metadata.json")
			if !exists(metaPath) {
				continue
			}
			fresh, err := readObject(metaPath)
			if err != nil {
				return err
			}
			if !bytes.Equal(js.Stringify(fresh), js.Stringify(p)) {
				packages[i] = fresh
				changed = true
			}
		}
		if changed {
			if err := write(indexPath, index); err != nil {
				return err
			}
			fmt.Printf("Rebuilt index for repo: %s\n", e.Name())
		}
	}
	fmt.Printf("\nDone. Processed %d, updated %d, skipped %d.\n", total, updated, skipped)
	return nil
}

func main() {
	root := "/var/lib/pository"
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	if err := run(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
