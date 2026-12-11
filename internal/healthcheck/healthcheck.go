// Package healthcheck lets the container runtime probe the bot without a shell or a network
// port: a job writes the gateway's state and the modules that are down to a file every
// Interval, and `kei-kun healthcheck` reads it with Check.
package healthcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/disgoorg/disgo/gateway"

	"github.com/hazptr/kei-kun/internal/core"
)

const (
	// Interval is how often the report is written.
	Interval = 15 * time.Second
	// MaxAge is how old a report may be before the bot counts as hung: four missed writes.
	MaxAge = 4 * Interval
)

// Report is what the file holds.
type Report struct {
	// At is when it was written.
	At time.Time `json:"at"`
	// Gateway is the gateway's state; healthy only when "Ready".
	Gateway string `json:"gateway"`
	// Down lists the health rows in StateDown, as "module: detail".
	Down []string `json:"down,omitempty"`
}

// healthReader is the host's health report (host.Host).
type healthReader interface {
	Health(ctx context.Context) []core.ModuleHealth
}

// gatewayStatus is the gateway's connection state (the client's gateway).
type gatewayStatus interface {
	Status() gateway.Status
}

// Module writes the report as its job.
type Module struct {
	path    string
	health  healthReader
	gateway gatewayStatus
	now     func() time.Time
	log     *slog.Logger
}

var _ core.Worker = (*Module)(nil)

// New returns the module writing to path.
func New(path string, h healthReader, gw gatewayStatus, now func() time.Time, log *slog.Logger) *Module {
	return &Module{path: path, health: h, gateway: gw, now: now, log: log.With(slog.String("module", "healthcheck"))}
}

// Name implements core.Module.
func (m *Module) Name() string { return "healthcheck" }

// Jobs implements core.Worker: write the report every Interval, and remove it when the job
// ends, so a stopping bot reads as unhealthy. The report never stops the bot: a failed write
// is logged and the report goes stale, which the probe reads as unhealthy.
func (m *Module) Jobs() []core.Job {
	every := core.Every("report", func() time.Duration { return Interval }, func(ctx context.Context) error {
		if err := m.write(ctx); err != nil {
			m.log.WarnContext(ctx, "write health report", slog.Any("err", err))
		}
		return nil
	})
	return []core.Job{{Name: every.Name, Run: func(ctx context.Context) error {
		_ = every.Run(ctx) // fn never fails, so Run returns nil when ctx ends
		if err := Clear(m.path); err != nil {
			m.log.WarnContext(ctx, "remove health report", slog.Any("err", err))
		}
		return nil
	}}}
}

// write replaces the report in one rename, so Check never reads half a file.
func (m *Module) write(ctx context.Context) error {
	r := Report{At: m.now(), Gateway: m.gateway.Status().String()}
	for _, row := range m.health.Health(ctx) {
		if row.Health.State == core.StateDown {
			r.Down = append(r.Down, row.Module+": "+row.Health.Detail)
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encode health report: %w", err)
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("write health report: %w", err)
	}
	if err := os.Rename(tmp, m.path); err != nil {
		return fmt.Errorf("write health report: %w", err)
	}
	return nil
}

// Clear removes the report at path, if there is one. The bot calls it at start, so a report
// left by the previous run doesn't count while this one connects.
func Clear(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove health report: %w", err)
	}
	return nil
}

// Check reads the report at path and returns nil if the bot is healthy at now: the report is
// at most MaxAge old, the gateway is ready and no module is down. The error says why not.
func Check(path string, now time.Time) error {
	b, err := os.ReadFile(filepath.Clean(path))
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("no health report yet (starting, or stopped)")
	}
	if err != nil {
		return fmt.Errorf("read health report: %w", err)
	}
	var r Report
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("decode health report: %w", err)
	}
	switch age := now.Sub(r.At); {
	case age < 0:
		// Written by the same clock: a report from the future is a clock step or a stray file.
		return fmt.Errorf("health report is dated %s in the future", (-age).Round(time.Second))
	case age > MaxAge:
		return fmt.Errorf("health report is %s old (hung?)", age.Round(time.Second))
	case r.Gateway != gateway.StatusReady.String():
		return fmt.Errorf("gateway %s", r.Gateway)
	case len(r.Down) > 0:
		return fmt.Errorf("down: %s", strings.Join(r.Down, "; "))
	}
	return nil
}
