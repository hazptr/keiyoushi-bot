package dashboard_test

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hazptr/kei-kun/internal/dashboard"
	"github.com/hazptr/kei-kun/internal/webapi"
)

type thing struct {
	ID     string   `json:"id"`
	Viewer string   `json:"viewer"`
	Tags   []string `json:"tags"`
}

var errBroken = errors.New("database broken")

// things is a test section with an endpoint of every kind, an admin-only one, and ones that
// fail in each way.
func things() provider {
	return provider{name: "things", title: "Things", api: func(r *webapi.Router) {
		webapi.Get(r, "/things/{id}", func(r *http.Request) (thing, error) {
			return thing{ID: r.PathValue("id"), Viewer: webapi.ViewerOf(r).Name}, nil
		})
		webapi.Query(r, "/things/search", func(_ *http.Request, q thing) ([]thing, error) {
			return []thing{q}, nil
		})
		webapi.Post(r, "/things", func(_ *http.Request, in thing) (thing, error) { return in, nil })
		webapi.Patch(r.Admin(), "/things/{id}", func(r *http.Request, in thing) (thing, error) {
			in.ID = r.PathValue("id")
			return in, nil
		})
		webapi.Delete(r, "/things/{id}", func(*http.Request) (struct{}, error) {
			return struct{}{}, fmt.Errorf("delete: %w", &webapi.Error{Status: 409, Code: webapi.CodeConflict, Msg: "Conflict."})
		})
		webapi.Get(r, "/broken", func(*http.Request) (thing, error) { return thing{}, fmt.Errorf("load: %w", errBroken) })
		webapi.Get(r, "/panics", func(*http.Request) (thing, error) {
			panic("handler bug") //nolint:forbidigo // the panic under test
		})
		webapi.Get(r, "/deadline", func(r *http.Request) (string, error) {
			dl, ok := r.Context().Deadline()
			if !ok {
				return "none", nil
			}
			return time.Until(dl).Round(time.Second).String(), nil
		})
		webapi.Raw(r, http.MethodPost, "/import", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n, err := r.Body.Read(make([]byte, 200<<10))
			if err != nil && n == 0 {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprintf(w, "%d", n)
		}), webapi.RawOpts{BodyLimit: 256 << 10})
	}}
}

func TestHeaders(t *testing.T) {
	t.Parallel()
	const csp = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: https://cdn.discordapp.com; font-src 'self'; connect-src 'self'; " +
		"manifest-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
	for _, base := range []string{"http://" + testHost, "https://" + testHost} {
		d, _ := newDashboard(t, options{baseURL: base}, things())
		dashboard.SetGate(d, allow(webapi.Viewer{Name: "ann"}))
		for _, tt := range []struct {
			name, method, path, host string
			status                   int
			cache                    string
		}{
			{"page", "GET", "/", testHost, 200, "no-cache"},
			{"asset", "GET", "/assets/app-3f9a1c.js", testHost, 200, "public, max-age=31536000, immutable"},
			{"static 404", "GET", "/assets/nope.js", testHost, 404, ""},
			{"static 405", "DELETE", "/", testHost, 405, ""},
			{"api", "GET", "/api/m/things/things/1", testHost, 200, "no-store"},
			{"api 404", "GET", "/api/nope", testHost, 404, "no-store"},
			{"api 500", "GET", "/api/m/things/broken", testHost, 500, "no-store"},
			{"api panic", "GET", "/api/m/things/panics", testHost, 500, "no-store"},
			{"auth", "GET", "/auth/login", testHost, 503, "no-store"},
			{"wrong host", "GET", "/", "evil.example", 421, ""},
		} {
			r := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil)
			r.Host = tt.host
			rec := httptest.NewRecorder()
			dashboard.Handler(d).ServeHTTP(rec, r)
			h := rec.Header()
			where := base + " " + tt.name
			if rec.Code != tt.status {
				t.Errorf("%s: status %d, want %d", where, rec.Code, tt.status)
			}
			for k, want := range map[string]string{
				"Content-Security-Policy":      csp,
				"X-Content-Type-Options":       "nosniff",
				"Referrer-Policy":              "same-origin",
				"X-Frame-Options":              "DENY",
				"Cross-Origin-Opener-Policy":   "same-origin",
				"Cross-Origin-Resource-Policy": "same-origin",
			} {
				if got := h.Get(k); got != want {
					t.Errorf("%s: %s = %q, want %q", where, k, got, want)
				}
			}
			for _, feature := range []string{"camera=()", "microphone=()", "geolocation=()", "payment=()", "usb=()"} {
				if !strings.Contains(h.Get("Permissions-Policy"), feature) {
					t.Errorf("%s: Permissions-Policy lacks %s", where, feature)
				}
			}
			hsts := h.Get("Strict-Transport-Security")
			if strings.HasPrefix(base, "https") != (hsts == "max-age=63072000") {
				t.Errorf("%s: HSTS %q", where, hsts)
			}
			if tt.cache != "" && h.Get("Cache-Control") != tt.cache {
				t.Errorf("%s: Cache-Control %q, want %q", where, h.Get("Cache-Control"), tt.cache)
			}
			if h.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("%s: CORS header sent", where)
			}
		}
	}
}

