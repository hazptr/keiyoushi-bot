package host_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/host"
)

func slashJSON(guild any, name string) string {
	return fmt.Sprintf(`{"type":2,"id":"1","application_id":"2","token":"t","guild_id":"%v",
		"data":{"type":1,"id":"4","name":%q}}`, guild, name)
}

func buttonJSON(customID string) string {
	return fmt.Sprintf(`{"type":3,"id":"1","application_id":"2","token":"t","guild_id":"%v",
		"message":{"id":"9","channel_id":"8"},"data":{"component_type":2,"custom_id":%q}}`, discordtest.GuildID, customID)
}

func autocompleteJSON(name string) string {
	return fmt.Sprintf(`{"type":4,"id":"1","application_id":"2","token":"t","guild_id":"%v",
		"data":{"type":1,"id":"4","name":%q,"options":[{"type":3,"name":"q","value":"x","focused":true}]}}`,
		discordtest.GuildID, name)
}

// interactionHost is an inline host with one module "m": a /ping command running slash and
// a button "/m/again" running button.
func interactionHost(tb testing.TB, timeout time.Duration,
	slash func(e *handler.CommandEvent) error,
	button func(e *handler.ComponentEvent) error,
	auto func(e *handler.AutocompleteEvent) error,
) (*host.Host, *logs, *discordtest.Rest, *bot.Client) {
	tb.Helper()
	h, l, _ := newHost(tb, host.Config{Inline: true})
	cmd := slashCmd("ping", func(r handler.Router) {
		r.SlashCommand("/ping", func(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
			return slash(e)
		})
		r.Autocomplete("/ping", func(e *handler.AutocompleteEvent) error { return auto(e) })
	})
	cmd.Timeout = timeout
	mustRegister(tb, h, &commander{name: "m", cmds: []core.Command{cmd}, components: func(r handler.Router) {
		r.ButtonComponent("/again", func(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
			return button(e)
		})
	}})
	start(tb, h)
	r := &discordtest.Rest{}
	return h, l, r, discordtest.Client(r)
}

func content(tb testing.TB, data discord.InteractionResponseData) (string, bool) {
	tb.Helper()
	mc, ok := data.(discord.MessageCreate)
	if !ok {
		tb.Fatalf("response data %T, want a message", data)
	}
	return mc.Content, mc.Flags.Has(discord.MessageFlagEphemeral)
}

