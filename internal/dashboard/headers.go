package dashboard

import (
	"net/http"
	"strings"
)

// csp is the Content-Security-Policy of every response (ADR 0006 §11): script only from our
// origin with no inline or evaluated code; inline style allowed so the UI libraries work as
// shipped and index.html is never rewritten; images also from Discord's CDN (avatars, emoji).
const csp = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: https://cdn.discordapp.com; font-src 'self'; connect-src 'self'; " +
	"manifest-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// permissionsPolicy denies the powerful features the dashboard never uses. Only features
// browsers recognise are listed: an unknown one is a console warning on every page.
const permissionsPolicy = "accelerometer=(), camera=(), display-capture=(), encrypted-media=(), " +
	"geolocation=(), gyroscope=(), hid=(), idle-detection=(), magnetometer=(), microphone=(), " +
	"midi=(), payment=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), " +
	"xr-spatial-tracking=()"

// hsts is sent with an https base URL: two years, this host only.
const hsts = "max-age=63072000"

// securityHeaders sets the headers every response carries, before anything else writes, so
// errors, redirects and recovered panics carry them too. /api and /auth are never cached;
// static files set their own Cache-Control.
func (d *Dashboard) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", permissionsPolicy)
		if d.cfg.secure {
			h.Set("Strict-Transport-Security", hsts)
		}
		if isUnder(r.URL.Path, "/api") || isUnder(r.URL.Path, "/auth") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// isUnder reports whether p is root or below it.
func isUnder(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+"/")
}
