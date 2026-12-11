package host_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/events"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/host"
)

// stepSpec scripts one chain step: its verdict, an error, or a panic.
type stepSpec struct {
	name    string
	verdict core.Verdict
	err     error
	panics  bool
}

func TestChain(t *testing.T) {
	t.Parallel()
	errStep := errors.New("step failed")
	tests := []struct {
		name  string
		steps []stepSpec
		// ran is each step that ran, with the Claimed it saw.
		ran        []string
		errors     map[string]int64
		panics     map[string]int64
		lateClaims int
	}{
		{
			name:  "claim is seen by later steps",
			steps: []stepSpec{{name: "a", verdict: core.Pass}, {name: "b", verdict: core.Claim}, {name: "c"}},
			ran:   []string{"a:", "b:", "c:b"},
		},
		{
			name:  "drop stops the chain",
			steps: []stepSpec{{name: "a", verdict: core.Drop}, {name: "b"}},
			ran:   []string{"a:"},
		},
		{
			name:       "first claim wins, a later one is logged",
			steps:      []stepSpec{{name: "a", verdict: core.Claim}, {name: "b", verdict: core.Claim}, {name: "c"}},
			ran:        []string{"a:", "b:a", "c:a"},
			lateClaims: 1,
		},
		{
			name:   "error keeps a claim",
			steps:  []stepSpec{{name: "a", verdict: core.Claim, err: errStep}, {name: "b"}},
			ran:    []string{"a:", "b:a"},
			errors: map[string]int64{"a": 1},
		},
		{
			name:   "error keeps a drop",
			steps:  []stepSpec{{name: "a", verdict: core.Drop, err: errStep}, {name: "b"}},
			ran:    []string{"a:"},
			errors: map[string]int64{"a": 1},
		},
		{
			name:   "panic passes",
			steps:  []stepSpec{{name: "a", verdict: core.Drop, panics: true}, {name: "b"}},
			ran:    []string{"a:", "b:"},
			panics: map[string]int64{"a": 1},
		},
		{
			// A detection in shadow mode returns Pass: later steps run as if nothing was found.
			name:  "shadow pass",
			steps: []stepSpec{{name: "spam", verdict: core.Pass}, {name: "tags", verdict: core.Claim}, {name: "levels"}},
			ran:   []string{"spam:", "tags:", "levels:tags"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, logs, _ := newHost(t, host.Config{Inline: true})
			var ran []string
			var mods []core.Module
			var steps []core.Trigger
			for _, s := range tt.steps {
				m := &trigger{name: s.name, on: func(_ context.Context, m *core.Message) (core.Verdict, error) {
					ran = append(ran, s.name+":"+m.Claimed)
					if s.panics {
						panic("step panic") //nolint:forbidigo // the panic under test
					}
					return s.verdict, s.err
				}}
				mods = append(mods, m)
				steps = append(steps, m)
			}
			mustRegister(t, h, mods...)
			if err := h.Chain(steps...); err != nil {
				t.Fatalf("Chain: %v", err)
			}
			start(t, h)
			h.OnEvent(msg(1, 1, 1))

			if !slices.Equal(ran, tt.ran) {
				t.Errorf("ran %v, want %v", ran, tt.ran)
			}
			for _, s := range tt.steps {
				st := healthOf(t, h, s.name).Host
				if st.Errors != tt.errors[s.name] || st.Panics != tt.panics[s.name] {
					t.Errorf("%s: %d errors, %d panics; want %d, %d", s.name, st.Errors, st.Panics,
						tt.errors[s.name], tt.panics[s.name])
				}
			}
			if got := len(logs.find(slogWarn, "late claim ignored")); got != tt.lateClaims {
				t.Errorf("%d late claim warnings, want %d", got, tt.lateClaims)
			}
		})
	}
}