func TestInteractionErrorReply(t *testing.T) {
	t.Parallel()
	errBoom := errors.New("boom")
	const reply = "Something went wrong; the error has been logged."
	tests := []struct {
		name string
		// slash or button: which interaction runs; the other handler is unused.
		button bool
		run    func(ack func() error) error
		// wantResponses are the interaction response types, the handler's and the reply's.
		wantResponses []discord.InteractionResponseType
		wantRest      []string
		panics        bool
		// answerFirst makes the slash handler answer before running run.
		answerFirst bool
	}{
		{
			name:          "not acknowledged: ephemeral message",
			run:           func(func() error) error { return errBoom },
			wantResponses: []discord.InteractionResponseType{discord.InteractionResponseTypeCreateMessage},
		},
		{
			name:          "panic: ephemeral message",
			run:           func(func() error) error { panic("boom") }, //nolint:forbidigo // the panic under test
			wantResponses: []discord.InteractionResponseType{discord.InteractionResponseTypeCreateMessage},
			panics:        true,
		},
		{
			name: "deferred create: edit the original response",
			run: func(ack func() error) error {
				if err := ack(); err != nil {
					return err
				}
				return errBoom
			},
			wantResponses: []discord.InteractionResponseType{discord.InteractionResponseTypeDeferredCreateMessage},
			wantRest:      []string{discordtest.MethodUpdateInteractionResponse},
		},
		{
			name:   "deferred update: follow-up",
			button: true,
			run: func(ack func() error) error {
				if err := ack(); err != nil {
					return err
				}
				return errBoom
			},
			wantResponses: []discord.InteractionResponseType{discord.InteractionResponseTypeDeferredUpdateMessage},
			wantRest:      []string{discordtest.MethodCreateFollowupMessage},
		},
		{
			name:          "answered: follow-up",
			answerFirst:   true,
			run:           func(func() error) error { return errBoom },
			wantResponses: []discord.InteractionResponseType{discord.InteractionResponseTypeCreateMessage},
			wantRest:      []string{discordtest.MethodCreateFollowupMessage},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, logs, r, c := interactionHost(t, 0,
				func(e *handler.CommandEvent) error {
					if tt.answerFirst {
						if err := e.CreateMessage(discord.NewMessageCreate().WithContent("done")); err != nil {
							return err
						}
					}
					return tt.run(func() error { return e.DeferCreateMessage(false) })
				},
				func(e *handler.ComponentEvent) error {
					return tt.run(func() error { return e.DeferUpdateMessage() })
				},
				nil)
			var ev *events.InteractionCreate
			var got *discordtest.Responses
			if tt.button {
				ev, got = discordtest.Interaction(c, buttonJSON("/m/again"))
			} else {
				ev, got = discordtest.Slash(c, slashJSON(discordtest.GuildID, "ping"))
			}
			h.OnEvent(ev)

			resps := got.All()
			var types []discord.InteractionResponseType
			for _, rs := range resps {
				types = append(types, rs.Type)
			}
			if fmt.Sprint(types) != fmt.Sprint(tt.wantResponses) {
				t.Fatalf("responses %v, want %v", types, tt.wantResponses)
			}
			if fmt.Sprint(r.Methods()) != fmt.Sprint(tt.wantRest) {
				t.Fatalf("REST calls %v, want %v", r.Methods(), tt.wantRest)
			}
			switch {
			case len(tt.wantRest) == 0:
				text, eph := content(t, resps[len(resps)-1].Data)
				if text != reply || !eph {
					t.Errorf("reply %q (ephemeral %v), want %q ephemeral", text, eph, reply)
				}
			case tt.wantRest[0] == discordtest.MethodUpdateInteractionResponse:
				if u := r.Edits(); len(u) != 1 || u[0].Content == nil || *u[0].Content != reply {
					t.Errorf("edits = %+v, want the reply", u)
				}
			default:
				m := r.Calls()[0].Message
				if m == nil || m.Content != reply || !m.Flags.Has(discord.MessageFlagEphemeral) {
					t.Errorf("follow-up = %+v, want the reply, ephemeral", m)
				}
			}
			st := healthOf(t, h, "m").Host
			if st.Handled != 1 || (st.Panics == 1) != tt.panics || (st.Errors == 1) == tt.panics {
				t.Errorf("stats = %+v", st)
			}
			if n := len(logs.find(slogError, "interaction failed")) + len(logs.find(slogError, "interaction panicked")); n != 1 {
				t.Errorf("%d error records, want 1", n)
			}
		})
	}
}

func TestInteractionReplyAfterExpiredContext(t *testing.T) {
	t.Parallel()
	for _, deferFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("deferred ", deferFirst), func(t *testing.T) {
			t.Parallel()
			h, _, r, c := interactionHost(t, time.Nanosecond, func(e *handler.CommandEvent) error {
				if deferFirst {
					if err := e.DeferCreateMessage(true); err != nil {
						return err
					}
				}
				<-e.Ctx.Done()
				return e.Ctx.Err()
			}, nil, nil)
			ev, got := discordtest.Slash(c, slashJSON(discordtest.GuildID, "ping"))
			h.OnEvent(ev)

			var hasDeadline, ctxDone bool
			if deferFirst {
				calls := r.Calls()
				if len(calls) != 1 {
					t.Fatalf("REST calls %v, want the edit", r.Methods())
				}
				hasDeadline, ctxDone = calls[0].HasDeadline, calls[0].CtxDone
			} else {
				resps := got.All()
				if len(resps) != 1 {
					t.Fatalf("%d responses, want the reply", len(resps))
				}
				hasDeadline, ctxDone = resps[0].HasDeadline, resps[0].CtxDone
			}
			if !hasDeadline || ctxDone {
				t.Errorf("reply context: deadline %v, done %v; want a fresh bounded one", hasDeadline, ctxDone)
			}
		})
	}
}

