package status

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/host"
)

const (
	colorRed    = 0xE74C3C
	colorOrange = 0xE67E22
	colorBlue   = 0x3498DB
)

func started() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

func TestEmbed(t *testing.T) {
	t.Parallel()
	ok := core.ModuleHealth{
		Module: "modlog",
		Health: core.Health{Fields: []core.Field{{Name: "cached messages", Value: "~12"}}},
		Host:   core.HostStats{Handled: 40, Errors: 2},
	}
	idle := core.ModuleHealth{Module: "status"}
	degraded := core.ModuleHealth{
		Module: "logpost",
		Health: core.Health{State: core.StateDegraded, Detail: "last post failed: 403 *Missing* Access"},
		Host:   core.HostStats{Dropped: 3, JobRestarts: 1},
	}
	down := core.ModuleHealth{Module: "x", Health: core.Health{State: core.StateDown, Detail: "gone"}}
	tests := []struct {
		name   string
		rows   []core.ModuleHealth
		color  int
		fields []string // name=value of the module fields
	}{
		{name: "all ok", rows: []core.ModuleHealth{ok, idle}, color: colorBlue, fields: []string{
			"modlog=ok\ncached messages ~12\nhandled 40 · errors 2", "status=ok",
		}},
		{name: "degraded", rows: []core.ModuleHealth{ok, degraded}, color: colorOrange, fields: []string{
			"modlog=ok\ncached messages ~12\nhandled 40 · errors 2",
			`logpost=degraded: last post failed: 403 \*Missing\* Access` + "\ndropped 3 · job restarts 1",
		}},
		{name: "down wins", rows: []core.ModuleHealth{degraded, down}, color: colorRed, fields: []string{
			`logpost=degraded: last post failed: 403 \*Missing\* Access` + "\ndropped 3 · job restarts 1",
			"x=down: gone",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := Embed("v1.2", started(), 42*time.Millisecond+400*time.Microsecond, tt.rows)
			if e.Title != "kei-kun v1.2" || e.Color != tt.color {
				t.Errorf("title %q colour %#x, want kei-kun v1.2 and %#x", e.Title, e.Color, tt.color)
			}
			want := []string{fmt.Sprintf("Up since=<t:%d:R>", started().Unix()), "Gateway ping=42ms"}
			want = append(want, tt.fields...)
			var got []string
			for _, f := range e.Fields {
				got = append(got, f.Name+"="+f.Value)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("fields:\n got %q\nwant %q", got, want)
			}
		})
	}
}

func TestEmbedFieldLimit(t *testing.T) {
	t.Parallel()
	rows := make([]core.ModuleHealth, 30)
	for i := range rows {
		rows[i].Module = fmt.Sprintf("m%d", i)
	}
	if n := len(Embed("v", started(), 0, rows).Fields); n != 25 {
		t.Errorf("%d fields, want Discord's 25", n)
	}
}

func TestEmbedCharLimit(t *testing.T) {
	t.Parallel()
	rows := make([]core.ModuleHealth, 10)
	for i := range rows {
		rows[i] = core.ModuleHealth{Module: fmt.Sprintf("m%d", i), Health: core.Health{Detail: strings.Repeat("x", 1000)}}
	}
	e := Embed("v", started(), 0, rows)
	n := utf8.RuneCountInString(e.Title)
	for _, f := range e.Fields {
		n += utf8.RuneCountInString(f.Name) + utf8.RuneCountInString(f.Value)
	}
	if n > 6000 || len(e.Fields) != 7 {
		t.Errorf("%d characters in %d fields, want the 5 rows that fit under 6000", n, len(e.Fields))
	}
}

type fixedHealth []core.ModuleHealth

func (f fixedHealth) Health(context.Context) []core.ModuleHealth { return f }

type fixedLatency time.Duration

func (l fixedLatency) Latency() time.Duration { return time.Duration(l) }

// TestSlash runs /status through a host: it defers, then edits in the embed.
func TestSlash(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	c := discordtest.Client(r)
	rows := fixedHealth{{Module: "modlog"}}
	h := host.New(host.Config{GuildID: discordtest.GuildID, Intents: gateway.IntentGuilds, Inline: true},
		slog.New(slog.DiscardHandler))
	m := New("v1", started(), rows, fixedLatency(5*time.Millisecond))
	if err := h.Register(m); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Shutdown(context.WithoutCancel(t.Context())); err != nil {
			t.Error(err)
		}
	})
	if cmds := h.Commands(); len(cmds) != 1 || cmds[0].CommandName() != "status" {
		t.Errorf("commands = %+v", cmds)
	}

	ev, got := discordtest.Slash(c, fmt.Sprintf(`{"type":2,"id":"1","application_id":"2","token":"t","guild_id":"%d",
		"data":{"type":1,"id":"4","name":"status"}}`, discordtest.GuildID))
	h.OnEvent(ev)

	resp := got.All()
	if len(resp) != 1 || resp[0].Type != discord.InteractionResponseTypeDeferredCreateMessage {
		t.Fatalf("responses = %+v, want one deferral", resp)
	}
	if mc, ok := resp[0].Data.(discord.MessageCreate); !ok || mc.Flags&discord.MessageFlagEphemeral == 0 {
		t.Errorf("deferral %+v is not ephemeral", resp[0].Data)
	}
	edits := r.Edits()
	if len(edits) != 1 || edits[0].Embeds == nil || len(*edits[0].Embeds) != 1 {
		t.Fatalf("edits = %+v, want one embed", edits)
	}
	want := Embed("v1", started(), 5*time.Millisecond, rows)
	if e := (*edits[0].Embeds)[0]; !reflect.DeepEqual(e, want) {
		t.Errorf("embed:\n got %+v\nwant %+v", e, want)
	}
}
