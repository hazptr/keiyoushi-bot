package host_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/host"
)

func TestSameKeyInOrder(t *testing.T) {
	t.Parallel()
	const n = 1000
	h, _, _ := newHost(t, host.Config{Shards: 4, MaxQueue: 4 * 2 * n})
	var (
		mu  sync.Mutex
		got = map[snowflake.ID][]snowflake.ID{}
		all sync.WaitGroup
	)
	mustRegister(t, h, onMessages("order", func(_ context.Context, e *events.GuildMessageCreate) error {
		mu.Lock()
		defer mu.Unlock()
		got[e.ChannelID] = append(got[e.ChannelID], e.MessageID)
		all.Done()
		return nil
	}))
	start(t, h)

	all.Add(2 * n)
	for i := range snowflake.ID(n) {
		h.OnEvent(msg(1000+i, 10, 1))
		h.OnEvent(msg(5000+i, 11, 1))
	}
	all.Wait()
	shutdown(t, h)

	for ch, first := range map[snowflake.ID]snowflake.ID{10: 1000, 11: 5000} {
		ids := got[ch]
		if len(ids) != n {
			t.Fatalf("channel %d: %d events, want %d", ch, len(ids), n)
		}
		for i, id := range ids {
			if id != first+snowflake.ID(i) {
				t.Fatalf("channel %d: event %d is %d, want %d", ch, i, id, first+snowflake.ID(i))
			}
		}
	}
}

func TestDifferentKeysRunInParallel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		key    func(*events.GuildMessageCreate) snowflake.ID
		ch1    snowflake.ID
		ch2    snowflake.ID
		shards int
	}{
		{name: "keys on different shards", key: func(e *events.GuildMessageCreate) snowflake.ID { return e.ChannelID }, ch1: keysOnShards(2)[0], ch2: keysOnShards(2)[1], shards: 2},
		// A nil key spreads events round-robin.
		{name: "nil key", key: nil, ch1: 2, ch2: 2, shards: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := newHost(t, host.Config{Shards: tt.shards})
			second := make(chan struct{})
			done := make(chan struct{}, 2)
			mustRegister(t, h, &listener{name: "par", listen: func(s *core.Subscriptions) {
				core.On(s, tt.key, func(_ context.Context, e *events.GuildMessageCreate) error {
					if e.MessageID == 1 {
						// Returns only once the second event ran: impossible if they were serial.
						select {
						case <-second:
						case <-time.After(10 * time.Second):
							t.Error("the second event never ran while the first was running")
						}
					} else {
						close(second)
					}
					done <- struct{}{}
					return nil
				})
			}})
			start(t, h)
			h.OnEvent(msg(1, tt.ch1, 1))
			h.OnEvent(msg(2, tt.ch2, 1))
			wait(t, done, "first handler")
			wait(t, done, "second handler")
			shutdown(t, h)
		})
	}
}

func TestShardsBoundConcurrency(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{Shards: 8})
	var cur, peak atomic.Int32
	started := make(chan struct{}, 6)
	release := make(chan struct{})
	mustRegister(t, h, onMessagesLimited("cap", core.Limits{Shards: 3}, func(context.Context, *events.GuildMessageCreate) error {
		n := cur.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		started <- struct{}{}
		<-release
		cur.Add(-1)
		return nil
	}))
	start(t, h)

	keys := keysOnShards(3)
	for i := range 6 {
		h.OnEvent(msg(snowflakeID(i+1), keys[i%3], 1)) // two events per shard
	}
	for range 3 {
		wait(t, started, "a shard to start")
	}
	if got := cur.Load(); got != 3 {
		t.Errorf("running = %d with every shard busy, want 3", got)
	}
	close(release)
	shutdown(t, h)
	if got := peak.Load(); got != 3 {
		t.Errorf("peak concurrency = %d, want 3 (the module's Shards)", got)
	}
}