func TestAutocomplete(t *testing.T) {
	t.Parallel()
	h, logs, _, c := interactionHost(t, time.Hour, nil, nil, func(*handler.AutocompleteEvent) error {
		return errors.New("lookup failed")
	})
	ts := recordTimeouts(h, newClock()) // Inline: nothing runs between Start and OnEvent
	ev, got := discordtest.Interaction(c, autocompleteJSON("ping"))
	h.OnEvent(ev)

	list := ts.list()
	ds := make([]time.Duration, 0, len(list))
	for _, x := range list {
		ds = append(ds, x.d)
	}
	// The handler's bound, then the error reply's fresh one.
	if fmt.Sprint(ds) != fmt.Sprint([]time.Duration{2 * time.Second, 5 * time.Second}) {
		t.Errorf("timeouts %v, want [2s 5s] whatever the command's timeout", ds)
	}
	resps := got.All()
	if len(resps) != 1 || resps[0].Type != discord.InteractionResponseTypeAutocompleteResult {
		t.Fatalf("responses %+v, want one autocomplete result", resps)
	}
	if res, ok := resps[0].Data.(discord.AutocompleteResult); !ok || res.Choices == nil || len(res.Choices) != 0 {
		t.Errorf("result %+v, want an empty choice list", resps[0].Data)
	}
	if n := len(logs.find(slogError, "interaction failed")); n != 1 {
		t.Errorf("%d error logs, want 1", n)
	}
}

func TestNotFound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		payload string
		want    discord.InteractionResponseType
	}{
		{name: "unknown command", payload: slashJSON(discordtest.GuildID, "gone"), want: discord.InteractionResponseTypeCreateMessage},
		{name: "stale button", payload: buttonJSON("/old/button"), want: discord.InteractionResponseTypeCreateMessage},
		{name: "button of a known module", payload: buttonJSON("/m/gone"), want: discord.InteractionResponseTypeCreateMessage},
		{name: "unknown autocomplete", payload: autocompleteJSON("gone"), want: discord.InteractionResponseTypeAutocompleteResult},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, _, _, c := interactionHost(t, 0, nil, nil, nil)
			ev, got := discordtest.Interaction(c, tt.payload)
			h.OnEvent(ev)
			resps := got.All()
			if len(resps) != 1 || resps[0].Type != tt.want {
				t.Fatalf("responses %+v, want one of type %v", resps, tt.want)
			}
			if tt.want == discord.InteractionResponseTypeCreateMessage {
				if text, eph := content(t, resps[0].Data); text != "This no longer works." || !eph {
					t.Errorf("reply %q (ephemeral %v)", text, eph)
				}
			}
		})
	}
}

func TestInteractionRouting(t *testing.T) {
	t.Parallel()
	var ran []string
	h, _, _, c := interactionHost(t, 0,
		func(e *handler.CommandEvent) error {
			ran = append(ran, "slash")
			return e.CreateMessage(discord.NewMessageCreate().WithContent("pong"))
		},
		func(e *handler.ComponentEvent) error {
			ran = append(ran, "button")
			return e.UpdateMessage(discord.NewMessageUpdate().WithContent("again"))
		}, nil)
	ev, got := discordtest.Slash(c, slashJSON(discordtest.GuildID, "ping"))
	h.OnEvent(ev)
	ev2, got2 := discordtest.Interaction(c, buttonJSON("/m/again"))
	h.OnEvent(ev2)
	other, got3 := discordtest.Slash(c, slashJSON(99, "ping"))
	h.OnEvent(other) // another guild: ignored

	if fmt.Sprint(ran) != "[slash button]" || len(got.All()) != 1 || len(got2.All()) != 1 || len(got3.All()) != 0 {
		t.Errorf("ran %v; responses %d, %d, %d", ran, len(got.All()), len(got2.All()), len(got3.All()))
	}
}