func TestHostCheck(t *testing.T) {
	t.Parallel()
	tests := []struct {
		base, host string
		ok         bool
	}{
		{"http://localhost:8080", "localhost:8080", true},
		{"http://localhost:8080", "LOCALHOST:8080", true},
		{"http://localhost:8080", "localhost", false},
		{"http://localhost:8080", "127.0.0.1:8080", false},
		{"http://localhost:8080", "evil.example", false},
		{"http://localhost:8080", "", false},
		{"https://dash.example", "dash.example", true},
		{"https://dash.example", "dash.example:443", true},
		{"https://dash.example", "dash.example:8443", false},
		{"https://dash.example", "dash.example.evil.example", false},
		{"http://[::1]:8080", "[::1]:8080", true},
		{"http://[::1]", "[::1]:80", true},
		{"http://[::1]", "[::1]", true},
		{"http://[::1]:8080", "[::1]", false},
		{"https://dash.example", "dash.example:", false},
		{"https://dash.example", "dash.example:0443", false},
	}
	for _, tt := range tests {
		d, _ := newDashboard(t, options{baseURL: tt.base})
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
		r.Host = tt.host
		rec := httptest.NewRecorder()
		dashboard.Handler(d).ServeHTTP(rec, r)
		if got := rec.Code != http.StatusMisdirectedRequest; got != tt.ok {
			t.Errorf("base %s, Host %q: status %d", tt.base, tt.host, rec.Code)
		}
		if !tt.ok && rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("421 cacheable: %v", rec.Header())
		}
	}
}

// TestSignedOut: every registered /api route answers 401 while nobody can sign in, before
// any handler runs or any body is read.
func TestSignedOut(t *testing.T) {
	t.Parallel()
	d, _ := newDashboard(t, options{}, things())
	s, err := webapi.Collect(things())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range s.Endpoints {
		path := "/api/m/things" + strings.ReplaceAll(e.Path, "{id}", "1")
		rec := do(t, d, e.Method, path, strings.NewReader(`{}`))
		want := `{"error":{"code":"unauthenticated","message":"Not signed in.","fields":[]}}`
		if rec.Code != http.StatusUnauthorized || rec.Body.String() != want {
			t.Errorf("%s %s: %d %s", e.Method, path, rec.Code, rec.Body)
		}
	}
}