func TestQueueFullDropsForThatModuleOnly(t *testing.T) {
	t.Parallel()
	h, logs, clk := newHost(t, host.Config{Shards: 1, MaxQueue: 2})
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	slowHandled := make(chan snowflake.ID, 10)
	fastHandled := make(chan snowflake.ID, 10)
	mustRegister(t, h,
		onMessages("slow", func(_ context.Context, e *events.GuildMessageCreate) error {
			if e.MessageID == 1 {
				started <- struct{}{}
				<-release
			}
			slowHandled <- e.MessageID
			return nil
		}),
		onMessages("fast", func(_ context.Context, e *events.GuildMessageCreate) error {
			fastHandled <- e.MessageID
			return nil
		}))
	start(t, h)

	send := func(id snowflake.ID) {
		h.OnEvent(msg(id, 5, 1)) // returns although slow's only shard is blocked
		wait(t, fastHandled, "fast module")
	}
	send(1)
	wait(t, started, "slow module's first event")
	for id := range snowflake.ID(5) {
		send(id + 2) // 2 and 3 queue, 4 to 6 drop
	}

	slow := healthOf(t, h, "slow")
	if slow.Host.Dropped != 3 || slow.Host.Queued != 2 || slow.Health.State != core.StateDegraded || slow.Health.Detail == "" {
		t.Errorf("slow = %+v, want 3 dropped, 2 queued, Degraded with a detail", slow)
	}
	if fast := healthOf(t, h, "fast"); fast.Host.Dropped != 0 || fast.Health.State != core.StateOK {
		t.Errorf("fast = %+v, want no drops, OK", fast)
	}
	warns := logs.find(slogWarn, "queue full, events dropped")
	if len(warns) != 1 || warns[0].attrs["dropped"] != "1" || warns[0].attrs["module"] != "slow" {
		t.Fatalf("warnings = %+v, want one for the first drop", warns)
	}

	clk.Advance(time.Minute)
	send(7) // drops; a minute since the last warning: warn with the 2 unwarned + this one
	warns = logs.find(slogWarn, "queue full, events dropped")
	if len(warns) != 2 || warns[1].attrs["dropped"] != "3" {
		t.Errorf("warnings = %+v, want a second one counting 3", warns)
	}

	clk.Advance(time.Minute)
	if got := healthOf(t, h, "slow").Health.State; got != core.StateOK {
		t.Errorf("state a minute after the last drop = %v, want ok", got)
	}
	close(release)
	shutdown(t, h)
	got := make([]snowflake.ID, 0, 3)
	for range 3 {
		got = append(got, <-slowHandled)
	}
	if !slices.Equal(got, []snowflake.ID{1, 2, 3}) {
		t.Errorf("slow handled %v, want [1 2 3]", got)
	}
}

func TestOnEventReturnsWhileEveryShardIsBlocked(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{Shards: 2, MaxQueue: 4})
	started := make(chan struct{}, 6) // 2 blocked, then the 4 queued
	release := make(chan struct{})
	mustRegister(t, h, onMessages("stuck", func(context.Context, *events.GuildMessageCreate) error {
		started <- struct{}{}
		<-release
		return nil
	}))
	start(t, h)
	keys := keysOnShards(2)
	h.OnEvent(msg(1, keys[0], 1))
	h.OnEvent(msg(2, keys[1], 1))
	wait(t, started, "shard 0")
	wait(t, started, "shard 1")
	for id := range snowflake.ID(1000) {
		h.OnEvent(msg(id+10, id, 1))
	}
	if got := healthOf(t, h, "stuck").Host; got.Queued != 4 || got.Dropped != 996 {
		t.Errorf("stats = %+v, want 4 queued and 996 dropped", got)
	}
	close(release)
	shutdown(t, h)
}