func TestChainStepTimeoutIsItsModules(t *testing.T) {
	t.Parallel()
	h, _, clk := newHost(t, host.Config{Inline: true})
	ts := recordTimeouts(h, clk)
	pass := func(context.Context, *core.Message) (core.Verdict, error) { return core.Pass, nil }
	long := &trigger{name: "long", timeout: time.Hour, on: pass}
	short := &trigger{name: "short", on: pass}
	mustRegister(t, h, long, short)
	if err := h.Chain(long, short); err != nil {
		t.Fatalf("Chain: %v", err)
	}
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	list := ts.list()
	got := make([]time.Duration, 0, len(list))
	for _, x := range list {
		got = append(got, x.d)
	}
	if fmt.Sprint(got) != fmt.Sprint([]time.Duration{time.Hour, 30 * time.Second}) {
		t.Errorf("step timeouts %v, want [1h 30s]: each step its module's", got)
	}
}

func TestChainObserversSeeDroppedMessages(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	var mu sync.Mutex
	var seen []string
	note := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, s)
	}
	spam := &trigger{name: "spam", on: func(context.Context, *core.Message) (core.Verdict, error) {
		note("spam")
		return core.Drop, nil
	}}
	after := &trigger{name: "after", on: func(context.Context, *core.Message) (core.Verdict, error) {
		note("after")
		return core.Pass, nil
	}}
	cache := onMessages("cache", func(context.Context, *events.GuildMessageCreate) error {
		note("cache")
		return nil
	})
	mustRegister(t, h, spam, after, cache)
	if err := h.Chain(spam, after); err != nil {
		t.Fatalf("Chain: %v", err)
	}
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	shutdown(t, h)
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"cache", "spam"}) {
		t.Errorf("seen %v, want the observer and the dropping step only", seen)
	}
}

func TestChainQueueFull(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{Shards: 1, MaxQueue: 1})
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	step := &trigger{name: "slow", on: func(context.Context, *core.Message) (core.Verdict, error) {
		started <- struct{}{}
		<-release
		return core.Pass, nil
	}}
	mustRegister(t, h, step)
	if err := h.Chain(step); err != nil {
		t.Fatalf("Chain: %v", err)
	}
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	wait(t, started, "the first message")
	for id := range 3 {
		h.OnEvent(msg(snowflakeID(id+2), 1, 1)) // one queues, two drop
	}
	row := healthOf(t, h, "chain")
	if row.Host.Dropped != 2 || row.Host.Queued != 1 || row.Health.State != core.StateDegraded {
		t.Errorf("chain row = %+v, want 2 dropped, 1 queued, Degraded", row)
	}
	if got := healthOf(t, h, "slow").Host.Dropped; got != 0 {
		t.Errorf("slow dropped %d, want chain drops counted under chain", got)
	}
	close(release)
	shutdown(t, h)
	if got := healthOf(t, h, "slow").Host.Handled; got != 2 {
		t.Errorf("slow handled %d, want 2", got)
	}
}

func TestStartFailsWithoutChain(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	mustRegister(t, h, &trigger{name: "lonely", on: func(context.Context, *core.Message) (core.Verdict, error) {
		return core.Pass, nil
	}})
	if err := h.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "lonely") {
		t.Errorf("Start = %v, want an error naming the trigger", err)
	}
}

func TestChainOwnsClaimed(t *testing.T) {
	t.Parallel()
	h, logs, _ := newHost(t, host.Config{Inline: true})
	var seen []string
	meddler := &trigger{name: "meddler", on: func(_ context.Context, m *core.Message) (core.Verdict, error) {
		m.Claimed = "forged" // ignored: only a verdict claims
		return core.Verdict(42), nil
	}}
	after := &trigger{name: "after", on: func(_ context.Context, m *core.Message) (core.Verdict, error) {
		seen = append(seen, m.Claimed)
		return core.Pass, nil
	}}
	mustRegister(t, h, meddler, after)
	if err := h.Chain(meddler, after); err != nil {
		t.Fatalf("Chain: %v", err)
	}
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	h.OnEvent(msg(2, 1, 1))
	if !slices.Equal(seen, []string{"", ""}) {
		t.Errorf("later step saw Claimed %q, want it reset to \"\"", seen)
	}
	if n := len(logs.find(slogWarn, "unknown verdict treated as pass")); n != 2 {
		t.Errorf("%d unknown verdict warnings, want 2", n)
	}
	if got := healthOf(t, h, "chain").Host.Handled; got != 2 {
		t.Errorf("chain handled %d, want 2 messages", got)
	}
}