func TestAPIRouting(t *testing.T) {
	t.Parallel()
	d, _ := newDashboard(t, options{}, things())
	dashboard.SetGate(d, allow(webapi.Viewer{UserID: 1, Name: "ann"}))
	admin, _ := newDashboard(t, options{}, things())
	dashboard.SetGate(admin, allow(webapi.Viewer{UserID: 2, Name: "root", Admin: true}))
	tests := []struct {
		name   string
		d      *dashboard.Dashboard
		method string
		path   string
		body   string
		status int
		want   string
		allow  string
	}{
		{"get", d, "GET", "/api/m/things/things/7", "", 200, `{"id":"7","viewer":"ann","tags":[]}`, ""},
		{"query", d, "POST", "/api/m/things/things/search", `{"id":"q"}`, 200, `[{"id":"q","viewer":"","tags":[]}]`, ""},
		{"post", d, "POST", "/api/m/things/things", `{"tags":["a"]}`, 200, `{"id":"","viewer":"","tags":["a"]}`, ""},
		{
			"unknown member", d, "POST", "/api/m/things/things", `{"name":"x"}`, 400,
			`{"error":{"code":"bad_request","message":"Unknown field: /name.","fields":[]}}`, "",
		},
		{
			"admin route, not admin", d, "PATCH", "/api/m/things/things/7", `{}`, 403,
			`{"error":{"code":"admin_only","message":"Admin only.","fields":[]}}`, "",
		},
		{"admin route, admin", admin, "PATCH", "/api/m/things/things/7", `{}`, 200, `{"id":"7","viewer":"","tags":[]}`, ""},
		{
			"provider error", d, "DELETE", "/api/m/things/things/7", "", 409,
			`{"error":{"code":"conflict","message":"Conflict.","fields":[]}}`, "",
		},
		{
			"no such route", d, "GET", "/api/m/things/nothing", "", 404,
			`{"error":{"code":"not_found","message":"Not found.","fields":[]}}`, "",
		},
		{
			"no such section", d, "GET", "/api/m/other/things/7", "", 404,
			`{"error":{"code":"not_found","message":"Not found.","fields":[]}}`, "",
		},
		{
			"trailing slash", d, "GET", "/api/m/things/things/7/", "", 404,
			`{"error":{"code":"not_found","message":"Not found.","fields":[]}}`, "",
		},
		{
			"wrong method", d, "PUT", "/api/m/things/things/7", "", 405,
			`{"error":{"code":"method_not_allowed","message":"Method not allowed.","fields":[]}}`, "DELETE, GET, HEAD, PATCH",
		},
		{
			"wrong method, one", d, "GET", "/api/m/things/things", "", 405,
			`{"error":{"code":"method_not_allowed","message":"Method not allowed.","fields":[]}}`, "POST",
		},
		{"deadline", d, "GET", "/api/m/things/deadline", "", 200, `"15s"`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var rec *httptest.ResponseRecorder
			if tt.body == "" {
				rec = do(t, tt.d, tt.method, tt.path, nil)
			} else {
				rec = do(t, tt.d, tt.method, tt.path, strings.NewReader(tt.body))
			}
			if rec.Code != tt.status || rec.Body.String() != tt.want {
				t.Errorf("%d %s, want %d %s", rec.Code, rec.Body, tt.status, tt.want)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type %q", ct)
			}
			if got := rec.Header().Get("Allow"); got != tt.allow {
				t.Errorf("Allow %q, want %q", got, tt.allow)
			}
		})
	}
}

// TestInternalErrors: an error that isn't a webapi.Error, or a panic, is a 500 envelope with
// the request ID, and the log names the cause under the same ID.
func TestInternalErrors(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ path, logged, cause string }{
		{"/api/m/things/broken", "api request failed", "load: database broken"},
		{"/api/m/things/panics", "request panicked", "handler bug"},
	} {
		d, logs := newDashboard(t, options{}, things())
		dashboard.SetGate(d, allow(webapi.Viewer{Name: "ann"}))
		rec := do(t, d, "GET", tt.path, nil)
		var env webapi.Envelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: %v (%s)", tt.path, err, rec.Body)
		}
		if rec.Code != 500 || env.Error.Code != "internal" || env.Error.Message != "Internal error." || env.Error.RequestID == "" {
			t.Errorf("%s: %d %+v", tt.path, rec.Code, env)
		}
		if strings.Contains(rec.Body.String(), "database") || strings.Contains(rec.Body.String(), "bug") {
			t.Errorf("%s: cause in the response: %s", tt.path, rec.Body)
		}
		recs := logs.find(tt.logged)
		if len(recs) != 1 || recs[0].level != slog.LevelError || recs[0].attrs["request_id"] != env.Error.RequestID ||
			!strings.Contains(recs[0].attrs["err"]+recs[0].attrs["panic"], tt.cause) ||
			recs[0].attrs["route"] != "/api/m/things"+strings.TrimPrefix(tt.path, "/api/m/things") {
			t.Errorf("%s: logged %+v", tt.path, recs)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	t.Parallel()
	d, _ := newDashboard(t, options{}, things())
	dashboard.SetGate(d, allow(webapi.Viewer{Name: "ann"}))
	big := `{"id":"` + strings.Repeat("x", 70<<10) + `"}`
	tooLarge := `{"error":{"code":"too_large","message":"Request body too large.","fields":[]}}`
	tests := []struct {
		name, path, body string
		chunked          bool // no Content-Length: the limit is found while reading
		status           int
		want             string
	}{
		{"typed, declared length", "/api/m/things/things", big, false, 413, tooLarge},
		{"typed, chunked", "/api/m/things/things", big, true, 413, tooLarge},
		{"raw with its own limit", "/api/m/things/import", big, false, 200, fmt.Sprint(len(big))},
		{"raw past its own limit", "/api/m/things/import", strings.Repeat("x", 300<<10), false, 413, tooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), "POST", tt.path, strings.NewReader(tt.body))
			r.Host = testHost
			if tt.chunked {
				r.ContentLength = -1
			}
			rec := httptest.NewRecorder()
			dashboard.Handler(d).ServeHTTP(rec, r)
			if rec.Code != tt.status || rec.Body.String() != tt.want {
				t.Errorf("%d %.200s, want %d %s", rec.Code, rec.Body, tt.status, tt.want)
			}
		})
	}
}

