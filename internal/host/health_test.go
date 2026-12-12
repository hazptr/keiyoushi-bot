package host_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/disgoorg/disgo/events"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/host"
)

func TestHealth(t *testing.T) {
	t.Parallel()
	h, _, clk := newHost(t, host.Config{})
	ts := recordTimeouts(h, clk)
	report := core.Health{State: core.StateDegraded, Detail: "slow database", Fields: []core.Field{{Name: "rows", Value: "12"}}}
	mustRegister(t, h,
		&reporter{name: "rep", health: func() core.Health { return report }},
		named{"plain"},
		&reporter{name: "broken", health: func() core.Health {
			panic("no health") //nolint:forbidigo // the panic under test
		}})
	start(t, h)

	got := h.Health(t.Context())
	if len(got) != 4 {
		t.Fatalf("%d rows, want 4 (no chain row without a chain)", len(got))
	}
	if got[0].Module != "rep" || got[0].Health.Detail != "slow database" || got[0].Health.State != core.StateDegraded ||
		len(got[0].Health.Fields) != 1 {
		t.Errorf("rep = %+v, want its own report", got[0])
	}
	if got[1].Module != "plain" || got[1].Health.State != core.StateOK {
		t.Errorf("plain = %+v, want OK", got[1])
	}
	if got[2].Module != "broken" || got[2].Health.State != core.StateDown {
		t.Errorf("broken = %+v, want Down", got[2])
	}
	if got[3].Module != "router" || fmt.Sprint(got[3].Health.Fields) != "[{Not found 0}]" {
		t.Errorf("router = %+v, want a not found count", got[3])
	}
	if fmt.Sprint(ts.list()) != fmt.Sprint([]timeout{{at: clk.Now(), d: 2 * time.Second}, {at: clk.Now(), d: 2 * time.Second}}) {
		t.Errorf("report timeouts %v, want 2 s for each Reporter", ts.list())
	}
}

func TestHealthShowsLongRunningCalls(t *testing.T) {
	t.Parallel()
	h, _, clk := newHost(t, host.Config{})
	started := make(chan struct{})
	release := make(chan struct{})
	mustRegister(t, h, onMessages("slow", func(context.Context, *events.GuildMessageCreate) error {
		close(started)
		<-release
		return nil
	}))
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	<-started

	clk.Advance(9 * time.Second)
	if f := healthOf(t, h, "slow").Health.Fields; len(f) != 0 {
		t.Errorf("fields after 9 s = %v, want none yet", f)
	}
	clk.Advance(6 * time.Second)
	if f := healthOf(t, h, "slow").Health.Fields; fmt.Sprint(f) != "[{Running GuildMessageCreate for 15 s}]" {
		t.Errorf("fields after 15 s = %v, want the running call", f)
	}
	close(release)
	shutdown(t, h)
}
