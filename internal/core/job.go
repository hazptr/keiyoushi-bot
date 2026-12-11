package core

import (
	"context"
	"time"
)

// Job is a background job a Worker runs for the process lifetime.
type Job struct {
	// Name is unique within the module; it names the job in logs and shutdown errors.
	Name string
	// Run works until ctx ends. An error or panic earlier restarts it with backoff (1 s
	// doubling to 1 min); nil earlier means done.
	Run func(ctx context.Context) error
}

// Every runs fn now, then waits interval() between runs. interval is read before each wait,
// so a changed setting applies from the next run; one of at most zero counts as a second. An
// error from fn ends Run with that error, and the host restarts it with backoff.
func Every(name string, interval func() time.Duration,
	fn func(ctx context.Context) error,
) Job {
	return Job{Name: name, Run: func(ctx context.Context) error {
		for {
			if err := fn(ctx); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return nil
			default:
			}
			d := interval()
			if d <= 0 {
				d = time.Second
			}
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil
			case <-t.C:
			}
		}
	}}
}
