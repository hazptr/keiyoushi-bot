// Package webapi is the contract between the dashboard's server and the sections that
// contribute its pages (ADR 0006 §2): a Provider registers typed JSON endpoints on a Router, and
// the dashboard mounts them under /api/m/<name>/ behind sign-in, access, CSRF and audit. It holds
// no server, authentication or SQL, so any feature may implement a Provider without importing
// the dashboard.
//
// A provider registers in API and nowhere else:
//
//	func (m *Module) API(r *webapi.Router) {
//		webapi.Get(r, "/cases/{id}", m.getCase)
//		webapi.Patch(r.Admin(), "/rules", m.setRules)
//	}
package webapi

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Provider contributes a dashboard section. main collects providers and hands them to the
// dashboard; it is not a host capability. Endpoints mount under /api/m/<Name()>/.
type Provider interface {
	// Name is [a-z0-9-] and unique among providers: a module's Name.
	Name() string
	// Title is the section's navigation heading.
	Title() string
	// API registers the section's endpoints on r. Registrations after it returns are refused.
	API(r *Router)
}

// Kind is what an endpoint does, which decides the rules the dashboard applies to it.
type Kind int

const (
	// KindRead changes nothing: a GET, or a Raw GET or HEAD.
	KindRead Kind = iota
	// KindQuery is a POST that changes nothing (a search, a validation preview): CSRF-checked,
	// not audited, no forced access recheck.
	KindQuery
	// KindChange changes state (Post, Patch, Delete, an unsafe Raw): CSRF-checked, access
	// rechecked when the last check is older than 30 s, audited.
	KindChange
)

// String names the kind for logs and test failures.
func (k Kind) String() string {
	switch k {
	case KindRead:
		return "read"
	case KindQuery:
		return "query"
	case KindChange:
		return "change"
	default:
		return "unknown"
	}
}

// RawOpts are the options of a Raw endpoint.
type RawOpts struct {
	// BodyLimit is the request body's limit in bytes; 0 is the dashboard's default (64 KB).
	BodyLimit int64
	// Timeout bounds the request: its context, and the deadlines for reading the body and
	// writing the response (through http.ResponseController), so a download or an import may
	// run longer than the default. 0 is the dashboard's default (15 s for the context, the
	// server's 15 s read and 30 s write timeouts for the connection).
	Timeout time.Duration
	// Query marks an unsafe method as a KindQuery (changes nothing) instead of a KindChange.
	Query bool
}

// Endpoint is one registered route, as the dashboard mounts it.
type Endpoint struct {
	// Method is the HTTP method, upper case.
	Method string
	// Path is relative to the section ("/cases/{id}"), in http.ServeMux pattern syntax.
	Path  string
	Kind  Kind
	Admin bool // only for an Admin viewer (the guild owner or Administrator)
	// BodyLimit is the request body's limit in bytes; 0 is the dashboard's default.
	BodyLimit int64
	// Timeout bounds the request (RawOpts.Timeout); 0 is the dashboard's default.
	Timeout time.Duration
	// Serve answers the request. A typed endpoint writes nothing when it fails: it returns the
	// error, and the dashboard writes the envelope (an *Error as it is, anything else as 500).
	// A Raw endpoint writes its own response and returns nil. Serve itself checks nothing:
	// sign-in, access, admin-only, CSRF and audit are the dashboard's, around it, so only the
	// dashboard (or a test) calls it.
	Serve func(w http.ResponseWriter, r *http.Request) error
}

// Router collects a provider's endpoints. Only the dashboard creates one (through Collect); a
// registration on a zero Router is dropped.
type Router struct {
	reg   *registry
	admin bool
}

// registry is what a provider's routers share: the endpoints, the problems found, and whether
// API is still running.
type registry struct {
	mu        sync.Mutex
	open      bool
	endpoints []Endpoint
	errs      []error
}

// Admin returns a router whose routes require an Admin viewer (the guild owner or a member
// with Administrator); the dashboard answers others 403 admin_only.
func (r *Router) Admin() *Router {
	return &Router{reg: r.reg, admin: true}
}