func TestModalErrorReply(t *testing.T) {
	t.Parallel()
	h, logs, _ := newHost(t, host.Config{Inline: true})
	mustRegister(t, h, &commander{name: "m", components: func(r handler.Router) {
		r.Modal("/form", func(*handler.ModalEvent) error { return errors.New("bad input") })
	}})
	start(t, h)
	ev, got := discordtest.Interaction(discordtest.Client(&discordtest.Rest{}), fmt.Sprintf(
		`{"type":5,"id":"1","application_id":"2","token":"t","guild_id":"%v","data":{"custom_id":"/m/form","components":[]}}`,
		discordtest.GuildID))
	h.OnEvent(ev)
	resps := got.All()
	if len(resps) != 1 || resps[0].Type != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("responses %+v, want the ephemeral error reply", resps)
	}
	if recs := logs.find(slogError, "interaction failed"); len(recs) != 1 || recs[0].attrs["event"] != "modal /m/form" {
		t.Errorf("error logs = %+v", recs)
	}
}

func TestErrorReplyFailureIsLogged(t *testing.T) {
	t.Parallel()
	h, logs, _, c := interactionHost(t, 0, func(*handler.CommandEvent) error { return errors.New("boom") }, nil, nil)
	ev, got := discordtest.Slash(c, slashJSON(discordtest.GuildID, "ping"))
	got.Fail(errors.New("discord down"))
	h.OnEvent(ev)
	if recs := logs.find(slogError, "error reply failed"); len(recs) != 1 || recs[0].attrs["module"] != "m" {
		t.Errorf("logs = %+v, want the failed reply logged under the module", recs)
	}
}

func TestNotFoundCountedAndRouterErrors(t *testing.T) {
	t.Parallel()
	h, logs, _, c := interactionHost(t, 0, nil, nil, nil)
	ev, got := discordtest.Slash(c, slashJSON(discordtest.GuildID, "gone"))
	got.Fail(errors.New("discord down"))
	h.OnEvent(ev)
	if n := len(logs.find(slogInfo, "interaction not found")); n != 1 {
		t.Errorf("%d not found logs, want 1", n)
	}
	if recs := logs.find(slogError, "interaction routing failed"); len(recs) != 1 || recs[0].attrs["path"] != "/gone" {
		t.Errorf("router error logs = %+v, want the failed NotFound answer", recs)
	}
	if f := healthOf(t, h, "router").Health.Fields; fmt.Sprint(f) != "[{not found 1}]" {
		t.Errorf("router fields = %v", f)
	}
}

func TestRoutePanicRecovered(t *testing.T) {
	t.Parallel()
	h, logs, _, c := interactionHost(t, 0, nil, nil, nil)
	ev, _ := discordtest.Slash(c, slashJSON(discordtest.GuildID, "gone"))
	ev.Respond = func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		panic("responder") //nolint:forbidigo // the panic under test
	}
	h.OnEvent(ev) // the NotFound answer panics outside any module's middleware
	if recs := logs.find(slogError, "interaction routing panicked"); len(recs) != 1 || recs[0].attrs["stack"] == "" {
		t.Errorf("logs = %+v, want the panic logged with its stack", recs)
	}
}

func TestInteractionsOffTheGatewayLoop(t *testing.T) {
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
	start(t, h)
	ev, got := discordtest.Slash(discordtest.Client(&discordtest.Rest{}), slashJSON(discordtest.GuildID, "ping"))
	h.OnEvent(ev) // returns while the handler runs on its own goroutine
	<-started
	close(release)
	shutdown(t, h)
	if n := len(got.All()); n != 1 {
		t.Errorf("%d responses, want the answer", n)
	}
}
