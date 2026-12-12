package webapi

import (
	"net/http"
)

// Get registers a GET endpoint at path, relative to the section ("/cases/{id}"); the result
// is sent as JSON.
func Get[Resp any](r *Router, path string, h func(r *http.Request) (Resp, error)) {
	r.add(Endpoint{Method: http.MethodGet, Path: path, Kind: KindRead, Serve: noBody(h)})
}

// Query registers a POST that changes nothing (a search, a validation preview): CSRF-checked,
// not audited, no forced access recheck. The body is decoded into Req, unknown members refused.
func Query[Req, Resp any](r *Router, path string, h func(r *http.Request, req Req) (Resp, error)) {
	r.add(Endpoint{Method: http.MethodPost, Path: path, Kind: KindQuery, Serve: withBody(h)})
}

// Post registers a POST that changes state: CSRF-checked, access rechecked if older than
// 30 s, audited. The body is decoded into Req, unknown members refused.
func Post[Req, Resp any](r *Router, path string, h func(r *http.Request, req Req) (Resp, error)) {
	r.add(Endpoint{Method: http.MethodPost, Path: path, Kind: KindChange, Serve: withBody(h)})
}

// Patch registers a PATCH, with Post's rules.
func Patch[Req, Resp any](r *Router, path string, h func(r *http.Request, req Req) (Resp, error)) {
	r.add(Endpoint{Method: http.MethodPatch, Path: path, Kind: KindChange, Serve: withBody(h)})
}

// Delete registers a DELETE, with Post's rules; it takes no body.
func Delete[Resp any](r *Router, path string, h func(r *http.Request) (Resp, error)) {
	r.add(Endpoint{Method: http.MethodDelete, Path: path, Kind: KindChange, Serve: noBody(h)})
}

// Raw registers a plain handler for what JSON can't carry (a download, a file import), with
// the same session, access, CSRF and audit rules by method: GET and HEAD read, POST, PUT, PATCH
// and DELETE change state unless o.Query says they don't. o.BodyLimit replaces the 64 KB body
// limit; o.Timeout replaces the 15 s request timeout and sets the connection's read and write
// deadlines to match, so a stream may run past the server's 30 s write timeout. The handler may
// flush (http.ResponseController) as it streams.
func Raw(r *Router, method, path string, h http.Handler, o RawOpts) {
	kind := KindChange
	switch {
	case method == http.MethodGet || method == http.MethodHead:
		kind = KindRead
	case o.Query:
		kind = KindQuery
	}
	r.add(Endpoint{
		Method: method, Path: path, Kind: kind, BodyLimit: o.BodyLimit, Timeout: o.Timeout,
		Serve: func(w http.ResponseWriter, req *http.Request) error {
			h.ServeHTTP(w, req)
			return nil
		},
	})
}

func noBody[Resp any](h func(r *http.Request) (Resp, error)) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		resp, err := h(r)
		if err != nil {
			return err
		}
		return WriteJSON(w, http.StatusOK, resp)
	}
}

func withBody[Req, Resp any](h func(r *http.Request, req Req) (Resp, error),
) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		var req Req
		if err := Decode(r.Body, &req); err != nil {
			return err
		}
		resp, err := h(r, req)
		if err != nil {
			return err
		}
		return WriteJSON(w, http.StatusOK, resp)
	}
}
