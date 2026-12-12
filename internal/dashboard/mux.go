package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/hazptr/kei-kun/internal/webapi"
)

// register adds pattern to mux. http.ServeMux panics for a malformed pattern or one that
// conflicts with an earlier pattern; this turns that into an error naming the pattern, so a
// provider's bad path fails New instead of the process.
func register(mux *http.ServeMux, pattern string, h http.Handler) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("register %q: %v", pattern, p)
		}
	}()
	mux.Handle(pattern, h)
	return nil
}

// routes is the outer mux (ADR 0006 §3). It holds exactly these patterns, which register
// without conflict: the catch-all is method-less (a method pattern with a less specific path
// than a method-less one would conflict) and checks its own method.
func (d *Dashboard) routes(api http.Handler) (http.Handler, error) {
	mux := http.NewServeMux()
	err := errors.Join(
		register(mux, "/api/", named(api)),
		register(mux, "GET /auth/login", named(http.HandlerFunc(signInUnavailable))),
		register(mux, "GET /auth/callback", named(http.HandlerFunc(signInUnavailable))),
		register(mux, "/", named(http.HandlerFunc(d.static))),
	)
	if err != nil {
		return nil, err
	}
	return noAPIRedirects(mux), nil
}

// noAPIRedirects answers 404 not_found for a path under /api that the mux would redirect (an
// unclean path, or /api itself to /api/): no API path redirects, and the client sees the API's
// envelope rather than an HTML redirect.
func noAPIRedirects(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isUnder(r.URL.Path, "/api") && (r.URL.Path == "/api" || !isClean(r.URL.Path)) {
			stateOf(r).route = "/api/"
			writeAPIError(w, &webapi.Error{Status: http.StatusNotFound, Code: webapi.CodeNotFound, Msg: "Not found."})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// named records the pattern that took the request, for the log.
func named(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stateOf(r).route = r.Pattern
		next.ServeHTTP(w, r)
	})
}

// signInUnavailable answers /auth until sign-in exists.
func signInUnavailable(w http.ResponseWriter, _ *http.Request) {
	writeText(w, http.StatusServiceUnavailable, "Sign-in not available.")
}

// apiDispatcher serves /api/: an inner ServeMux with one method-less pattern per registered
// path, whose handler picks by method. A path nobody registered (the inner mux reports an
// empty pattern) is 404 not_found; /api/… never reaches the SPA.
type apiDispatcher struct {
	mux *http.ServeMux
}

func (a *apiDispatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// noAPIRedirects has refused unclean paths, so the inner mux never redirects.
	if _, pattern := a.mux.Handler(r); pattern == "" {
		writeAPIError(w, &webapi.Error{Status: http.StatusNotFound, Code: webapi.CodeNotFound, Msg: "Not found."})
		return
	}
	a.mux.ServeHTTP(w, r)
}

// isClean reports whether p is as http.ServeMux would leave it: cleaned, keeping a trailing
// slash.
func isClean(p string) bool {
	c := path.Clean(p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c == p
}

// pathRoutes is one /api path: its endpoint per method.
type pathRoutes struct {
	byMethod map[string]http.Handler
	allow    string // the methods, for Allow
}

func (p *pathRoutes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	stateOf(r).route = r.Pattern
	h, ok := p.byMethod[r.Method]
	if !ok {
		w.Header().Set("Allow", p.allow)
		writeAPIError(w, &webapi.Error{
			Status: http.StatusMethodNotAllowed, Code: webapi.CodeMethodNotAllowed, Msg: "Method not allowed.",
		})
		return
	}
	h.ServeHTTP(w, r)
}

// writeAPIError answers under /api with the envelope.
func writeAPIError(w http.ResponseWriter, e *webapi.Error) {
	webapi.WriteError(w, e, "")
}
