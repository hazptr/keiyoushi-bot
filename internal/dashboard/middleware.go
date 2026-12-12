package dashboard

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/hazptr/kei-kun/internal/webapi"
)

// Request limits (ADR 0006 §11).
const (
	requestTimeout   = 15 * time.Second
	defaultBodyLimit = 64 << 10
)

// reqState is what the middleware learns about a request on its way through: its ID, the
// route that took it (a registered pattern, never the raw path) and the status written.
type reqState struct {
	id    string
	route string
	w     *statusWriter
}

type stateKey struct{}

// stateOf returns the request's state; every request through handler has one.
func stateOf(r *http.Request) *reqState {
	if s, ok := r.Context().Value(stateKey{}).(*reqState); ok {
		return s
	}
	return &reqState{}
}

// statusWriter remembers the status written, for the log and for recover.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= http.StatusOK { // 1xx responses come before the real one
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	if err != nil {
		return n, fmt.Errorf("write response: %w", err)
	}
	return n, nil
}

// Flush sends what is buffered, for handlers that stream (http.Flusher).
func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	// A writer that can't flush has nothing buffered to send; the stream still completes.
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the connection's writer (deadlines, hijack).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// middleware is the server's handler: the middleware of ADR 0006 §11, outermost first, around mux.
func (d *Dashboard) middleware(mux http.Handler) http.Handler {
	h := d.bodyLimit(mux)
	h = timeout(h)
	h = d.logRequests(h)
	h = d.checkHost(h)
	h = d.securityHeaders(h)
	return d.recoverPanics(h)
}

// recoverPanics gives the request its ID and state, and turns a panic below into a logged
// 500 (the envelope under /api) if nothing was written yet. After a partial write it aborts the
// connection instead, so a truncated response never looks complete.
func (d *Dashboard) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := &reqState{id: rand.Text(), w: &statusWriter{ResponseWriter: w}}
		r = r.WithContext(context.WithValue(r.Context(), stateKey{}, st))
		defer d.recoverFrom(r, st)
		next.ServeHTTP(st.w, r)
	})
}

// recoverFrom, deferred, handles a panic of the request's handlers: http.ErrAbortHandler (a
// deliberate abort) goes on to the server unlogged, which drops the connection; any other panic
// is logged and answered 500 if nothing was written yet, else turned into that abort.
func (d *Dashboard) recoverFrom(r *http.Request, st *reqState) {
	p := recover()
	if p == nil {
		return
	}
	if err, ok := p.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		panic(p) //nolint:forbidigo // net/http's abort protocol: it closes the connection and logs nothing
	}
	d.log.ErrorContext(r.Context(), "request panicked", slog.String("request_id", st.id),
		slog.String("method", r.Method), slog.String("route", st.route), slog.Any("panic", p),
		slog.String("stack", string(debug.Stack())))
	if st.w.status != 0 {
		panic(http.ErrAbortHandler) //nolint:forbidigo // half a response is out: drop the connection so it can't look complete
	}
	d.internalError(st.w, r, st.id)
}

// internalError answers 500 with the request ID, as the envelope under /api.
func (d *Dashboard) internalError(w http.ResponseWriter, r *http.Request, id string) {
	if isUnder(r.URL.Path, "/api") {
		webapi.WriteError(w, &webapi.Error{
			Status: http.StatusInternalServerError, Code: webapi.CodeInternal, Msg: "Internal error.",
		}, id)
		return
	}
	writeText(w, http.StatusInternalServerError, "Internal error. Request ID: "+id+".")
}

// checkHost refuses a Host other than the base URL's with 421: it stops DNS rebinding against
// the loopback listener. A proxy in front must pass the public host through.
func (d *Dashboard) checkHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if canonicalHost(d.cfg.scheme(), r.Host) != d.cfg.host {
			w.Header().Set("Cache-Control", "no-store")
			writeText(w, http.StatusMisdirectedRequest, "Unknown host.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// logRequests writes one debug record per request: never the query string, cookies or body.
// A handler that wrote nothing is logged as the 200 the server sends for it.
func (d *Dashboard) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := d.now()
		next.ServeHTTP(w, r)
		st := stateOf(r)
		status := st.w.status
		if status == 0 {
			status = http.StatusOK
		}
		d.log.DebugContext(r.Context(), "request", slog.String("request_id", st.id),
			slog.String("method", r.Method), slog.String("route", st.route), slog.Int("status", status),
			slog.Duration("duration", d.now().Sub(start)))
	})
}

// timeout bounds each request's context outside /api; each /api route applies its own
// (webapi.RawOpts.Timeout), which a deadline here would cut short. The server's write timeout
// is the hard stop.
func timeout(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isUnder(r.URL.Path, "/api") {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// bodyLimit caps request bodies at the default limit outside /api; each /api route applies its
// own (webapi.RawOpts.BodyLimit), which a cap here would cut short.
func (d *Dashboard) bodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isUnder(r.URL.Path, "/api") {
			r.Body = http.MaxBytesReader(w, r.Body, defaultBodyLimit)
		}
		next.ServeHTTP(w, r)
	})
}

// writeText answers outside /api with a plain-text message. It only carries failures (4xx,
// 5xx), so it is never cached.
func writeText(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg + "\n")) // a failed write is the client's connection
}
