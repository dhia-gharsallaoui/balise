// Package webui serves the built web UI (web/dist) as a single-page application.
package webui

import (
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const indexFile = "index.html"

// Handler serves the files under dir and falls back to index.html for client-side routes.
func Handler(dir string) (http.Handler, error) {
	info, err := os.Stat(filepath.Join(dir, indexFile))
	if err != nil {
		return nil, fmt.Errorf("web UI directory %q: %w", dir, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("web UI directory %q: %s is a directory", dir, indexFile)
	}
	root := http.Dir(dir)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := path.Clean("/" + r.URL.Path)
		if serveFile(w, r, root, name) {
			return
		}
		// A missing file with an extension is a broken asset link, not a client-side route.
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		if !serveFile(w, r, root, "/"+indexFile) {
			http.NotFound(w, r)
		}
	}), nil
}

func serveFile(w http.ResponseWriter, r *http.Request, root http.FileSystem, name string) bool {
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return false
	}
	// Vite fingerprints everything under assets/, so only those are safe to cache forever.
	if strings.HasPrefix(name, "/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	return true
}
