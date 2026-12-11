package host_test

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/host"
)

const allIntents = gateway.IntentGuilds | gateway.IntentGuildMessages | gateway.IntentGuildMembers |
	gateway.IntentGuildModeration | gateway.IntentMessageContent

// record is one captured log record with its attributes flattened (logger attributes too).
type record struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

// logs captures every record of a logger and its derived loggers.
type logs struct {
	mu      sync.Mutex
	all     []record
	waiters map[string]chan struct{}
}

// logged returns a channel closed once a record with message msg has been logged.
func (l *logs) logged(msg string) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	ch := make(chan struct{})
	for _, r := range l.all {
		if r.msg == msg {
			close(ch)
			return ch
		}
	}
	if l.waiters == nil {
		l.waiters = map[string]chan struct{}{}
	}
	l.waiters[msg] = ch
	return ch
}

func (l *logs) find(level slog.Level, msg string) []record {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []record
	for _, r := range l.all {
		if r.level == level && r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

type logHandler struct {
	l     *logs
	attrs []slog.Attr
}

func (h logHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h logHandler) Handle(_ context.Context, r slog.Record) error {
	rec := record{level: r.Level, msg: r.Message, attrs: map[string]string{}}
	for _, a := range h.attrs {
		rec.attrs[a.Key] = a.Value.String()
	}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.String()
		return true
	})
	h.l.mu.Lock()
	defer h.l.mu.Unlock()
	h.l.all = append(h.l.all, rec)
	if ch, ok := h.l.waiters[rec.msg]; ok {
		close(ch)
		delete(h.l.waiters, rec.msg)
	}
	return nil
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return logHandler{l: h.l, attrs: append(append([]slog.Attr{}, h.attrs...), attrs...)}
}

func (h logHandler) WithGroup(string) slog.Handler { return h }

// clock is a fake clock for drop warnings and backoff resets.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// timeout is one call bound by the host: when (on the fake clock) and for how long.
type timeout struct {
	at time.Time
	d  time.Duration
}

// timeouts records every timeout the host sets; the contexts are real.
type timeouts struct {
	mu  sync.Mutex
	all []timeout
}

func (ts *timeouts) list() []timeout {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return append([]timeout(nil), ts.all...)
}

func recordTimeouts(h *host.Host, clk *clock) *timeouts {
	ts := &timeouts{}
	host.SetWithTimeout(h, func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		ts.mu.Lock()
		ts.all = append(ts.all, timeout{at: clk.Now(), d: d})
		ts.mu.Unlock()
		return context.WithTimeout(ctx, d)
	})
	return ts
}

// newHost returns a host for the test guild with every intent, its captured logs and fake
// clock, shut down at the end of the test.
func newHost(tb testing.TB, cfg host.Config) (*host.Host, *logs, *clock) {
	tb.Helper()
	cfg.GuildID = discordtest.GuildID
	if cfg.Intents == 0 {
		cfg.Intents = allIntents
	}
	l := &logs{}
	h := host.New(cfg, slog.New(logHandler{l: l}))
	c := newClock()
	host.SetClock(h, c.Now)
	tb.Cleanup(func() {
		// A safety net for a failed test that left a call blocked; passing tests shut down
		// themselves or have nothing running.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = h.Shutdown(ctx) // a failed test may leave calls stuck; its own failure is the report
	})
	return h, l, c
}

func start(tb testing.TB, h *host.Host) {
	tb.Helper()
	if err := h.Start(tb.Context()); err != nil {
		tb.Fatalf("Start: %v", err)
	}
}

func shutdown(tb testing.TB, h *host.Host) {
	tb.Helper()
	if err := h.Shutdown(tb.Context()); err != nil {
		tb.Fatalf("Shutdown: %v", err)
	}
}

