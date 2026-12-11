// Package host runs modules (ADR 0003): registration, the one disgo event listener, the
// interaction router, per-module shards, the message chain, jobs, health and shutdown. Only
// cmd/kei-kun and tests import it.
//
// The client runs disgo's events synchronously and adds the host as its only listener.
// OnEvent runs on the gateway loop, so it never blocks: it drops other guilds' events and
// hands each subscriber's handler to that module's shard with a non-blocking send. Each module
// has Shards goroutines, each with a FIFO bounded at MaxQueue/Shards; events with the same key
// (mixed, so real snowflakes spread evenly) go to the same shard and so run in gateway order,
// one at a time. A full queue drops the event for that module only. Interactions bypass the shards: each runs on its own goroutine through
// the root handler.Mux, where every Command and Interactive mount gets a middleware that sets
// its context, tracks the acknowledgement and answers errors.
//
// Lifecycle: New, Register, Chain, Commands (to sync), Start, OnEvent from disgo, Shutdown.
// Register and Chain are not safe for concurrent use and fail after Start.
package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// Config is the host's bootstrap configuration.
type Config struct {
	// GuildID is the one guild served; events from others are dropped.
	GuildID snowflake.ID
	// Intents are the gateway intents the client runs with; Register fails for an event
	// that needs another.
	Intents gateway.Intents
	// Shards is the number of goroutines per module (and for the chain); 0 means 8. A module
	// overrides it with core.Limited.
	Shards int
	// MaxQueue bounds the events waiting per module, split evenly over its shards (never more
	// shards than MaxQueue); 0 means 10 000.
	MaxQueue int
	// Inline runs each event and interaction to completion inside OnEvent, without shard or
	// interaction goroutines (jobs still run on their own). Tests only: it lets a test drive
	// the whole path step by step.
	Inline bool
}

const (
	defaultShards   = 8
	defaultMaxQueue = 10_000
	defaultTimeout  = 30 * time.Second
	// Discord shows nothing past 3 s; 2 s leaves room for the answer itself.
	autocompleteTimeout = 2 * time.Second
	replyTimeout        = 5 * time.Second
	reportTimeout       = 2 * time.Second
	// longRunning is when Health starts showing a call that is still running.
	longRunning   = 10 * time.Second
	dropWarnEvery = time.Minute
	minBackoff    = time.Second
	maxBackoff    = time.Minute
	// chainName and routerName are the host's own health rows; no module may take them.
	chainName  = "chain"
	routerName = "router"
)

// Host runs modules. Create it with New.
type Host struct {
	cfg    Config
	log    *slog.Logger
	events map[reflect.Type]eventInfo
	now    func() time.Time
	sleep  func(ctx context.Context, d time.Duration) error
	// withTimeout bounds every call the host makes; tests replace it to see the timeouts.
	withTimeout func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)

	mods     []*module
	subs     map[reflect.Type][]subscriber
	cmds     []discord.ApplicationCommandCreate
	routes   []handler.Route // mounted on mux, in order, for the route check
	groups   []group         // the command groups among routes
	mux      *handler.Mux
	chain    *chain
	running  running
	notFound atomic.Int64

	mu         sync.RWMutex // started and stopping; held while sending, so Shutdown can close queues
	started    bool
	stopping   bool
	discarding atomic.Bool
	active     atomic.Int64 // shard tasks and interactions in progress

	// base is the module context from Start: Start's context without its cancellation,
	// cancelled by Shutdown. OnEvent and the interaction router have no context of their own,
	// so the host keeps it from Start to Shutdown.
	base       context.Context //nolint:containedctx // the module context lives from Start to Shutdown
	cancelBase context.CancelFunc
	cancelJobs context.CancelFunc

	workers      sync.WaitGroup // shard goroutines
	interactions sync.WaitGroup
	jobs         sync.WaitGroup
}

// module is a registered module and what the host keeps for it.
type module struct {
	name    string
	mod     core.Module
	log     *slog.Logger
	timeout time.Duration
	shards  *shards // nil without subscriptions
	jobs    []core.Job
	c       counters
}

type subscriber struct {
	m   *module
	sub core.Subscription
}

// New returns a host for cfg; log is the host's logger, tagged per module for module records.
func New(cfg Config, log *slog.Logger) *Host {
	if cfg.Shards <= 0 {
		cfg.Shards = defaultShards
	}
	if cfg.MaxQueue <= 0 {
		cfg.MaxQueue = defaultMaxQueue
	}
	h := &Host{
		cfg:    cfg,
		log:    log,
		events: supportedEvents(),
		now:    time.Now,
		sleep:  sleepCtx,

		withTimeout: context.WithTimeout,
		subs:        make(map[reflect.Type][]subscriber),
		mux:         handler.New(),
		base:        context.Background(), // replaced by Start; no event runs before it
	}
	h.running.m = make(map[uint64]call)
	h.setupMux()
	return h
}

// Commands returns every registered slash command, to sync as guild commands.
func (h *Host) Commands() []discord.ApplicationCommandCreate {
	out := make([]discord.ApplicationCommandCreate, len(h.cmds))
	copy(out, h.cmds)
	return out
}

