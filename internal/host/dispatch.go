package host

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// task is one queued call; it reads the module context from the host when it runs.
type task func()

// shards is one owner's shard goroutines, each with a bounded FIFO.
type shards struct {
	queues []chan task
	rr     atomic.Uint64
	c      *counters
}

// newShards makes n shards sharing maxQueue: never more shards than maxQueue, so the total
// stays within it.
func newShards(n, maxQueue int, c *counters) *shards {
	n = max(1, min(n, maxQueue))
	s := &shards{queues: make([]chan task, n), c: c}
	for i := range s.queues {
		s.queues[i] = make(chan task, maxQueue/n)
	}
	return s
}

// shardOf maps a key to one of n shards. Snowflakes can't be used as they are: their low bits
// are a per-process increment, nearly always 0 or 1, so k % n would crowd a couple of shards.
// The splitmix64 finaliser spreads every bit of the key over the result.
func shardOf(k snowflake.ID, n int) int {
	x := uint64(k)
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return int(x % uint64(n)) //nolint:gosec // the remainder is below n, an int
}

// push queues t on k's shard without blocking. A zero key goes round-robin, to the next shard
// with room. It reports whether t was queued.
func (s *shards) push(k snowflake.ID, t task) bool {
	n := len(s.queues)
	if k != 0 {
		return offer(s.queues[shardOf(k, n)], t)
	}
	start := int(s.rr.Add(1) % uint64(n)) //nolint:gosec // the remainder is below n, an int
	for i := range n {
		if offer(s.queues[(start+i)%n], t) {
			return true
		}
	}
	return false
}

func offer(q chan task, t task) bool {
	select {
	case q <- t:
		return true
	default:
		return false
	}
}

// start runs one goroutine per shard until its queue is closed and empty. Once the host
// discards, what a shard still receives is counted, not run.
func (s *shards) start(h *Host) {
	for _, q := range s.queues {
		h.workers.Go(func() {
			for t := range q {
				if h.discarding.Load() {
					s.c.discarded.Add(1)
					continue
				}
				h.active.Add(1)
				t()
				h.active.Add(-1)
			}
		})
	}
}

func (s *shards) close() {
	if s == nil {
		return
	}
	for _, q := range s.queues {
		close(q)
	}
}

// discard empties the closed queues, counting what it throws away.
func (s *shards) discard() {
	if s == nil {
		return
	}
	for _, q := range s.queues {
		for range q {
			s.c.discarded.Add(1)
		}
	}
}

func (s *shards) queued() int64 {
	if s == nil {
		return 0
	}
	var n int64
	for _, q := range s.queues {
		n += int64(len(q))
	}
	return n
}

// counters is what the host measures for a module or the chain.
type counters struct {
	handled, errors, panics, dropped, discarded, restarts atomic.Int64
	// pending is set while some drops haven't been warned about; it keeps the lock off the
	// gateway loop's fast path.
	pending atomic.Bool

	mu       sync.Mutex
	lastDrop time.Time
	warnedAt time.Time
	unwarned int64
}

// drop counts a dropped event. It reports whether to warn now, and the drops since the last
// warning: the first drop warns, then at most one warning a minute.
func (c *counters) drop(now time.Time) (int64, bool) {
	c.dropped.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastDrop = now
	c.unwarned++
	if !c.warnedAt.IsZero() && now.Sub(c.warnedAt) < dropWarnEvery {
		c.pending.Store(true)
		return 0, false
	}
	return c.take(now), true
}

// flush returns the drops not warned about yet, once a minute has passed since the last
// warning (at once with force), and 0 otherwise.
func (c *counters) flush(now time.Time, force bool) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unwarned == 0 || (!force && now.Sub(c.warnedAt) < dropWarnEvery) {
		return 0
	}
	return c.take(now)
}

func (c *counters) take(now time.Time) int64 {
	n := c.unwarned
	c.unwarned = 0
	c.warnedAt = now
	c.pending.Store(false)
	return n
}

// dropping reports whether an event was dropped in the last minute.
func (c *counters) dropping(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.lastDrop.IsZero() && now.Sub(c.lastDrop) < dropWarnEvery
}

func (c *counters) stats(queued int64) core.HostStats {
	return core.HostStats{
		Handled:     c.handled.Load(),
		Errors:      c.errors.Load(),
		Panics:      c.panics.Load(),
		Queued:      queued,
		Dropped:     c.dropped.Load(),
		Discarded:   c.discarded.Load(),
		JobRestarts: c.restarts.Load(),
	}
}

// call is one call in progress.
type call struct {
	module string
	what   string
	since  time.Time
	job    bool // runs for the process lifetime; never "long-running"
}

// running tracks the calls in progress, for the shutdown error and Health.
type running struct {
	mu   sync.Mutex
	next uint64
	m    map[uint64]call
}

// add records c and returns the function that ends it.
func (r *running) add(c call) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next++
	id := r.next
	r.m[id] = c
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.m, id)
	}
}

func (r *running) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.m))
	for _, c := range r.m {
		out = append(out, c.module+" ("+c.what+")")
	}
	slices.Sort(out)
	return out
}

// long returns, per module, its oldest call (jobs aside) running for longRunning or more.
func (r *running) long(now time.Time) map[string]call {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]call)
	for _, c := range r.m {
		if c.job || now.Sub(c.since) < longRunning {
			continue
		}
		if old, ok := out[c.module]; !ok || c.since.Before(old.since) {
			out[c.module] = c
		}
	}
	return out
}

// kind is what a call is, for its log messages.
type kind int

