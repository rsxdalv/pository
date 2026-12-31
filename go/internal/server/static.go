package server

import (
	"io/fs"
	"net/url"
	"os"
	"path"
	"strings"
)

var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".js":   "application/javascript; charset=utf-8",
	".mjs":  "application/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".json": "application/json; charset=utf-8",
	".map":  "application/json; charset=utf-8",
	".txt":  "text/plain; charset=utf-8",
	".svg":  "image/svg+xml",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".ico":  "image/x-icon",
	".woff": "font/woff",
	// next/font emits woff2
	".woff2": "font/woff2",
	".webp":  "image/webp",
}

// serveStatic serves a static export of the dashboard when frontendDir is set.
// Only requests that match no route get here, so API behaviour is unchanged.
func (s *Server) serveStatic(c *request) bool {
	dir := s.cfg.FrontendDir()
	if dir == "" || (c.method != "GET" && c.method != "HEAD") {
		return false
	}
	p, err := url.PathUnescape(pathOnly(c.r.RequestURI))
	if err != nil || !strings.HasPrefix(p, "/") {
		return false
	}
	name := strings.TrimPrefix(path.Clean(p), "/")
	if name == "" {
		name = "index.html"
	}
	root := os.DirFS(dir)
	for _, candidate := range []string{name, name + "/index.html", name + ".html"} {
		if !fs.ValidPath(candidate) {
			return false
		}
		st, err := fs.Stat(root, candidate)
		if err != nil || st.IsDir() {
			continue
		}
		data, err := fs.ReadFile(root, candidate)
		if err != nil {
			return false
		}
		contentType := contentTypes[path.Ext(candidate)]
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		if strings.HasPrefix(candidate, "_next/static/") {
			c.w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		c.write(200, contentType, data)
		return true
	}
	return false
}
