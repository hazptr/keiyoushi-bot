package dashboard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hazptr/kei-kun/internal/webapi"
)

// sectionPrefix is where a section's endpoints mount: /api/m/<name><path>.
const sectionPrefix = "/api/m/"

// mountAPI collects each provider's section, in order, and builds the /api dispatcher. It
// fails for a bad or repeated name, a bad or repeated path, two handlers for one method and
// path, a registration outside API, and a pattern http.ServeMux refuses or finds in conflict.
func (d *Dashboard) mountAPI(providers []webapi.Provider) (http.Handler, []*webapi.Section, error) {
	secs := make([]*webapi.Section, 0, len(providers))
	for _, p := range providers {
		s, err := webapi.Collect(p)
		if err != nil {
			return nil, nil, fmt.Errorf("mount: %w", err)
		}
		if slices.ContainsFunc(secs, func(o *webapi.Section) bool { return o.Name == s.Name }) {
			return nil, nil, fmt.Errorf("mount: section %q twice", s.Name)
		}
		secs = append(secs, s)
	}
	paths := map[string]*pathRoutes{}
	var order []string
	var errs []error
	for _, s := range secs {
		// A provider's API may have registered on another section's kept router.
		if err := s.Err(); err != nil {
			errs = append(errs, err)
		}
		for _, e := range s.Endpoints {
			pattern := sectionPrefix + s.Name + e.Path
			p, ok := paths[pattern]
			if !ok {
				p = &pathRoutes{byMethod: map[string]http.Handler{}}
				paths[pattern] = p
				order = append(order, pattern)
			}
			p.byMethod[e.Method] = d.endpoint(s.Name, e)
		}
	}
	mux := http.NewServeMux()
	for _, pattern := range order {
		p := paths[pattern]
		// HEAD is a GET without the body, as http.ServeMux treats a GET pattern; net/http
		// drops the body it writes.
		if get, ok := p.byMethod[http.MethodGet]; ok && p.byMethod[http.MethodHead] == nil {
			p.byMethod[http.MethodHead] = get
		}
		p.allow = strings.Join(slices.Sorted(maps.Keys(p.byMethod)), ", ")
		errs = append(errs, register(mux, pattern, p))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, nil, fmt.Errorf("mount: %w", err)
	}
	return &apiDispatcher{mux: mux}, secs, nil
}

// endpoint wraps e in the rules every /api route gets, in order: its body limit and timeout,
// the access gate, the admin-only check, then the handler with the error envelope.
func (d *Dashboard) endpoint(section string, e webapi.Endpoint) http.Handler {
	limit := e.BodyLimit
	if limit == 0 {
		limit = defaultBodyLimit
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > limit {
			writeAPIError(w, &webapi.Error{
				Status: http.StatusRequestEntityTooLarge, Code: webapi.CodeTooLarge, Msg: "Request body too large.",
			})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		ctx, cancel := d.withTimeout(r.Context(), w, e.Timeout)
		defer cancel()
		r = r.WithContext(ctx)
		v, refused := d.gate(r, e.Kind)
		if refused != nil {
			writeAPIError(w, refused)
			return
		}
		if e.Admin && !v.Admin {
			writeAPIError(w, &webapi.Error{Status: http.StatusForbidden, Code: webapi.CodeAdminOnly, Msg: "Admin only."})
			return
		}
		r = r.WithContext(webapi.WithViewer(ctx, v))
		d.answer(w, r, section, e.Serve(w, r))
	})
}

// writeGrace is how long past a route's own timeout its connection may still write, so the
// timeout's envelope gets out.
const writeGrace = 5 * time.Second

// withTimeout returns ctx, the request's context, bounded by the route's timeout (requestTimeout when 0). A
// route with its own timeout also moves the connection's read and write deadlines, which
// otherwise end a long download or upload at the server's limits.
func (d *Dashboard) withTimeout(ctx context.Context, w http.ResponseWriter, timeout time.Duration,
) (context.Context, context.CancelFunc) {
	if timeout == 0 {
		timeout = requestTimeout
	} else {
		rc := http.NewResponseController(w)
		now := d.now()
		// Unsupported only off a real connection (tests); the server's limits then stand.
		_ = rc.SetReadDeadline(now.Add(timeout))
		_ = rc.SetWriteDeadline(now.Add(timeout + writeGrace))
	}
	return context.WithTimeout(ctx, timeout)
}

// answer writes the envelope for an endpoint's error: a 4xx *webapi.Error as it is; a timeout
// 503 timeout, logged at warn; a client that went away nothing (debug log); anything else 500
// internal with the request ID, logged with its cause. Nothing is written when the endpoint
// already wrote (its response failed half-way).
func (d *Dashboard) answer(w http.ResponseWriter, r *http.Request, section string, err error) {
	if err == nil {
		return
	}
	st := stateOf(r)
	attrs := []slog.Attr{
		slog.String("request_id", st.id), slog.String("method", r.Method), slog.String("route", st.route),
		slog.String("section", section), slog.Any("err", err),
	}
	var ae *webapi.Error
	switch {
	case errors.Is(err, context.Canceled) && r.Context().Err() != nil:
		d.log.LogAttrs(r.Context(), slog.LevelDebug, "api request cancelled", attrs...)
	case st.w != nil && st.w.status != 0:
		d.log.LogAttrs(r.Context(), slog.LevelWarn, "api response failed", attrs...)
	case errors.Is(err, context.DeadlineExceeded):
		d.log.LogAttrs(r.Context(), slog.LevelWarn, "api request timed out", attrs...)
		webapi.WriteError(w, &webapi.Error{
			Status: http.StatusServiceUnavailable, Code: webapi.CodeTimeout, Msg: "Timed out.",
		}, st.id)
	case errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500:
		writeAPIError(w, ae)
	default:
		d.log.LogAttrs(r.Context(), slog.LevelError, "api request failed", attrs...)
		webapi.WriteError(w, &webapi.Error{
			Status: http.StatusInternalServerError, Code: webapi.CodeInternal, Msg: "Internal error.",
		}, st.id)
	}
}
