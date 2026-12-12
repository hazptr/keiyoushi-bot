package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseConfig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, base, listen, web string
		want                    string // BaseURL; "" with err set
		secure                  bool
		err                     string // in the error
	}{
		{name: "off", base: "", want: ""},
		{name: "https", base: "https://dash.example", want: "https://dash.example", secure: true},
		{name: "https with port", base: "https://dash.example:8443", want: "https://dash.example:8443", secure: true},
		{name: "https default port dropped", base: "https://Dash.Example:443/", want: "https://dash.example", secure: true},
		{name: "http localhost", base: "http://localhost:5173", want: "http://localhost:5173"},
		{name: "http 127.0.0.1", base: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{name: "http ::1", base: "http://[::1]:8080", want: "http://[::1]:8080"},
		{name: "http default port dropped", base: "http://localhost:80", want: "http://localhost"},
		{name: "http elsewhere", base: "http://dash.example", err: "DASHBOARD_BASE_URL"},
		{name: "http private address", base: "http://192.168.1.2:8080", err: "use https"},
		{name: "other scheme", base: "ftp://dash.example", err: "want https://"},
		{name: "no scheme", base: "dash.example", err: "want https://"},
		{name: "no host", base: "https://", err: "no host"},
		{name: "path", base: "https://dash.example/admin", err: "path not allowed"},
		{name: "query", base: "https://dash.example?x=1", err: "query not allowed"},
		{name: "empty query", base: "https://dash.example?", err: "query not allowed"},
		{name: "fragment", base: "https://dash.example#x", err: "fragment not allowed"},
		{name: "empty fragment", base: "https://dash.example#", err: "fragment not allowed"},
		{name: "user info", base: "https://u:p@dash.example", err: "user info not allowed"},
		{name: "port zero", base: "https://dash.example:0", err: "out of range"},
		{name: "port too big", base: "https://dash.example:65536", err: "out of range"},
		{name: "empty port", base: "https://dash.example:", err: "out of range"},
		{name: "opaque", base: "https:dash.example", err: "no host"},
		{name: "bad listen", base: "https://d.example", listen: "8080", err: "DASHBOARD_LISTEN"},
		{name: "listen port out of range", base: "https://d.example", listen: ":70000", err: "DASHBOARD_LISTEN"},
		{name: "listen any address", base: "https://d.example", listen: ":8080", want: "https://d.example", secure: true},
		{name: "relative web dir", base: "https://d.example", web: "web/dist", err: "DASHBOARD_WEB_DIR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := ParseConfig(tt.base, tt.listen, tt.web)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("err = %v, want %q", err, tt.err)
				}
				if c.On() {
					t.Errorf("config on with an error: %+v", c)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.BaseURL != tt.want || c.secure != tt.secure || c.On() != (tt.want != "") {
				t.Errorf("got %q secure %t, want %q secure %t", c.BaseURL, c.secure, tt.want, tt.secure)
			}
		})
	}
}

func TestParseConfigDefaults(t *testing.T) {
	t.Parallel()
	c, err := ParseConfig("http://localhost:8080", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8080" || c.WebDir != "/web" || c.host != "localhost:8080" {
		t.Errorf("%+v", c)
	}
	_, err = ParseConfig("http://dash.example", "x", "rel")
	for _, v := range []string{"DASHBOARD_BASE_URL", "DASHBOARD_LISTEN", "DASHBOARD_WEB_DIR"} {
		if err == nil || !strings.Contains(err.Error(), v) {
			t.Errorf("all errors at once: %v lacks %s", err, v)
		}
	}
}

// TestCookieRule: every cookie the dashboard sets, for an http and an https base URL, keeps
// the rule; deleting one keeps it too.
func TestCookieRule(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"http://localhost:8080", "https://dash.example"} {
		c, err := ParseConfig(base, "", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{sessionCookie, loginCookie} {
			for _, maxAge := range []time.Duration{10 * time.Minute, 0} {
				ck := c.cookie(name, "v", maxAge)
				if err := checkCookie(ck); err != nil {
					t.Errorf("%s %s: %v", base, name, err)
				}
				wantName := name
				if c.secure {
					wantName = "__Host-" + name
				}
				if ck.Name != wantName || ck.Secure != c.secure || !ck.HttpOnly || ck.Domain != "" {
					t.Errorf("%s: %+v", base, ck)
				}
				if maxAge == 0 && (ck.MaxAge != -1 || ck.Value != "") {
					t.Errorf("delete: %+v", ck)
				}
				rec := httptest.NewRecorder()
				if err := setCookie(rec, ck); err != nil {
					t.Error(err)
				}
				set := rec.Header().Get("Set-Cookie")
				if !strings.Contains(set, "HttpOnly") || !strings.Contains(set, "Path=/") ||
					!strings.Contains(set, "SameSite=Lax") || strings.Contains(set, "Domain") ||
					strings.Contains(set, "Secure") != c.secure {
					t.Errorf("Set-Cookie %q", set)
				}
			}
		}
	}
}

func TestCookieRuleRefuses(t *testing.T) {
	t.Parallel()
	good := func() *http.Cookie {
		return &http.Cookie{Name: "__Host-x", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	}
	tests := []struct {
		name  string
		spoil func(c *http.Cookie)
	}{
		{"domain", func(c *http.Cookie) { c.Domain = "example.com" }},
		{"path", func(c *http.Cookie) { c.Path = "/api" }},
		{"not secure", func(c *http.Cookie) { c.Secure = false }},
		{"secure without prefix", func(c *http.Cookie) { c.Name = "x" }},
		{"not HttpOnly", func(c *http.Cookie) { c.HttpOnly = false }},
		{"SameSite None", func(c *http.Cookie) { c.SameSite = http.SameSiteNoneMode }},
	}
	if err := checkCookie(good()); err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := good()
			tt.spoil(c)
			rec := httptest.NewRecorder()
			if err := setCookie(rec, c); err == nil {
				t.Error("no error")
			}
			if rec.Header().Get("Set-Cookie") != "" {
				t.Error("cookie sent")
			}
		})
	}
}

func TestStaticName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path, name string
		status     int
	}{
		{"/", "", 0},
		{"/index.html", "index.html", 0},
		{"/assets/a.js", "assets/a.js", 0},
		{"/a//b/./c", "a/b/c", 0},
		{"/..", "", 400},
		{"/a/../b", "", 400},
		{"/a/..", "", 400},
		{"/a\x00b", "", 400},
		{"relative", "", 400},
		{"/.env", "", 404},
		{"/.git/config", "", 404},
		{"/a/.hidden", "", 404},
		{"/a..b", "a..b", 0},
	}
	for _, tt := range tests {
		name, status := staticName(tt.path)
		if name != tt.name || status != tt.status {
			t.Errorf("staticName(%q) = %q %d, want %q %d", tt.path, name, status, tt.name, tt.status)
		}
	}
}

func TestCanonicalHost(t *testing.T) {
	t.Parallel()
	tests := []struct{ scheme, in, want string }{
		{"https", "Dash.Example:443", "dash.example"},
		{"https", "dash.example:80", "dash.example:80"},
		{"http", "localhost:80", "localhost"},
		{"http", "[::1]:80", "[::1]"},
		{"http", "[::1]:8080", "[::1]:8080"},
	}
	for _, tt := range tests {
		if got := canonicalHost(tt.scheme, tt.in); got != tt.want {
			t.Errorf("canonicalHost(%s, %s) = %s, want %s", tt.scheme, tt.in, got, tt.want)
		}
	}
}
