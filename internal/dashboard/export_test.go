package dashboard

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/hazptr/kei-kun/internal/webapi"
)

// SetGate replaces the access gate (until sign-in exists, every /api route is refused), so
// tests reach the routes behind it. Call it before serving.
func SetGate(d *Dashboard, g func(r *http.Request, k webapi.Kind) (webapi.Viewer, *webapi.Error)) {
	d.gate = g
}

// Handler is the server's handler, middleware included.
func Handler(d *Dashboard) http.Handler { return d.handler }

// WaitState waits until the serve job has an address (serving) or an error (not serving), or
// ctx ends.
func WaitState(ctx context.Context, d *Dashboard) (net.Addr, error) {
	for {
		d.mu.Lock()
		addr, err, changed := d.addr, d.lastErr, d.changed
		d.mu.Unlock()
		if addr != nil || err != nil {
			return addr, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}

// Sections are the mounted sections' names, in order.
func Sections(d *Dashboard) []string {
	out := make([]string, 0, len(d.sections))
	for _, s := range d.sections {
		out = append(out, s.Name)
	}
	return out
}

// SetShutdownTimeout replaces the 5 s requests in flight get at shutdown. Call it before
// serving.
func SetShutdownTimeout(d *Dashboard, t time.Duration) { d.shutdownTimeout = t }

// Server is the http.Server the serve job builds on ctx.
func Server(ctx context.Context, d *Dashboard) *http.Server { return d.newServer(ctx) }
