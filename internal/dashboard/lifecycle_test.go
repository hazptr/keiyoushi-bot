package dashboard_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/dashboard"
	"github.com/hazptr/kei-kun/internal/host"
	"github.com/hazptr/kei-kun/internal/webapi"
)

// startHost runs d on a real host (Inline) and waits until its serve job listens or fails.
func startHost(tb testing.TB, d *dashboard.Dashboard) (*host.Host, net.Addr, error) {
	tb.Helper()
	h := host.New(host.Config{Inline: true}, slog.New(slog.DiscardHandler))
	if err := h.Register(d); err != nil {
		tb.Fatal(err)
	}
	if err := h.Start(tb.Context()); err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(tb.Context(), 10*time.Second)
	defer cancel()
	addr, err := dashboard.WaitState(ctx, d)
	if ctx.Err() != nil {
		tb.Fatal("serve job neither listened nor failed")
	}
	return h, addr, err
}

func get(ctx context.Context, c *http.Client, url string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return 0, "", err
	}
	req.Host = testHost
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

// TestServeAndShutdown: after Start the dashboard serves over TCP. Shutdown stops taking
// connections at once, while a slow request in flight finishes, its context untouched by the
// job's cancellation.
func TestServeAndShutdown(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	ctxErr := make(chan error, 1)
	slow := provider{name: "slow", title: "Slow", api: func(r *webapi.Router) {
		webapi.Get(r, "/wait", func(r *http.Request) (string, error) {
			close(entered)
			<-release
			ctxErr <- r.Context().Err()
			return "done", nil
		})
	}}
	d, _ := newDashboard(t, options{}, slow)
	dashboard.SetGate(d, allow(webapi.Viewer{Name: "ann"}))
	h, addr, err := startHost(t, d)
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + addr.String()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

	if status, body, err := get(t.Context(), client, base+"/"); err != nil || status != 200 || !strings.Contains(body, "<!doctype html>") {
		t.Fatalf("GET /: %d %q %v", status, body, err)
	}
	if row := healthRow(t, h); row.Health.State != core.StateOK || fieldValue(row.Health, "Listen") != addr.String() {
		t.Errorf("health while serving: %+v", row.Health)
	}

	inFlight := make(chan result, 1)
	go func() { inFlight <- getResult(t.Context(), client, base+"/api/m/slow/wait") }()
	<-entered
	stopped := make(chan error, 1)
	go func() { stopped <- shutdownHost(t, h) }()
	waitRefused(t, addr.String())
	close(release) // only now: the request outlives the job's cancellation

	if err := <-ctxErr; err != nil {
		t.Errorf("request context ended with the job: %v", err)
	}
	if r := <-inFlight; r.err != nil || r.status != 200 || r.body != `"done"` {
		t.Errorf("request in flight: %+v", r)
	}
	if err := <-stopped; err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

// TestShutdownBudget: a request that outlives the shutdown budget is cut off (its connection
// closed, its context ended) and the job still ends.
func TestShutdownBudget(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	ctxErr := make(chan error, 1)
	stuck := provider{name: "stuck", title: "Stuck", api: func(r *webapi.Router) {
		webapi.Raw(r, http.MethodGet, "/wait", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			close(entered)
			<-r.Context().Done()
			ctxErr <- r.Context().Err()
		}), webapi.RawOpts{Timeout: time.Hour})
	}}
	d, _ := newDashboard(t, options{}, stuck)
	dashboard.SetGate(d, allow(webapi.Viewer{Name: "ann"}))
	dashboard.SetShutdownTimeout(d, 50*time.Millisecond)
	h, addr, err := startHost(t, d)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	inFlight := make(chan result, 1)
	go func() { inFlight <- getResult(t.Context(), client, "http://"+addr.String()+"/api/m/stuck/wait") }()
	<-entered
	if err := shutdownHost(t, h); err != nil {
		t.Errorf("shutdown: %v", err)
	}
	if r := <-inFlight; r.err == nil {
		t.Errorf("request past the budget answered: %+v", r)
	}
	if err := <-ctxErr; !errors.Is(err, context.Canceled) {
		t.Errorf("handler context: %v", err)
	}
}

type result struct {
	status int
	body   string
	err    error
}

func getResult(ctx context.Context, c *http.Client, url string) result {
	status, body, err := get(context.WithoutCancel(ctx), c, url)
	return result{status, body, err}
}

func shutdownHost(tb testing.TB, h *host.Host) error {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(tb.Context()), 10*time.Second)
	defer cancel()
	return h.Shutdown(ctx)
}

// waitRefused dials addr until it refuses a connection, closing each one it accepts (so none
// lingers as a new connection Shutdown waits for).
func waitRefused(tb testing.TB, addr string) {
	tb.Helper()
	ctx, cancel := context.WithTimeout(tb.Context(), 10*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err != nil {
			return
		}
		_ = c.Close()
	}
	tb.Fatal("still accepting connections")
}

// TestPortInUse: a port that can't be bound leaves the dashboard Degraded, never Down, while
// the rest of the host runs; the container probe only fails on Down rows.
func TestPortInUse(t *testing.T) {
	t.Parallel()
	taken, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	d, _ := newDashboard(t, options{listen: taken.Addr().String()})
	h, addr, err := startHost(t, d)
	if err == nil {
		t.Fatalf("listening on %v, a taken port", addr)
	}
	for _, row := range h.Health(t.Context()) {
		if row.Health.State == core.StateDown {
			t.Errorf("down row %s: %+v", row.Module, row.Health)
		}
	}
	row := healthRow(t, h)
	if row.Health.State != core.StateDegraded || !strings.Contains(row.Health.Detail, "not serving: ") ||
		!strings.Contains(row.Health.Detail, "address already in use") {
		t.Errorf("health %+v", row.Health)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := h.Shutdown(ctx); err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

// TestConcurrentRequests runs under -race: many clients over the static and API paths.
func TestConcurrentRequests(t *testing.T) {
	t.Parallel()
	d, _ := newDashboard(t, options{}, things())
	dashboard.SetGate(d, allow(webapi.Viewer{Name: "ann"}))
	h, addr, err := startHost(t, d)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{}
	var wg sync.WaitGroup
	for i := range 32 {
		path := []string{"/", "/assets/app-3f9a1c.js", "/api/m/things/things/1", "/api/m/things/broken", "/api/nope"}[i%5]
		wg.Go(func() {
			if _, _, err := get(t.Context(), client, "http://"+addr.String()+path); err != nil {
				t.Error(err)
			}
			_ = d.Health(t.Context())
		})
	}
	wg.Wait()
	// A connection dialled but never used counts as busy for 5 s at shutdown; close them.
	client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := h.Shutdown(ctx); err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

func healthRow(tb testing.TB, h *host.Host) core.ModuleHealth {
	tb.Helper()
	for _, row := range h.Health(tb.Context()) {
		if row.Module == "dashboard" {
			return row
		}
	}
	tb.Fatal("no dashboard row")
	return core.ModuleHealth{}
}

func fieldValue(h core.Health, name string) string {
	for _, f := range h.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}
