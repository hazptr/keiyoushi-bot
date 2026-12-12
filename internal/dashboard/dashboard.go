// Package dashboard is the staff dashboard's server (ADR 0006): a module whose job serves
// HTTP from the bot's process, with the security headers, host check, request log, timeouts
// and body limits of every response, the built single-page app from a directory, and the JSON
// API under /api, where each section a webapi.Provider contributes is mounted behind the
// access gate. It is an Editor: it imports shared packages only, and only cmd/kei-kun imports
// it.
//
// Health is OK or Degraded, never Down: the dashboard never takes the bot's health (or the
// container's probe) down, and moderation never depends on it.
package dashboard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/webapi"
)

// Deps are what the dashboard uses from the rest of the process.
type Deps struct {
	Log *slog.Logger     // required
	Now func() time.Time // nil: time.Now
}

// Dashboard is the dashboard module. Create it with New.
type Dashboard struct {
	cfg  Config
	log  *slog.Logger
	now  func() time.Time
	gate gate
	// shutdownTimeout is what requests in flight get once the job ends; tests shorten it.
	shutdownTimeout time.Duration
	handler         http.Handler
	sections        []*webapi.Section

	mu      sync.Mutex
	addr    net.Addr // while serving
	lastErr error    // why it isn't serving, if it failed
	changed chan struct{}
}

var (
	_ core.Worker   = (*Dashboard)(nil)
	_ core.Reporter = (*Dashboard)(nil)
)

// New returns the dashboard for cfg (which must be on), with the providers' sections in
// navigation order. It fails, never panics, for a bad or repeated section name, a malformed or
// repeated path, two handlers for one method and path, a registration outside a provider's
// API, or a pattern http.ServeMux refuses or finds in conflict.
func New(cfg Config, deps Deps, providers ...webapi.Provider) (*Dashboard, error) {
	if !cfg.On() {
		return nil, errors.New("no base URL")
	}
	if deps.Log == nil {
		return nil, errors.New("no logger")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	d := &Dashboard{
		cfg:             cfg,
		log:             deps.Log.With(slog.String("module", "dashboard")),
		now:             deps.Now,
		gate:            signedOut,
		shutdownTimeout: shutdownTimeout,
		changed:         make(chan struct{}),
	}
	api, secs, err := d.mountAPI(providers)
	if err != nil {
		return nil, err
	}
	mux, err := d.routes(api)
	if err != nil {
		return nil, fmt.Errorf("routes: %w", err)
	}
	d.sections = secs
	d.handler = d.middleware(mux)
	return d, nil
}

// Name implements core.Module.
func (d *Dashboard) Name() string { return "dashboard" }

// Jobs implements core.Worker: serve.
func (d *Dashboard) Jobs() []core.Job {
	return []core.Job{{Name: "serve", Run: d.serve}}
}

// Health implements core.Reporter: Degraded while not serving (with the listen error) or
// while the web directory isn't built; never Down.
func (d *Dashboard) Health(context.Context) core.Health {
	d.mu.Lock()
	addr, lastErr := d.addr, d.lastErr
	d.mu.Unlock()
	var problems []string
	listen := d.cfg.Listen
	switch {
	case addr != nil:
		listen = addr.String()
	case lastErr != nil:
		problems = append(problems, "not serving: "+lastErr.Error())
	default:
		problems = append(problems, "not serving")
	}
	if root, ok := d.openWeb(); ok {
		_ = root.Close() // read-only
	} else {
		problems = append(problems, "not built: "+d.cfg.WebDir+" has no "+indexFile)
	}
	h := core.Health{Fields: []core.Field{
		{Name: "Listen", Value: listen},
		{Name: "Web directory", Value: d.cfg.WebDir},
	}}
	if len(problems) > 0 {
		h.State = core.StateDegraded
		h.Detail = strings.Join(problems, "; ")
	}
	return h
}

// setServing records the serving state and wakes whoever waits for a change.
func (d *Dashboard) setServing(addr net.Addr, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addr, d.lastErr = addr, err
	close(d.changed)
	d.changed = make(chan struct{})
}
