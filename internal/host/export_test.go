package host

import (
	"context"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// SetClock replaces the host's clock (drop warnings, Degraded, job backoff reset).
func SetClock(h *Host, now func() time.Time) { h.now = now }

// SetSleep replaces the wait between job restarts.
func SetSleep(h *Host, sleep func(ctx context.Context, d time.Duration) error) { h.sleep = sleep }

// SetWithTimeout replaces how the host bounds calls, so tests can see each timeout.
func SetWithTimeout(h *Host, f func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)) {
	h.withTimeout = f
}

// ShardOf is the shard a key goes to among n.
func ShardOf(k snowflake.ID, n int) int { return shardOf(k, n) }

// SleepCtx is the default wait between job restarts.
func SleepCtx(ctx context.Context, d time.Duration) error { return sleepCtx(ctx, d) }
