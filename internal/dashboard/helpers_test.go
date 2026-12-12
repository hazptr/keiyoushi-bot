package dashboard_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hazptr/kei-kun/internal/dashboard"
	"github.com/hazptr/kei-kun/internal/webapi"
)

const testHost = "localhost:8080"

// logs captures every record of a logger and its derived loggers.
type logs struct {
	mu  sync.Mutex
	all []record
}

type record struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

func (l *logs) find(msg string) []record {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []record
	for _, r := range l.all {
		if r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

type logHandler struct {
	l     *logs
	attrs []slog.Attr
}

func (h logHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h logHandler) Handle(_ context.Context, r slog.Record) error {
	rec := record{level: r.Level, msg: r.Message, attrs: map[string]string{}}
	for _, a := range h.attrs {
		rec.attrs[a.Key] = a.Value.String()
	}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.String()
		return true
	})
	h.l.mu.Lock()
	h.l.all = append(h.l.all, rec)
	h.l.mu.Unlock()
	return nil
}

func (h logHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return logHandler{l: h.l, attrs: append(append([]slog.Attr(nil), h.attrs...), as...)}
}

func (h logHandler) WithGroup(string) slog.Handler { return h }

// fixture writes a built SPA into a new temporary directory: an index, a hashed asset, a
// favicon, a dotfile, and a sub-directory.
func fixture(tb testing.TB) string {
	tb.Helper()
	dir := tb.TempDir()
	files := map[string]string{
		"index.html":            `<!doctype html><title>t</title><script type="module" src="/assets/app-3f9a1c.js"></script>` + "\n",
		"assets/app-3f9a1c.js":  "console.log(1)\n",
		"assets/app-3f9a1c.css": "body{}\n",
		"favicon.ico":           "ico",
		".env":                  "SECRET=1",
		".well-known/x":         "x",
		"docs/page.txt":         "page",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	return dir
}

type options struct {
	baseURL string
	webDir  string
	listen  string
}

// newDashboard builds a dashboard on a fixture (or opts.webDir), with its log.
func newDashboard(tb testing.TB, opts options, providers ...webapi.Provider) (*dashboard.Dashboard, *logs) {
	tb.Helper()
	if opts.baseURL == "" {
		opts.baseURL = "http://" + testHost
	}
	if opts.webDir == "" {
		opts.webDir = fixture(tb)
	}
	if opts.listen == "" {
		opts.listen = "127.0.0.1:0"
	}
	cfg, err := dashboard.ParseConfig(opts.baseURL, opts.listen, opts.webDir)
	if err != nil {
		tb.Fatal(err)
	}
	l := &logs{}
	d, err := dashboard.New(cfg, dashboard.Deps{Log: slog.New(logHandler{l: l}), Now: time.Now}, providers...)
	if err != nil {
		tb.Fatal(err)
	}
	return d, l
}

// do sends one request through the dashboard's handler, middleware included.
func do(tb testing.TB, d *dashboard.Dashboard, method, target string, body io.Reader) *httptest.ResponseRecorder {
	tb.Helper()
	r := httptest.NewRequestWithContext(tb.Context(), method, target, body)
	r.Host = testHost
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	dashboard.Handler(d).ServeHTTP(rec, r)
	return rec
}

// provider is a test section.
type provider struct {
	name, title string
	api         func(r *webapi.Router)
}

func (p provider) Name() string         { return p.name }
func (p provider) Title() string        { return p.title }
func (p provider) API(r *webapi.Router) { p.api(r) }

// allow is a gate letting every request through as v.
func allow(v webapi.Viewer) func(*http.Request, webapi.Kind) (webapi.Viewer, *webapi.Error) {
	return func(*http.Request, webapi.Kind) (webapi.Viewer, *webapi.Error) { return v, nil }
}
