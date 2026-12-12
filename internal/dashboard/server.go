package dashboard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// http.Server limits (ADR 0006 §11) and the shutdown budget (§13).
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 15 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 60 * time.Second
	maxHeaderBytes    = 16 << 10
	shutdownTimeout   = 5 * time.Second
)

// newServer is the http.Server of the serve job on ctx: the limits of ADR 0006 §11, its error
// log bridged to slog, and request contexts that keep ctx's values but not its cancellation.
func (d *Dashboard) newServer(ctx context.Context) *http.Server {
	return &http.Server{
		Handler:           d.handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(d.log.Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
}

// serve is the serve job: listen, serve until ctx ends, then shut down within
// shutdownTimeout and close what is left. Request contexts derive from ctx without its
// cancellation, so requests in flight finish within that budget. A listen or serve failure is
// returned, and the host restarts the job with its backoff.
func (d *Dashboard) serve(ctx context.Context) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", d.cfg.Listen)
	if err != nil {
		d.setServing(nil, err)
		return fmt.Errorf("listen: %w", err)
	}
	srv := d.newServer(ctx)
	d.setServing(ln.Addr(), nil)
	d.log.InfoContext(ctx, "serving", slog.String("addr", ln.Addr().String()), slog.String("base_url", d.cfg.BaseURL))
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }() // ends when srv is shut down or closed below; waited for
	select {
	case err := <-done:
		d.setServing(nil, err)
		if closeErr := srv.Close(); closeErr != nil { // connections Serve accepted before failing
			d.log.WarnContext(ctx, "close server", slog.Any("err", closeErr))
		}
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		d.log.WarnContext(ctx, "requests still running at shutdown; closing them", slog.Any("err", err))
		if err := srv.Close(); err != nil {
			d.log.WarnContext(ctx, "close server", slog.Any("err", err))
		}
	}
	if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
		d.log.WarnContext(ctx, "serve", slog.Any("err", err))
	}
	d.setServing(nil, nil)
	return nil
}
