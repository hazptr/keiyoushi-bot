package host_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/host"
)

// TestShutdownDrains: intake stops and jobs are cancelled first; queued events then still run
// and Shutdown returns nil.
func TestShutdownDrains(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{Shards: 1})
	started := make(chan struct{})
	release := make(chan struct{})
	jobStopped := make(chan struct{})
	var mu sync.Mutex
	var handled []snowflake.ID
	mustRegister(t, h,
		onMessages("drain", func(_ context.Context, e *events.GuildMessageCreate) error {
			if e.MessageID == 1 {
				close(started)
				<-release
			}
			mu.Lock()
			defer mu.Unlock()
			handled = append(handled, e.MessageID)
			return nil
		}),
		&worker{name: "w", jobs: []core.Job{{Name: "tick", Run: func(ctx context.Context) error {
			<-ctx.Done()
			close(jobStopped)
			return nil
		}}}})
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	<-started
	h.OnEvent(msg(2, 1, 1))
	h.OnEvent(msg(3, 1, 1))

	done := make(chan error)
	go func() { done <- h.Shutdown(t.Context()) }()
	wait(t, jobStopped, "the job to stop") // while the shard is still busy: jobs stop first
	h.OnEvent(msg(4, 1, 1))                // intake has stopped
	close(release)
	if err := wait(t, done, "Shutdown"); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !slices.Equal(handled, []snowflake.ID{1, 2, 3}) {
		t.Errorf("handled %v, want the queued [1 2 3] and not 4", handled)
	}
}

// TestShutdownDeadline: when ctx ends first, module contexts are cancelled, queued events are
// discarded and counted, and the error names every call still running.
func TestShutdownDeadline(t *testing.T) {
	t.Parallel()
	h, logs, _ := newHost(t, host.Config{Shards: 1})
	started := make(chan struct{}, 3)
	release := make(chan struct{})
	handlerCtxErr := make(chan error, 1)
	mustRegister(t, h,
		onMessages("stuck", func(ctx context.Context, e *events.GuildMessageCreate) error {
			if e.MessageID != 1 {
				t.Errorf("event %d ran after the deadline", e.MessageID)
				return nil
			}
			started <- struct{}{}
			<-release // ignores ctx: a stuck call
			handlerCtxErr <- ctx.Err()
			return nil
		}),
		&worker{name: "w", jobs: []core.Job{{Name: "sync", Run: func(context.Context) error {
			started <- struct{}{}
			<-release // ignores ctx
			return nil
		}}}},
		cmds("cmd", slashCmd("ping", func(r handler.Router) {
			r.SlashCommand("/ping", func(discord.SlashCommandInteractionData, *handler.CommandEvent) error {
				started <- struct{}{}
				<-release
				return nil
			})
		})))
	start(t, h)
	h.OnEvent(msg(1, 1, 1))
	for id := range snowflake.ID(3) {
		h.OnEvent(msg(id+2, 1, 1))
	}
	ev, _ := discordtest.Slash(discordtest.Client(&discordtest.Rest{}), slashJSON(discordtest.GuildID, "ping"))
	h.OnEvent(ev)
	for range 3 {
		wait(t, started, "the stuck calls")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := h.Shutdown(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Shutdown = %v, want the context's error", err)
	}
	for _, want := range []string{"stuck (GuildMessageCreate)", "w (job sync)", "cmd (slash /ping)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't name %q", err, want)
		}
	}
	if got := healthOf(t, h, "stuck").Host; got.Discarded != 3 || got.Queued != 0 {
		t.Errorf("stats = %+v, want 3 discarded, none queued", got)
	}
	recs := logs.find(slogWarn, "shutdown discarded queued events")
	if len(recs) != 1 || recs[0].attrs["module"] != "stuck" || recs[0].attrs["discarded"] != "3" {
		t.Errorf("discard logs = %+v, want one for stuck counting 3", recs)
	}
	close(release)
	if err := wait(t, handlerCtxErr, "the stuck handler"); !errors.Is(err, context.Canceled) {
		t.Errorf("handler context error after the deadline = %v, want Canceled", err)
	}
}

func TestShutdownBeforeStart(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	mustRegister(t, h, named{"a"})
	if err := h.Shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown before Start = %v, want nil", err)
	}
}

// TestShutdownWaitsForInteractions: an interaction in flight finishes before Shutdown returns.
func TestShutdownWaitsForInteractions(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	started := make(chan struct{})
	release := make(chan struct{})
	mustRegister(t, h, cmds("cmd", slashCmd("ping", func(r handler.Router) {
		r.SlashCommand("/ping", func(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
			close(started)
			<-release
			return e.CreateMessage(discord.NewMessageCreate().WithContent("pong"))
		})
	})))
	jobStopped := make(chan struct{})
	mustRegister(t, h, &worker{name: "w", jobs: []core.Job{{Name: "j", Run: func(ctx context.Context) error {
		<-ctx.Done()
		close(jobStopped)
		return nil
	}}}})
	start(t, h)
	ev, got := discordtest.Slash(discordtest.Client(&discordtest.Rest{}), slashJSON(discordtest.GuildID, "ping"))
	h.OnEvent(ev)
	<-started
	done := make(chan error)
	go func() { done <- h.Shutdown(t.Context()) }()
	<-jobStopped // Shutdown is under way, and the interaction is still blocked
	select {
	case err := <-done:
		t.Fatalf("Shutdown returned %v while an interaction was running", err)
	default:
	}
	close(release)
	if err := wait(t, done, "Shutdown"); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if n := len(got.All()); n != 1 {
		t.Errorf("%d responses, want the interaction's answer before Shutdown returned", n)
	}
}

func TestShutdownIdleWithEndedContext(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	mustRegister(t, h, onMessages("idle", func(context.Context, *events.GuildMessageCreate) error { return nil }))
	start(t, h) // shards running, nothing queued or in progress
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := h.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown of an idle host = %v, want nil", err)
	}
}