func TestTimeoutStartsAtPickup(t *testing.T) {
	t.Parallel()
	h, _, clk := newHost(t, host.Config{Shards: 1})
	ts := recordTimeouts(h, clk)
	started := make(chan struct{})
	release := make(chan struct{})
	second := make(chan struct{})
	mustRegister(t, h, onMessagesLimited("timed", core.Limits{Timeout: time.Hour},
		func(_ context.Context, e *events.GuildMessageCreate) error {
			if e.MessageID == 1 {
				close(started)
				<-release
				return nil
			}
			close(second)
			return nil
		}))
	start(t, h)

	queued := clk.Now()
	h.OnEvent(msg(1, 1, 1))
	<-started
	h.OnEvent(msg(2, 1, 1))  // queued behind 1
	clk.Advance(time.Minute) // time spent in the queue
	close(release)
	wait(t, second, "the second event")
	shutdown(t, h)

	got := ts.list()
	want := []timeout{{at: queued, d: time.Hour}, {at: queued.Add(time.Minute), d: time.Hour}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("timeouts %v, want %v: each starts when its shard picks the event up", got, want)
	}
}

func TestPanicIsIsolated(t *testing.T) {
	t.Parallel()
	h, logs, _ := newHost(t, host.Config{})
	var mu sync.Mutex
	var gotA, gotB []snowflake.ID
	mustRegister(t, h,
		onMessages("a", func(_ context.Context, e *events.GuildMessageCreate) error {
			if e.MessageID == 1 {
				panic("boom") //nolint:forbidigo // the panic under test
			}
			mu.Lock()
			defer mu.Unlock()
			gotA = append(gotA, e.MessageID)
			return nil
		}),
		onMessages("b", func(_ context.Context, e *events.GuildMessageCreate) error {
			mu.Lock()
			defer mu.Unlock()
			gotB = append(gotB, e.MessageID)
			return nil
		}))
	start(t, h)
	h.OnEvent(msg(1, 7, 1))
	h.OnEvent(msg(2, 7, 1)) // same key, after the panic
	shutdown(t, h)

	if !slices.Equal(gotA, []snowflake.ID{2}) || !slices.Equal(gotB, []snowflake.ID{1, 2}) {
		t.Errorf("a got %v, b got %v; want [2] and [1 2]", gotA, gotB)
	}
	if a := healthOf(t, h, "a").Host; a.Panics != 1 || a.Handled != 2 || a.Errors != 0 {
		t.Errorf("a stats = %+v, want 1 panic of 2 handled", a)
	}
	recs := logs.find(slogError, "handler panicked")
	if len(recs) != 1 || recs[0].attrs["module"] != "a" || recs[0].attrs["event"] != "GuildMessageCreate" ||
		recs[0].attrs["panic"] != "boom" || recs[0].attrs["stack"] == "" {
		t.Errorf("panic logs = %+v, want one with module, event, panic and stack", recs)
	}
}

func TestHandlerErrorLoggedOnce(t *testing.T) {
	t.Parallel()
	h, logs, _ := newHost(t, host.Config{})
	mustRegister(t, h, onMessages("failing", func(context.Context, *events.GuildMessageCreate) error {
		return errors.New("store down")
	}))
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	shutdown(t, h)

	recs := logs.find(slogError, "handler failed")
	if len(recs) != 1 || recs[0].attrs["module"] != "failing" || recs[0].attrs["event"] != "GuildMessageCreate" ||
		recs[0].attrs["err"] != "store down" {
		t.Errorf("error logs = %+v, want one with module, event and err", recs)
	}
	if got := healthOf(t, h, "failing").Host; got.Errors != 1 || got.Handled != 1 {
		t.Errorf("stats = %+v, want 1 error of 1 handled", got)
	}
}

