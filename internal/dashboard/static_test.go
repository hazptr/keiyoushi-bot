package dashboard_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hazptr/kei-kun/internal/core"
)

func TestStatic(t *testing.T) {
	t.Parallel()
	dir := fixture(t)
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	d, _ := newDashboard(t, options{webDir: dir})
	const (
		immutable = "public, max-age=31536000, immutable"
		noCache   = "no-cache"
	)
	tests := []struct {
		name, method, path string
		status             int
		body               string // "" skips the check; "INDEX" is index.html
		cache              string
		contentType        string // prefix
	}{
		{"root", "GET", "/", 200, "INDEX", noCache, "text/html"},
		{"SPA path", "GET", "/m/settings", 200, "INDEX", noCache, "text/html"},
		{"SPA path with query", "GET", "/m/settings?group=antispam", 200, "INDEX", noCache, "text/html"},
		{"index by name", "GET", "/index.html", 200, "INDEX", noCache, "text/html"},
		{"hashed asset", "GET", "/assets/app-3f9a1c.js", 200, "console.log(1)\n", immutable, "text/javascript"},
		{"hashed style", "GET", "/assets/app-3f9a1c.css", 200, "body{}\n", immutable, "text/css"},
		{"favicon", "GET", "/favicon.ico", 200, "ico", noCache, ""},
		{"file in a directory", "GET", "/docs/page.txt", 200, "page", noCache, "text/plain"},
		{"directory is an SPA path", "GET", "/docs", 200, "INDEX", noCache, "text/html"},
		{"missing asset", "GET", "/assets/app-old.js", 404, "Not found.\n", "", "text/plain"},
		{"assets directory", "GET", "/assets", 404, "Not found.\n", "", "text/plain"},
		{"head", "HEAD", "/", 200, "", noCache, "text/html"},
		{"post", "POST", "/", 405, "Method not allowed.\n", "", "text/plain"},
		{"dotfile", "GET", "/.env", 404, "Not found.\n", "", "text/plain"},
		{"under a dot directory", "GET", "/.well-known/x", 404, "Not found.\n", "", "text/plain"},
		{"auth root", "GET", "/auth", 404, "Not found.\n", "no-store", "text/plain"},
		{"under auth", "GET", "/auth/other", 404, "Not found.\n", "no-store", "text/plain"},
		{"api without slash", "GET", "/api", 404, `{"error":{"code":"not_found","message":"Not found.","fields":[]}}`, "no-store", "application/json"},
		{"under api", "GET", "/api/nothing", 404, `{"error":{"code":"not_found","message":"Not found.","fields":[]}}`, "no-store", "application/json"},
		{"dot-dot", "GET", "/m/../.env", 307, "", "", ""}, // the mux redirects to the clean path
		{"encoded dot before api", "GET", "/%2e/api/me", 404, "Not found.\n", "no-store", "text/plain"},
		{"encoded slash before auth", "GET", "/%2Fauth/login", 404, "Not found.\n", "no-store", "text/plain"},
		{"encoded dot before a missing asset", "GET", "/%2e/assets/app-old.js", 404, "Not found.\n", "no-store", "text/plain"},
		{"encoded dot before an asset", "GET", "/%2e/assets/app-3f9a1c.js", 200, "console.log(1)\n", immutable, "text/javascript"},
		{"trailing slash", "GET", "/m/settings/", 200, "INDEX", noCache, "text/html"},
		{"missing asset is not cached", "GET", "/assets/gone.js", 404, "Not found.\n", "no-store", "text/plain"},
		{"post is not cached", "POST", "/m", 405, "Method not allowed.\n", "no-store", "text/plain"},
		{"encoded dot-dot", "GET", "/%2e%2e/etc/passwd", 400, "Invalid path.\n", "", "text/plain"},
		{"encoded dot-dot inside", "GET", "/assets/%2e%2e/%2e%2e/etc/passwd", 400, "Invalid path.\n", "", "text/plain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := do(t, d, tt.method, tt.path, nil)
			if rec.Code != tt.status {
				t.Errorf("status %d, want %d (%s)", rec.Code, tt.status, rec.Body)
			}
			want := tt.body
			if want == "INDEX" {
				want = string(index) // byte-identical: never rewritten
			}
			if want != "" && rec.Body.String() != want {
				t.Errorf("body %q, want %q", rec.Body, want)
			}
			if tt.method == "HEAD" && rec.Body.Len() != 0 {
				t.Errorf("HEAD body %q", rec.Body)
			}
			if tt.cache != "" && rec.Header().Get("Cache-Control") != tt.cache {
				t.Errorf("Cache-Control %q, want %q", rec.Header().Get("Cache-Control"), tt.cache)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tt.contentType) {
				t.Errorf("Content-Type %q, want %q", ct, tt.contentType)
			}
			if tt.status == 405 && rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("Allow %q", rec.Header().Get("Allow"))
			}
			if strings.Contains(rec.Body.String(), "SECRET") {
				t.Error("served the dotfile")
			}
		})
	}
}

// TestStaticSymlinkOut: a symlink leading out of the web directory, to a file or a directory,
// is refused at the OS level, never served.
func TestStaticSymlinkOut(t *testing.T) {
	t.Parallel()
	dir := fixture(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "assets", "leak.js")); err != nil {
		t.Fatal(err)
	}
	d, _ := newDashboard(t, options{webDir: dir})
	for _, p := range []string{"/link.txt", "/out/secret.txt", "/assets/leak.js"} {
		rec := do(t, d, "GET", p, nil)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "SECRET") {
			t.Errorf("%s: %d %q, want 404", p, rec.Code, rec.Body)
		}
	}
}

// TestStaticNotBuilt: a missing directory, or one without index.html, answers 503 on every SPA
// path and makes the health row Degraded with the same text; the API still runs. A build that
// appears later is served without a restart.
func TestStaticNotBuilt(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		setup func(dir string) error
	}{
		{"no directory", func(string) error { return nil }},
		{"no index", func(dir string) error { return os.MkdirAll(filepath.Join(dir, "assets"), 0o750) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "web")
			if err := tt.setup(dir); err != nil {
				t.Fatal(err)
			}
			d, _ := newDashboard(t, options{webDir: dir})
			for _, p := range []string{"/", "/m/settings", "/assets/app.js"} {
				rec := do(t, d, "GET", p, nil)
				// The page doesn't name the directory; the health row does.
				if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "Dashboard not built.\n" ||
					rec.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("%s: %d %q %v", p, rec.Code, rec.Body, rec.Header())
				}
			}
			if rec := do(t, d, "GET", "/api/x", nil); rec.Code != http.StatusNotFound {
				t.Errorf("api: %d", rec.Code)
			}
			h := d.Health(t.Context())
			if h.State != core.StateDegraded || !strings.Contains(h.Detail, "not built: "+dir+" has no index.html") {
				t.Errorf("health %+v", h)
			}

			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("built"), 0o600); err != nil {
				t.Fatal(err)
			}
			if rec := do(t, d, "GET", "/m/settings", nil); rec.Code != http.StatusOK || rec.Body.String() != "built" {
				t.Errorf("after build: %d %q", rec.Code, rec.Body)
			}
			if h := d.Health(t.Context()); strings.Contains(h.Detail, "not built") {
				t.Errorf("health after build %+v", h)
			}
		})
	}
}