func TestNewErrors(t *testing.T) {
	t.Parallel()
	get := func(*http.Request) (int, error) { return 0, nil }
	var kept *webapi.Router
	tests := []struct {
		name      string
		providers []webapi.Provider
		want      string
	}{
		{"bad name", []webapi.Provider{provider{name: "Things", title: "T", api: func(*webapi.Router) {}}}, `section name "Things"`},
		{"same name twice", []webapi.Provider{things(), things()}, `section "things" twice`},
		{"bad path", []webapi.Provider{provider{name: "a", title: "T", api: func(r *webapi.Router) {
			webapi.Get(r, "x", get)
		}}}, "GET x: path must start with /"},
		{"same method and path", []webapi.Provider{provider{name: "a", title: "T", api: func(r *webapi.Router) {
			webapi.Post(r, "/x", func(*http.Request, struct{}) (int, error) { return 0, nil })
			webapi.Raw(r, "POST", "/x", http.NotFoundHandler(), webapi.RawOpts{})
		}}}, "POST /x: registered twice"},
		{"conflicting patterns", []webapi.Provider{provider{name: "a", title: "T", api: func(r *webapi.Router) {
			webapi.Get(r, "/x/{id}", get)
			webapi.Post(r, "/x/{name}", func(*http.Request, struct{}) (int, error) { return 0, nil })
		}}}, `register "/api/m/a/x/{name}"`},
		{"malformed wildcard", []webapi.Provider{provider{name: "a", title: "T", api: func(r *webapi.Router) {
			webapi.Get(r, "/x/{id", get)
		}}}, `register "/api/m/a/x/{id"`},
		{"registered on another section's router", []webapi.Provider{
			provider{name: "a", title: "A", api: func(r *webapi.Router) { kept = r }},
			provider{name: "b", title: "B", api: func(*webapi.Router) { webapi.Get(kept, "/late", get) }},
		}, "GET /late: registered outside API"},
	}
	for _, tt := range tests {
		cfg, err := dashboard.ParseConfig("http://localhost:8080", "", "")
		if err != nil {
			t.Fatal(err)
		}
		d, err := dashboard.New(cfg, dashboard.Deps{Log: slog.New(slog.DiscardHandler), Now: time.Now}, tt.providers...)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
		if d != nil {
			t.Errorf("%s: a dashboard with an error", tt.name)
		}
	}
	if _, err := dashboard.New(dashboard.Config{}, dashboard.Deps{Log: slog.New(slog.DiscardHandler), Now: time.Now}); err == nil {
		t.Error("off config: no error")
	}
}

func TestSectionsInOrder(t *testing.T) {
	t.Parallel()
	none := func(*webapi.Router) {}
	d, _ := newDashboard(t, options{}, provider{name: "z", title: "Z", api: none}, things(), provider{name: "a", title: "A", api: none})
	if got := dashboard.Sections(d); !slices.Equal(got, []string{"z", "things", "a"}) {
		t.Errorf("sections %v", got)
	}
}

// TestRequestLog: one debug record per request with the registered pattern, never the raw
// path or query.
func TestRequestLog(t *testing.T) {
	t.Parallel()
	d, logs := newDashboard(t, options{}, things())
	do(t, d, "GET", "/api/m/things/things/12345?secret=1", nil)
	do(t, d, "GET", "/m/settings?code=abc", nil)
	recs := logs.find("request")
	if len(recs) != 2 {
		t.Fatalf("records %+v", recs)
	}
	for i, want := range []string{"/api/m/things/things/{id}", "/"} {
		r := recs[i]
		if r.level != slog.LevelDebug || r.attrs["route"] != want || r.attrs["request_id"] == "" || r.attrs["status"] == "" {
			t.Errorf("record %d: %+v, want route %s", i, r, want)
		}
		for _, v := range r.attrs {
			if strings.Contains(v, "secret") || strings.Contains(v, "abc") || strings.Contains(v, "12345") {
				t.Errorf("record %d leaks %q", i, v)
			}
		}
	}
}
