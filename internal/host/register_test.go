package host_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/host"
)

func noopSlash(discord.SlashCommandInteractionData, *handler.CommandEvent) error { return nil }

func slashCmd(name string, mount func(r handler.Router), opts ...discord.ApplicationCommandOption) core.Command {
	return core.Command{
		Create: discord.SlashCommandCreate{Name: name, Description: name, Options: opts},
		Mount:  mount,
	}
}

func cmds(name string, c ...core.Command) *commandsOnly { return &commandsOnly{name: name, cmds: c} }

func passTrigger(name string) *trigger {
	return &trigger{name: name, on: func(context.Context, *core.Message) (core.Verdict, error) { return core.Pass, nil }}
}

// unsupported is a gateway event the host's table doesn't list.
type unsupported struct{ *events.GenericEvent }

func TestRegisterErrors(t *testing.T) {
	t.Parallel()
	onJoin := &listener{name: "joins", listen: func(s *core.Subscriptions) {
		core.On(s, nil, func(context.Context, *events.GuildMemberJoin) error { return nil })
	}}
	tag := passTrigger("tag")
	tests := []struct {
		name    string
		intents gateway.Intents
		mods    []core.Module
		chain   []core.Trigger // nil: Chain isn't called
		want    string
	}{
		{name: "empty name", mods: []core.Module{named{""}}, want: "empty module name"},
		{name: "bad characters", mods: []core.Module{named{"Tags"}}, want: "[a-z0-9-]"},
		{name: "reserved", mods: []core.Module{named{"chain"}}, want: "reserved"},
		{name: "duplicate", mods: []core.Module{named{"a"}, named{"a"}}, want: "already registered"},
		{
			name: "unknown event",
			mods: []core.Module{&listener{name: "u", listen: func(s *core.Subscriptions) {
				core.On(s, nil, func(context.Context, *unsupported) error { return nil })
			}}},
			want: "not supported",
		},
		{
			name:    "missing intent",
			intents: gateway.IntentGuildMessages,
			mods:    []core.Module{onJoin},
			want:    "GuildMemberJoin needs an intent",
		},
		{
			name: "nil handler",
			mods: []core.Module{&listener{name: "n", listen: func(s *core.Subscriptions) {
				core.On[*events.GuildMessageCreate](s, nil, nil)
			}}},
			want: "nil handler",
		},
		{
			name: "negative shards",
			mods: []core.Module{onMessagesLimited("neg", core.Limits{Shards: -1},
				func(context.Context, *events.GuildMessageCreate) error { return nil })},
			want: "negative",
		},
		{name: "nil mount", mods: []core.Module{cmds("c", slashCmd("ping", nil))}, want: "nil Mount"},
		{
			name: "mount panics on a bad pattern",
			mods: []core.Module{cmds("c", slashCmd("ping", func(r handler.Router) { r.SlashCommand("ping", noopSlash) }))},
			want: "mount panicked",
		},
		{
			name: "path not mounted",
			mods: []core.Module{cmds("c", slashCmd("ping", func(r handler.Router) { r.SlashCommand("/pong", noopSlash) }))},
			want: "/ping has no handler",
		},
		{
			name: "subcommand not mounted",
			mods: []core.Module{cmds("c", slashCmd("tag", func(r handler.Router) {
				r.SlashCommand("/tag/show", noopSlash)
			}, discord.ApplicationCommandOptionSubCommand{Name: "show"},
				discord.ApplicationCommandOptionSubCommandGroup{Name: "alias", Options: []discord.ApplicationCommandOptionSubCommand{
					{Name: "add"},
				}}))},
			want: "/tag/alias/add has no handler",
		},
		{
			name: "same command in two modules",
			mods: []core.Module{
				cmds("a", slashCmd("ping", func(r handler.Router) { r.SlashCommand("/ping", noopSlash) })),
				cmds("b", slashCmd("ping", func(r handler.Router) { r.SlashCommand("/ping", noopSlash) })),
			},
			want: `register "b": command path /ping is already handled`,
		},
		{
			name: "route shadowing another module's command",
			mods: []core.Module{
				cmds("a", slashCmd("ping", func(r handler.Router) {
					r.SlashCommand("/ping", noopSlash)
					r.SlashCommand("/status", noopSlash) // not a's command
				})),
				cmds("status", slashCmd("status", func(r handler.Router) { r.SlashCommand("/status", noopSlash) })),
			},
			want: `register "status": command path /status is already handled`,
		},
		{
			name: "autocomplete route taking another module's command",
			mods: []core.Module{
				cmds("a", slashCmd("ping", func(r handler.Router) {
					r.SlashCommand("/ping", noopSlash)
					r.Autocomplete("/status", func(*handler.AutocompleteEvent) error { return nil })
				})),
				cmds("status", slashCmd("status", func(r handler.Router) { r.SlashCommand("/status", noopSlash) })),
			},
			want: `register "status": command path /status is already handled`,
		},
		{
			name: "shorter path registered first takes a subcommand",
			mods: []core.Module{cmds("c", slashCmd("tag", func(r handler.Router) {
				r.SlashCommand("/tag", noopSlash)
				r.SlashCommand("/tag/create", noopSlash)
			}, discord.ApplicationCommandOptionSubCommand{Name: "create"}))},
			want: "/tag/create reaches the handler for /tag",
		},
		{
			name: "shorter path inside a Route",
			mods: []core.Module{cmds("c", slashCmd("tag", func(r handler.Router) {
				r.Route("/tag", func(r handler.Router) {
					r.Command("/alias", func(*handler.CommandEvent) error { return nil })
					r.SlashCommand("/alias/add", noopSlash)
				})
			}, discord.ApplicationCommandOptionSubCommandGroup{Name: "alias", Options: []discord.ApplicationCommandOptionSubCommand{
				{Name: "add"},
			}}))},
			want: "/tag/alias/add reaches the handler for /tag/alias",
		},
		{
			name: "command route takes another module's button",
			mods: []core.Module{
				cmds("a", slashCmd("ping", func(r handler.Router) {
					r.SlashCommand("/ping", noopSlash)
					r.ButtonComponent("/b/again", func(discord.ButtonInteractionData, *handler.ComponentEvent) error { return nil })
				})),
				named{"b"},
			},
			want: `register "a": command route /b/again takes the component or modal /b/`,
		},
		{
			name: "command route takes its own module's modal",
			mods: []core.Module{cmds("a", slashCmd("ping", func(r handler.Router) {
				r.SlashCommand("/ping", noopSlash)
				r.Modal("/a/form", func(*handler.ModalEvent) error { return nil })
			}))},
			want: "command route /a/form takes the component or modal /a/",
		},
		{
			name: "catch-all component route",
			mods: []core.Module{cmds("a", slashCmd("ping", func(r handler.Router) {
				r.SlashCommand("/ping", noopSlash)
				r.Component("/{x}", func(*handler.ComponentEvent) error { return nil })
			}))},
			want: "command route /{x} takes the component",
		},
		{
			name: "catch-all interaction route",
			mods: []core.Module{cmds("a", slashCmd("ping", func(r handler.Router) {
				r.Interaction("/ping", func(*handler.InteractionEvent) error { return nil })
				r.Interaction("/{x}", func(*handler.InteractionEvent) error { return nil })
			}))},
			want: "takes the component or modal",
		},
		{
			name: "duplicate job",
			mods: []core.Module{&worker{name: "w", jobs: []core.Job{
				{Name: "purge", Run: func(context.Context) error { return nil }},
				{Name: "purge", Run: func(context.Context) error { return nil }},
			}}},
			want: `job "purge"`,
		},
		{
			name:  "trigger left out of the chain",
			mods:  []core.Module{tag, passTrigger("levels")},
			chain: []core.Trigger{tag},
			want:  `trigger "levels" is not in the chain`,
		},
		{
			name:  "chain step not registered",
			mods:  []core.Module{named{"a"}},
			chain: []core.Trigger{passTrigger("ghost")},
			want:  "not a registered module",
		},
		{
			name:  "chain step twice",
			mods:  []core.Module{tag},
			chain: []core.Trigger{tag, tag},
			want:  "appears twice",
		},
		{
			name:    "chain without the messages intent",
			intents: gateway.IntentGuildMembers,
			mods:    []core.Module{tag},
			chain:   []core.Trigger{tag},
			want:    "guild messages intent",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := newHost(t, host.Config{Intents: tt.intents})
			err := h.Register(tt.mods...)
			if err == nil && tt.chain != nil {
				err = h.Chain(tt.chain...)
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestRegisterFailureAddsNothing(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	ok := cmds("ok", slashCmd("ping", func(r handler.Router) { r.SlashCommand("/ping", noopSlash) }))
	if err := h.Register(ok, named{"Bad"}); err == nil {
		t.Fatal("Register accepted a bad name")
	}
	if got := len(h.Commands()); got != 0 {
		t.Errorf("%d commands after a failed Register, want 0", got)
	}
	mustRegister(t, h, ok) // ok's name and routes are still free
	if got := len(h.Health(t.Context())); got != 2 {
		t.Errorf("%d health rows, want ok's and the router's", got)
	}
}

func TestRegisterCaptureOfALaterModule(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	mustRegister(t, h, cmds("a", slashCmd("ping", func(r handler.Router) {
		r.SlashCommand("/ping", noopSlash)
		r.ButtonComponent("/later/x", func(discord.ButtonInteractionData, *handler.ComponentEvent) error { return nil })
	})))
	if err := h.Register(named{"later"}); err == nil || !strings.Contains(err.Error(), "/later") {
		t.Errorf("Register = %v, want the earlier command route's capture reported", err)
	}
}

func TestRegisterAcceptsLongestFirstAndVariables(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	sub := func(n string) discord.ApplicationCommandOption {
		return discord.ApplicationCommandOptionSubCommand{Name: n}
	}
	mustRegister(t, h,
		cmds("a", slashCmd("tag", func(r handler.Router) {
			r.SlashCommand("/tag/create", noopSlash)
			r.SlashCommand("/tag", noopSlash) // after the longer path: harmless
		}, sub("create"))),
		cmds("b", slashCmd("note", func(r handler.Router) {
			r.SlashCommand("/note/{sub}", noopSlash) // one handler for every subcommand
		}, sub("add"), sub("remove"))))
}

func TestRegisterOrderErrors(t *testing.T) {
	t.Parallel()
	h, _, _ := newHost(t, host.Config{})
	mustRegister(t, h, named{"a"})
	if err := h.Chain(); err != nil {
		t.Fatalf("Chain: %v", err)
	}
	if err := h.Register(named{"b"}); err == nil {
		t.Error("Register after Chain succeeded")
	}
	if err := h.Chain(); err == nil {
		t.Error("second Chain succeeded")
	}
	start(t, h)
	h2, _, _ := newHost(t, host.Config{})
	start(t, h2)
	if err := h2.Register(named{"late"}); err == nil {
		t.Error("Register after Start succeeded")
	}
}

func TestCommandsAndPaths(t *testing.T) {
	t.Parallel()
	h, logs, _ := newHost(t, host.Config{})
	tag := &commander{
		name: "tag",
		cmds: []core.Command{slashCmd("tag", func(r handler.Router) {
			r.SlashCommand("/tag/show", noopSlash)
			r.Route("/tag/alias", func(r handler.Router) { r.SlashCommand("/add", noopSlash) })
		}, discord.ApplicationCommandOptionSubCommand{Name: "show"},
			discord.ApplicationCommandOptionSubCommandGroup{Name: "alias", Options: []discord.ApplicationCommandOptionSubCommand{
				{Name: "add"},
			}})},
		components: func(r handler.Router) {
			r.ButtonComponent("/again", func(discord.ButtonInteractionData, *handler.ComponentEvent) error { return nil })
		},
	}
	mustRegister(t, h, tag, cmds("ping", slashCmd("ping", func(r handler.Router) { r.SlashCommand("/ping", noopSlash) })))
	names := make([]string, 0, 2)
	for _, c := range h.Commands() {
		names = append(names, c.CommandName())
	}
	if !slices.Equal(names, []string{"tag", "ping"}) {
		t.Errorf("commands %v, want [tag ping]", names)
	}
	start(t, h)
	recs := logs.find(slogInfo, "module registered")
	if len(recs) != 2 || recs[0].attrs["module"] != "tag" ||
		recs[0].attrs["capabilities"] != "[commands components limits]" {
		t.Errorf("capability logs = %+v", recs)
	}
}