func TestKeyPanicDropsForThatModule(t *testing.T) {
	t.Parallel()
	h, logs, _ := newHost(t, host.Config{})
	handled := make(chan snowflake.ID, 1)
	mustRegister(t, h,
		&listener{name: "bad", listen: func(s *core.Subscriptions) {
			core.On(s, func(*events.GuildMessageCreate) snowflake.ID {
				panic("key") //nolint:forbidigo // the panic under test
			}, func(context.Context, *events.GuildMessageCreate) error {
				t.Error("handler ran for an event whose key panicked")
				return nil
			})
		}},
		onMessages("good", func(_ context.Context, e *events.GuildMessageCreate) error {
			handled <- e.MessageID
			return nil
		}))
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	if got := wait(t, handled, "the other module"); got != 1 {
		t.Errorf("good handled %d, want 1", got)
	}
	shutdown(t, h) // the lock was released: Shutdown doesn't hang
	if got := healthOf(t, h, "bad").Host.Panics; got != 1 {
		t.Errorf("bad panics = %d, want 1", got)
	}
	if n := len(logs.find(slogError, "key panicked")); n != 1 {
		t.Errorf("%d key panic logs, want 1", n)
	}
}

func TestStartErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		before func(h *host.Host)
		want   string
	}{
		{name: "after Shutdown", before: func(h *host.Host) { shutdown(t, h) }, want: "shut down"},
		{name: "twice", before: func(h *host.Host) { start(t, h) }, want: "already started"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := newHost(t, host.Config{})
			ran := make(chan struct{}, 2)
			mustRegister(t, h, &worker{name: "w", jobs: []core.Job{{Name: "j", Run: func(context.Context) error {
				ran <- struct{}{}
				return nil
			}}}})
			tt.before(h)
			if err := h.Start(t.Context()); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Start = %v, want an error containing %q", err, tt.want)
			}
			shutdown(t, h)
			if n := len(ran); n > 1 {
				t.Errorf("job ran %d times, want the failed Start to start nothing", n)
			}
		})
	}
}

func TestOnEventFilters(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{Inline: true})
	var got []snowflake.ID
	mustRegister(t, h, onMessages("filter", func(_ context.Context, e *events.GuildMessageCreate) error {
		got = append(got, e.MessageID)
		return nil
	}))
	h.OnEvent(msg(1, 1, 1)) // before Start: ignored
	start(t, h)
	other := msg(2, 1, 1)
	other.GuildID = 99
	h.OnEvent(other)                                                                             // other guild
	h.OnEvent(&events.GuildMessageUpdate{GenericGuildMessage: msg(3, 1, 1).GenericGuildMessage}) // nobody subscribed
	h.OnEvent(msg(4, 1, 1))
	if !slices.Equal(got, []snowflake.ID{4}) { // Inline: handled before OnEvent returned
		t.Errorf("handled %v, want [4]", got)
	}
	shutdown(t, h)
	h.OnEvent(msg(5, 1, 1)) // after Shutdown: ignored
	if !slices.Equal(got, []snowflake.ID{4}) {
		t.Errorf("handled %v after Shutdown, want [4]", got)
	}
}

func TestShardsSpreadRealSnowflakes(t *testing.T) {
	t.Parallel()
	const n, perShard = 8, 100
	counts := make([]int, n)
	for i := range n * perShard {
		// Discord's layout: milliseconds since 2015 << 22 | worker << 17 | process << 12 |
		// increment. Real IDs nearly always have increment 0 or 1, so k % n crowds two shards.
		ts := uint64(300_000_000_000 + i*7919)
		id := snowflake.ID(ts<<22 | 1<<17 | uint64(i%2)<<12 | uint64(i%3/2))
		counts[host.ShardOf(id, n)]++
	}
	for s, c := range counts {
		if c < perShard*6/10 || c > perShard*14/10 {
			t.Errorf("shard %d got %d of %d keys, want about %d: %v", s, c, n*perShard, perShard, counts)
		}
	}
}

