package host_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/host"
)

func TestJobRestarts(t *testing.T) {
	t.Parallel()
	errRun := errors.New("run failed")
	tests := []struct {
		name string
		// fail is how run i (from 0) ends before the last; the last returns nil.
		fail     func(i int) error
		runs     int
		lasts    time.Duration // how long each run takes on the fake clock
		want     []time.Duration
		restarts int64
	}{
		{
			name: "errors back off, doubling to a minute",
			fail: func(int) error { return errRun },
			runs: 9,
			want: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
				32 * time.Second, time.Minute, time.Minute,
			},
			restarts: 8,
		},
		{
			name:     "panics back off too",
			fail:     func(int) error { panic("job panic") }, //nolint:forbidigo // the panic under test
			runs:     3,
			want:     []time.Duration{time.Second, 2 * time.Second},
			restarts: 2,
		},
		{
			name:     "a long run starts the backoff over",
			fail:     func(int) error { return errRun },
			runs:     4,
			lasts:    time.Minute,
			want:     []time.Duration{time.Second, time.Second, time.Second},
			restarts: 3,
		},
		{
			name: "nil before the end is done",
			fail: func(int) error { return nil },
			runs: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, logs, clk := newHost(t, host.Config{})
			var mu sync.Mutex
			var slept []time.Duration
			host.SetSleep(h, func(_ context.Context, d time.Duration) error {
				mu.Lock()
				defer mu.Unlock()
				slept = append(slept, d)
				return nil
			})
			done := logs.logged("job done")
			runs := 0
			mustRegister(t, h, &worker{name: "w", jobs: []core.Job{{Name: "j", Run: func(context.Context) error {
				runs++
				clk.Advance(tt.lasts)
				if runs == tt.runs {
					return nil
				}
				return tt.fail(runs)
			}}}})
			start(t, h)
			wait(t, done, "the job to finish")
			shutdown(t, h)

			if fmt.Sprint(slept) != fmt.Sprint(tt.want) {
				t.Errorf("backoff %v, want %v", slept, tt.want)
			}
			if got := healthOf(t, h, "w").Host.JobRestarts; got != tt.restarts {
				t.Errorf("%d restarts, want %d", got, tt.restarts)
			}
			if n := len(logs.find(slogInfo, "job done")); n != 1 {
				t.Errorf("%d job done logs, want 1", n)
			}
		})
	}
}

func TestJobStopsWithContext(t *testing.T) {
	t.Parallel()
	h, logs, _ := newHost(t, host.Config{})
	running := make(chan struct{})
	mustRegister(t, h, &worker{name: "w", jobs: []core.Job{{Name: "j", Run: func(ctx context.Context) error {
		close(running)
		<-ctx.Done()
		return ctx.Err() // an error after ctx ended is not a failure to restart
	}}}})
	start(t, h)
	<-running
	shutdown(t, h)
	if got := healthOf(t, h, "w").Host.JobRestarts; got != 0 {
		t.Errorf("%d restarts, want 0", got)
	}
	if n := len(logs.find(slogWarn, "job restarting")) + len(logs.find(slogError, "job failed")); n != 0 {
		t.Errorf("%d restart or error logs, want 0", n)
	}
	if got := healthOf(t, h, "w").Host.Errors; got != 0 {
		t.Errorf("%d errors, want 0", got)
	}
}

func TestSleepCtx(t *testing.T) {
	t.Parallel()
	if err := host.SleepCtx(t.Context(), 0); err != nil {
		t.Errorf("zero sleep = %v, want nil", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := host.SleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleep on an ended context = %v, want Canceled", err)
	}
}