// Start starts the shards and jobs. Module contexts derive from ctx without its cancellation
// (values kept, signal ignored); Shutdown cancels them. It fails, starting nothing, when a
// registered Trigger has no chain, when the host already started, or after Shutdown.
//
//nolint:contextcheck // module contexts derive from ctx through WithoutCancel on purpose
func (h *Host) Start(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.stopping:
		return errors.New("start: the host was shut down")
	case h.started:
		return errors.New("start: already started")
	}
	if names := h.unchained(); len(names) > 0 {
		return fmt.Errorf("start: triggers not in a chain: %s", strings.Join(names, ", "))
	}
	h.started = true
	h.base, h.cancelBase = context.WithCancel(context.WithoutCancel(ctx))
	jobCtx, cancelJobs := context.WithCancel(h.base)
	h.cancelJobs = cancelJobs

	for _, m := range h.mods {
		m.log.InfoContext(ctx, "module registered", slog.Any("capabilities", capabilities(m.mod)))
		if m.shards != nil && !h.cfg.Inline {
			m.shards.start(h)
		}
		for _, j := range m.jobs {
			h.jobs.Go(func() { h.runJob(jobCtx, m, j) })
		}
	}
	if h.chain != nil && !h.cfg.Inline {
		h.chain.shards.start(h)
	}
	return nil
}

// OnEvent is the client's event listener. It never blocks (except with Config.Inline, where
// it runs the event): it drops events of other guilds, unsupported types and events after
// Shutdown began, and queues the rest for every subscriber and the chain.
func (h *Host) OnEvent(ev bot.Event) {
	if ic, ok := ev.(*events.InteractionCreate); ok {
		h.onInteraction(ic)
		return
	}
	t := reflect.TypeOf(ev)
	info, ok := h.events[t]
	if !ok || info.guild(ev) != h.cfg.GuildID {
		return
	}
	for _, run := range h.enqueue(ev, t, info) {
		run()
	}
}

// enqueue queues ev for its subscribers and the chain, or with Config.Inline returns the
// calls for OnEvent to run once the lock is released.
func (h *Host) enqueue(ev bot.Event, t reflect.Type, info eventInfo) []task {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if !h.started || h.stopping {
		return nil
	}
	var inline []task
	for _, s := range h.subs[t] {
		run := s.m.task(h, info.name, s.sub, ev)
		if h.cfg.Inline {
			inline = append(inline, run)
			continue
		}
		if k, ok := h.key(s, info.name, ev); ok {
			h.push(s.m.shards, &s.m.c, s.m.log, k, run)
		}
	}
	if mc, ok := ev.(*events.GuildMessageCreate); ok && h.chain != nil {
		run := h.chain.task(h, mc)
		if h.cfg.Inline {
			inline = append(inline, run)
		} else {
			h.push(h.chain.shards, &h.chain.c, h.chain.log, mc.Message.Author.ID, run)
		}
	}
	return inline
}

// key computes a subscriber's key under recover: a panicking key function drops the event
// for that module only, counted and logged as a panic.
func (h *Host) key(s subscriber, event string, ev bot.Event) (k snowflake.ID, ok bool) {
	if s.sub.Key == nil {
		return 0, true
	}
	defer func() {
		if p := recover(); p != nil {
			s.m.c.panics.Add(1)
			s.m.log.Error("key panicked", slog.String("event", event), slog.Any("panic", p),
				slog.String("stack", string(debug.Stack())))
			ok = false
		}
	}()
	return s.sub.Key(ev), true
}

// push queues t without blocking. A full queue drops the event: counted, and warned at most
// once a minute with the number dropped since the last warning. Drops not yet warned about
// are logged by the first successful push a minute after the last warning, by Health, or at
// Shutdown.
func (h *Host) push(s *shards, c *counters, log *slog.Logger, k snowflake.ID, t task) {
	if s.push(k, t) {
		if c.pending.Load() {
			flushDrops(c, log, h.now(), false)
		}
		return
	}
	if n, warn := c.drop(h.now()); warn {
		log.Warn("queue full, events dropped", slog.Int64("dropped", n))
	}
}

func flushDrops(c *counters, log *slog.Logger, now time.Time, force bool) {
	if n := c.flush(now, force); n > 0 {
		log.Warn("queue full, events dropped", slog.Int64("dropped", n))
	}
}

func capabilities(m core.Module) []string {
	var out []string
	if _, ok := m.(core.Commander); ok {
		out = append(out, "commands")
	}
	if _, ok := m.(core.Interactive); ok {
		out = append(out, "components")
	}
	if _, ok := m.(core.Listener); ok {
		out = append(out, "listener")
	}
	if _, ok := m.(core.Trigger); ok {
		out = append(out, "trigger")
	}
	if _, ok := m.(core.Worker); ok {
		out = append(out, "jobs")
	}
	if _, ok := m.(core.Reporter); ok {
		out = append(out, "health")
	}
	if _, ok := m.(core.Limited); ok {
		out = append(out, "limits")
	}
	return out
}

// unchained names registered Triggers when no chain was set.
func (h *Host) unchained() []string {
	if h.chain != nil {
		return nil
	}
	var out []string
	for _, m := range h.mods {
		if _, ok := m.mod.(core.Trigger); ok {
			out = append(out, m.name)
		}
	}
	return out
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("sleep: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}