func (r *Router) add(e Endpoint) {
	if r.reg == nil {
		return
	}
	e.Admin = r.admin
	err := checkPath(e.Path)
	r.reg.mu.Lock()
	defer r.reg.mu.Unlock()
	switch {
	case !r.reg.open:
		r.reg.errs = append(r.reg.errs, fmt.Errorf("%s %s: registered outside API", e.Method, e.Path))
	case err != nil:
		r.reg.errs = append(r.reg.errs, fmt.Errorf("%s %s: %w", e.Method, e.Path, err))
	case !slices.Contains(methods(), e.Method):
		r.reg.errs = append(r.reg.errs, fmt.Errorf("%s %s: method not one of %s", e.Method, e.Path,
			strings.Join(methods(), ", ")))
	case e.BodyLimit < 0 || e.Timeout < 0:
		r.reg.errs = append(r.reg.errs, fmt.Errorf("%s %s: negative body limit or timeout", e.Method, e.Path))
	default:
		for _, have := range r.reg.endpoints {
			if have.Method == e.Method && have.Path == e.Path {
				r.reg.errs = append(r.reg.errs, fmt.Errorf("%s %s: registered twice", e.Method, e.Path))
				return
			}
		}
		r.reg.endpoints = append(r.reg.endpoints, e)
	}
}

// methods are the methods an endpoint may have.
func methods() []string {
	return []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
	}
}

// checkPath accepts a path relative to the section: rooted, no trailing slash, no empty, "."
// or ".." segment, no query or fragment. Wildcard syntax is left to http.ServeMux, whose
// complaints the dashboard turns into errors.
func checkPath(p string) error {
	if !strings.HasPrefix(p, "/") || p == "/" {
		return errors.New("path must start with / and name something under the section")
	}
	if strings.HasSuffix(p, "/") {
		return errors.New("path must not end with /")
	}
	for seg := range strings.SplitSeq(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("path segment %q not allowed", seg)
		}
	}
	if strings.ContainsFunc(p, func(c rune) bool { return c <= ' ' || c == 0x7f || strings.ContainsRune("?#%\\", c) }) {
		return errors.New("path has a space, control character, ?, #, % or backslash")
	}
	return nil
}

// Section is a provider's registrations, collected.
type Section struct {
	Name      string
	Title     string
	Endpoints []Endpoint
	reg       *registry
}

// Err reports what was wrong with the section's registrations, including ones made on its
// router after API returned (another provider's API using a router it kept). The dashboard
// checks every section once all are collected.
func (s *Section) Err() error {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	if len(s.reg.errs) == 0 {
		return nil
	}
	return fmt.Errorf("section %q: %w", s.Name, errors.Join(s.reg.errs...))
}

// validName reports whether s is a section name: [a-z0-9-]+, as a module's.
func validName(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-'
	})
}

// Collect runs p's API and returns its section. It fails for a bad name or title, a panic in
// API, and any bad registration (Section.Err). It only collects: the endpoints it returns bypass
// sign-in and access until the dashboard mounts them behind its gate.
func Collect(p Provider) (*Section, error) {
	s := &Section{Name: p.Name(), Title: p.Title(), reg: &registry{open: true}}
	if !validName(s.Name) {
		return nil, fmt.Errorf("section name %q: want [a-z0-9-]+", s.Name)
	}
	if strings.TrimSpace(s.Title) == "" {
		return nil, fmt.Errorf("section %q: empty title", s.Name)
	}
	if err := runAPI(p, &Router{reg: s.reg}); err != nil {
		return nil, fmt.Errorf("section %q: %w", s.Name, err)
	}
	s.reg.mu.Lock()
	s.reg.open = false
	s.Endpoints = s.reg.endpoints
	s.reg.mu.Unlock()
	if err := s.Err(); err != nil {
		return nil, err
	}
	return s, nil
}

func runAPI(p Provider, r *Router) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("API panicked: %v", v)
		}
	}()
	p.API(r)
	return nil
}