const (
	kindHandler kind = iota
	kindStep
	kindJob
	kindInteraction
)

// run runs fn under recover and counts a failure under m: an error or a panic, each logged
// once with the module and what was running. It reports whether fn failed.
func (h *Host) run(ctx context.Context, m *module, k kind, what string, fn func(ctx context.Context) error) (failed bool) {
	defer func() {
		if p := recover(); p != nil {
			m.c.panics.Add(1)
			logPanic(ctx, m.log, k, slog.String("event", what), slog.Any("panic", p),
				slog.String("stack", string(debug.Stack())))
			failed = true
		}
	}()
	if err := fn(ctx); err != nil {
		m.c.errors.Add(1)
		logFailure(ctx, m.log, k, slog.String("event", what), slog.Any("err", err))
		return true
	}
	return false
}

func logFailure(ctx context.Context, log *slog.Logger, k kind, attrs ...slog.Attr) {
	switch k {
	case kindStep:
		log.LogAttrs(ctx, slog.LevelError, "chain step failed", attrs...)
	case kindJob:
		log.LogAttrs(ctx, slog.LevelError, "job failed", attrs...)
	case kindInteraction:
		log.LogAttrs(ctx, slog.LevelError, "interaction failed", attrs...)
	default:
		log.LogAttrs(ctx, slog.LevelError, "handler failed", attrs...)
	}
}

func logPanic(ctx context.Context, log *slog.Logger, k kind, attrs ...slog.Attr) {
	switch k {
	case kindStep:
		log.LogAttrs(ctx, slog.LevelError, "chain step panicked", attrs...)
	case kindJob:
		log.LogAttrs(ctx, slog.LevelError, "job panicked", attrs...)
	case kindInteraction:
		log.LogAttrs(ctx, slog.LevelError, "interaction panicked", attrs...)
	default:
		log.LogAttrs(ctx, slog.LevelError, "handler panicked", attrs...)
	}
}

// task returns the queued call of sub for ev. Its timeout starts when it runs, so time spent
// queued costs none.
func (m *module) task(h *Host, event string, sub core.Subscription, ev bot.Event) task {
	return func() {
		ctx, cancel := h.withTimeout(h.base, m.timeout)
		defer cancel()
		defer h.running.add(call{module: m.name, what: event, since: h.now()})()
		h.run(ctx, m, kindHandler, event, func(ctx context.Context) error { return sub.Handle(ctx, ev) })
		m.c.handled.Add(1)
	}
}

// chain runs the message chain's steps in order for each message, sharded by author.
type chain struct {
	steps  []step
	shards *shards
	c      counters
	log    *slog.Logger
}

type step struct {
	m *module
	t core.Trigger
}

const chainEvent = "GuildMessageCreate chain step"

// task returns the chain's run for one message. The host owns Message.Claimed: it is reset
// before each step, so a step can't change it except by its verdict.
func (c *chain) task(h *Host, ev *events.GuildMessageCreate) task {
	return func() {
		defer c.c.handled.Add(1)
		msg := &core.Message{Event: ev}
		claimed := ""
		for _, s := range c.steps {
			msg.Claimed = claimed
			switch v := h.step(s, msg); v {
			case core.Pass:
			case core.Drop:
				return
			case core.Claim:
				if claimed == "" {
					claimed = s.m.name
					continue
				}
				s.m.log.Warn("late claim ignored", slog.String("claimed_by", claimed),
					slog.Uint64("message", uint64(ev.MessageID)))
			default:
				s.m.log.Warn("unknown verdict treated as pass", slog.Int("verdict", int(v)),
					slog.Uint64("message", uint64(ev.MessageID)))
			}
		}
	}
}

// step runs one step with its module's timeout. A panic counts as Pass; an error keeps the
// step's verdict.
func (h *Host) step(s step, msg *core.Message) core.Verdict {
	ctx, cancel := h.withTimeout(h.base, s.m.timeout)
	defer cancel()
	defer h.running.add(call{module: s.m.name, what: chainEvent, since: h.now()})()
	v := core.Pass
	h.run(ctx, s.m, kindStep, chainEvent, func(ctx context.Context) error {
		var err error
		v, err = s.t.OnMessage(ctx, msg)
		if err != nil {
			return fmt.Errorf("on message: %w", err)
		}
		return nil
	})
	s.m.c.handled.Add(1)
	return v
}

// runJob runs j until ctx ends, restarting it after an error or panic with backoff from 1 s
// doubling to 1 min; a run that lasted at least a minute starts the backoff over. A nil
// return before ctx ends means the job is done; an error once ctx ended is the stop.
func (h *Host) runJob(ctx context.Context, m *module, j core.Job) {
	what := "job " + j.Name
	defer h.running.add(call{module: m.name, what: what, since: h.now(), job: true})()
	backoff := minBackoff
	for {
		started := h.now()
		failed := h.run(ctx, m, kindJob, what, func(ctx context.Context) error {
			if err := j.Run(ctx); err != nil && ctx.Err() == nil {
				return fmt.Errorf("run: %w", err)
			}
			return nil
		})
		if ctx.Err() != nil {
			return
		}
		if !failed {
			m.log.InfoContext(ctx, "job done", slog.String("job", j.Name))
			return
		}
		m.c.restarts.Add(1)
		if h.now().Sub(started) >= maxBackoff {
			backoff = minBackoff
		}
		m.log.WarnContext(ctx, "job restarting", slog.String("job", j.Name), slog.Duration("backoff", backoff))
		if h.sleep(ctx, backoff) != nil {
			return
		}
		backoff = min(2*backoff, maxBackoff)
	}
}