func TestZeroKeyTriesTheNextShard(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{Shards: 2, MaxQueue: 2})
	blocked := make(chan struct{})
	release := make(chan struct{})
	done := make(chan snowflake.ID, 5)
	mustRegister(t, h, &listener{name: "rr", listen: func(s *core.Subscriptions) {
		core.On(s, nil, func(_ context.Context, e *events.GuildMessageCreate) error {
			if e.MessageID == 1 {
				close(blocked)
				<-release
			}
			done <- e.MessageID
			return nil
		})
	}})
	start(t, h)
	h.OnEvent(msg(1, 1, 1)) // round-robin: shard 1, blocked
	<-blocked
	h.OnEvent(msg(2, 1, 1)) // shard 0, runs
	wait(t, done, "event 2")
	h.OnEvent(msg(3, 1, 1)) // shard 1's queue, now full
	h.OnEvent(msg(4, 1, 1)) // shard 0, runs
	wait(t, done, "event 4")
	h.OnEvent(msg(5, 1, 1)) // round-robin points at full shard 1: goes to shard 0
	wait(t, done, "event 5")
	if got := healthOf(t, h, "rr").Host.Dropped; got != 0 {
		t.Errorf("dropped %d, want 0 while a shard had room", got)
	}
	close(release)
	shutdown(t, h)
}

func TestQueueNeverExceedsMaxQueue(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{Shards: 8, MaxQueue: 3})
	started := make(chan struct{}, 6)
	release := make(chan struct{})
	mustRegister(t, h, &listener{name: "small", listen: func(s *core.Subscriptions) {
		core.On(s, nil, func(context.Context, *events.GuildMessageCreate) error {
			started <- struct{}{}
			<-release
			return nil
		})
	}})
	start(t, h)
	for id := range snowflake.ID(3) {
		h.OnEvent(msg(id+1, 1, 1))
	}
	for range 3 {
		wait(t, started, "the three shards") // MaxQueue 3 allows 3 shards, not 8
	}
	for id := range snowflake.ID(17) {
		h.OnEvent(msg(id+4, 1, 1))
	}
	if got := healthOf(t, h, "small").Host; got.Queued != 3 || got.Dropped != 14 {
		t.Errorf("stats = %+v, want 3 queued (MaxQueue) and 14 dropped", got)
	}
	close(release)
	shutdown(t, h)
}

func TestPendingDropsAreLogged(t *testing.T) {
	t.Parallel()
	type env struct {
		h       *host.Host
		clk     *clock
		release chan struct{}
		handled chan snowflake.ID
	}
	tests := []struct {
		name  string
		flush func(t *testing.T, e env)
	}{
		{name: "next successful push a minute later", flush: func(t *testing.T, e env) {
			t.Helper()
			close(e.release)
			wait(t, e.handled, "event 1")
			wait(t, e.handled, "event 2") // the queue is empty again
			e.clk.Advance(time.Minute)
			e.h.OnEvent(msg(10, 1, 1))
		}},
		{name: "health a minute later", flush: func(t *testing.T, e env) {
			t.Helper()
			e.clk.Advance(time.Minute)
			healthOf(t, e.h, "pend")
			close(e.release)
		}},
		{name: "shutdown", flush: func(t *testing.T, e env) {
			t.Helper()
			close(e.release)
			shutdown(t, e.h)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, logs, clk := newHost(t, host.Config{Shards: 1, MaxQueue: 1})
			e := env{h: h, clk: clk, release: make(chan struct{}), handled: make(chan snowflake.ID, 10)}
			started := make(chan struct{})
			mustRegister(t, h, onMessages("pend", func(_ context.Context, ev *events.GuildMessageCreate) error {
				if ev.MessageID == 1 {
					close(started)
					<-e.release
				}
				e.handled <- ev.MessageID
				return nil
			}))
			start(t, h)
			h.OnEvent(msg(1, 1, 1))
			<-started
			for id := range snowflake.ID(4) {
				h.OnEvent(msg(id+2, 1, 1)) // 2 queues; 3, 4 and 5 drop: one warning, two pending
			}
			tt.flush(t, e)
			warns := logs.find(slogWarn, "queue full, events dropped")
			if len(warns) != 2 || warns[0].attrs["dropped"] != "1" || warns[1].attrs["dropped"] != "2" {
				t.Errorf("warnings = %+v, want 1 then the 2 pending", warns)
			}
			shutdown(t, h)
		})
	}
}
