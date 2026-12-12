package healthcheck

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/gateway"

	"github.com/hazptr/kei-kun/internal/core"
)

type fakeHealth struct {
	rows  []core.ModuleHealth
	calls atomic.Int32
}

func (f *fakeHealth) Health(context.Context) []core.ModuleHealth {
	f.calls.Add(1)
	return f.rows
}

type fakeGateway gateway.Status

func (g fakeGateway) Status() gateway.Status { return gateway.Status(g) }

func t0() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) }

func TestCheck(t *testing.T) {
	t.Parallel()
	down := []core.ModuleHealth{
		{Module: "logpost", Health: core.Health{State: core.StateDegraded, Detail: "dropping posts"}},
		{Module: "modlog", Health: core.Health{State: core.StateDown, Detail: "cache unreadable"}},
	}
	tests := []struct {
		name    string
		gateway gateway.Status
		rows    []core.ModuleHealth
		age     time.Duration // between the write and the check
		want    string        // "" = healthy, else a substring of the error
	}{
		{name: "ready", gateway: gateway.StatusReady},
		{name: "degraded counts as healthy", gateway: gateway.StatusReady, rows: down[:1]},
		{name: "report at the age limit", gateway: gateway.StatusReady, age: MaxAge},
		{name: "report from the future", gateway: gateway.StatusReady, age: -2 * time.Second, want: "dated 2s in the future"},
		{name: "stale report", gateway: gateway.StatusReady, age: MaxAge + time.Second, want: "1m1s old"},
		{name: "gateway resuming", gateway: gateway.StatusResuming, want: "gateway: Resuming"},
		{name: "gateway disconnected", gateway: gateway.StatusDisconnected, want: "gateway: Disconnected"},
		{name: "module down", gateway: gateway.StatusReady, rows: down, want: "down: modlog: cache unreadable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "health.json")
			m := New(path, &fakeHealth{rows: tt.rows}, fakeGateway(tt.gateway), t0, slog.New(slog.DiscardHandler))
			if err := m.write(t.Context()); err != nil {
				t.Fatal(err)
			}
			err := Check(path, t0().Add(tt.age))
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("Check = %v, want healthy", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("Check = %v, want an error with %q", err, tt.want)
			}
		})
	}
}

func TestCheckBadFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	garbage := filepath.Join(dir, "garbage.json")
	if err := os.WriteFile(garbage, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(dir, "missing.json"): "no health report (starting or stopped)",
		garbage:                            "decode health report",
		dir:                                "read health report",
	} {
		if err := Check(path, t0()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Check(%s) = %v, want an error with %q", filepath.Base(path), err, want)
		}
	}
}

// TestJobRemovesReport: the job writes at once, and removes the report when it stops, so a
// stopping bot reads as unhealthy.
func TestJobRemovesReport(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "health.json")
	h := &fakeHealth{}
	m := New(path, h, fakeGateway(gateway.StatusReady), t0, slog.New(slog.DiscardHandler))
	jobs := m.Jobs()
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // the job still writes once before it looks at ctx
	if err := jobs[0].Run(ctx); err != nil {
		t.Fatalf("job: %v", err)
	}
	if n := h.calls.Load(); n != 1 {
		t.Errorf("health read %d times, want one write", n)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("report still there after the job stopped (stat: %v)", err)
	}
}

// TestJobSurvivesWriteFailure: a report that can't be written is logged, never fails the job.
func TestJobSurvivesWriteFailure(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "missing-dir", "health.json")
	m := New(path, &fakeHealth{}, fakeGateway(gateway.StatusReady), t0, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := m.Jobs()[0].Run(ctx); err != nil {
		t.Errorf("job = %v, want nil", err)
	}
}

func TestClear(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "health.json")
	if err := Clear(path); err != nil {
		t.Errorf("Clear without a report: %v", err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Clear(path); err != nil {
		t.Errorf("Clear: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("report still there (stat: %v)", err)
	}
}
