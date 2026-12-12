package webui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"index.html":    "<html>app</html>",
		"favicon.svg":   "<svg/>",
		"assets/app.js": "console.log(1)",
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func do(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestHandlerServesFilesAndFallsBackToIndex(t *testing.T) {
	h, err := Handler(newDir(t))
	if err != nil {
		t.Fatal(err)
	}
	const index, forever = "<html>app</html>", "public, max-age=31536000, immutable"
	cases := []struct {
		name, target string
		status       int
		body, cache  string
	}{
		{"root serves index", "/", 200, index, "no-cache"},
		{"client route serves index", "/review/some-page", 200, index, "no-cache"},
		{"directory serves index", "/assets", 200, index, "no-cache"},
		{"static file", "/favicon.svg", 200, "<svg/>", "no-cache"},
		{"fingerprinted asset is cached", "/assets/app.js", 200, "console.log(1)", forever},
		{"missing asset is 404", "/assets/gone.js", 404, "", ""},
		{"traversal stays inside the directory", "/../../etc/passwd", 200, index, "no-cache"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, tc.target)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if tc.status != 200 {
				return
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tc.body {
				t.Errorf("body = %q, want %q", got, tc.body)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.cache {
				t.Errorf("Cache-Control = %q, want %q", got, tc.cache)
			}
		})
	}
}

func TestHandlerRejectsWrites(t *testing.T) {
	h, err := Handler(newDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(t, h, http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHandlerRequiresIndex(t *testing.T) {
	if _, err := Handler(t.TempDir()); err == nil {
		t.Fatal("expected an error for a directory without index.html")
	}
}