// wait receives from ch, failing the test if nothing arrives in 10 s (a deadlock).
func wait[T any](tb testing.TB, ch <-chan T, what string) T {
	tb.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		tb.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func healthOf(tb testing.TB, h *host.Host, name string) core.ModuleHealth {
	tb.Helper()
	for _, mh := range h.Health(tb.Context()) {
		if mh.Module == name {
			return mh
		}
	}
	tb.Fatalf("no health row %q", name)
	return core.ModuleHealth{}
}

// msg is a guild message in channel ch by author, with ID id.
func msg(id, ch, author snowflake.ID) *events.GuildMessageCreate {
	return discordtest.GuildMessage(nil, // the host never reaches the client
		discord.Message{
			ID: id, ChannelID: ch, Author: discord.User{ID: author}, Content: fmt.Sprint("message ", id),
		})
}

// Test modules: one type per capability set, since the host finds capabilities by type
// assertion.

type named struct{ name string }

func (m named) Name() string { return m.name }

type listener struct {
	name   string
	listen func(s *core.Subscriptions)
}

func (m *listener) Name() string                 { return m.name }
func (m *listener) Listen(s *core.Subscriptions) { m.listen(s) }

// limitedListener is a listener with limits.
type limitedListener struct {
	*listener
	lim core.Limits
}

func (m *limitedListener) Limits() core.Limits { return m.lim }

// onMessages is a listener of GuildMessageCreate keyed by channel.
func onMessages(name string, h func(ctx context.Context, e *events.GuildMessageCreate) error) *listener {
	return &listener{name: name, listen: func(s *core.Subscriptions) {
		core.On(s, func(e *events.GuildMessageCreate) snowflake.ID { return e.ChannelID }, h)
	}}
}

// onMessagesLimited is onMessages with limits.
func onMessagesLimited(name string, lim core.Limits,
	h func(ctx context.Context, e *events.GuildMessageCreate) error,
) *limitedListener {
	return &limitedListener{listener: onMessages(name, h), lim: lim}
}

type trigger struct {
	name    string
	timeout time.Duration
	on      func(ctx context.Context, m *core.Message) (core.Verdict, error)
}

func (m *trigger) Name() string { return m.name }

func (m *trigger) Limits() core.Limits { return core.Limits{Timeout: m.timeout} }

func (m *trigger) OnMessage(ctx context.Context, msg *core.Message) (core.Verdict, error) {
	return m.on(ctx, msg)
}

type commander struct {
	name       string
	cmds       []core.Command
	components func(r handler.Router)
	timeout    time.Duration
}

func (m *commander) Name() string                { return m.name }
func (m *commander) Commands() []core.Command    { return m.cmds }
func (m *commander) Components(r handler.Router) { m.components(r) }
func (m *commander) Limits() core.Limits         { return core.Limits{Timeout: m.timeout} }

type commandsOnly struct {
	name string
	cmds []core.Command
}

func (m *commandsOnly) Name() string             { return m.name }
func (m *commandsOnly) Commands() []core.Command { return m.cmds }

type worker struct {
	name string
	jobs []core.Job
}

func (m *worker) Name() string     { return m.name }
func (m *worker) Jobs() []core.Job { return m.jobs }

type reporter struct {
	name   string
	health func() core.Health
}

func (m *reporter) Name() string                       { return m.name }
func (m *reporter) Health(context.Context) core.Health { return m.health() }

// mustRegister registers mods, failing the test on an error.
func mustRegister(tb testing.TB, h *host.Host, mods ...core.Module) {
	tb.Helper()
	if err := h.Register(mods...); err != nil {
		tb.Fatalf("Register: %v", err)
	}
}

const (
	slogWarn  = slog.LevelWarn
	slogError = slog.LevelError
	slogInfo  = slog.LevelInfo
)

func snowflakeID(n int) snowflake.ID { return snowflake.ID(n) }

// keysOnShards returns a key for each of n shards, in shard order.
func keysOnShards(n int) []snowflake.ID {
	out := make([]snowflake.ID, n)
	for k, found := snowflake.ID(1), 0; found < n; k++ {
		if s := host.ShardOf(k, n); out[s] == 0 {
			out[s] = k
			found++
		}
	}
	return out
}
