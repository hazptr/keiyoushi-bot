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

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"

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
		Health: core.Health{Fields: []core.Field{{Name: "Cached messages", Value: "~12"}}},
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
			"modlog=OK\nCached messages: ~12\nHandled: 40 · Errors: 2", "status=OK",
		}},
		{name: "degraded", rows: []core.ModuleHealth{ok, degraded}, color: colorOrange, fields: []string{
			"modlog=OK\nCached messages: ~12\nHandled: 40 · Errors: 2",
			`logpost=Degraded: last post failed: 403 \*Missing\* Access` + "\nDropped: 3 · Job restarts: 1",
		}},
		{name: "down wins", rows: []core.ModuleHealth{degraded, down}, color: colorRed, fields: []string{
			`logpost=Degraded: last post failed: 403 \*Missing\* Access` + "\nDropped: 3 · Job restarts: 1",
			"x=Down: gone",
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

// IDs of the /status tests' guild members and roles.
const (
	ownerID   = snowflake.ID(1215000000000000010)
	userID    = snowflake.ID(1215000000000000020)
	staffRole = snowflake.ID(1215000000000000030)
	modRole   = snowflake.ID(1215000000000000031) // Manage Messages, not a staff role
	plainRole = snowflake.ID(1215000000000000032)
	adminRole = snowflake.ID(1215000000000000033)
)

// slashHost builds the module on a host, with the guild and its roles cached.
func slashHost(t *testing.T, rows fixedHealth) (*host.Host, *discordtest.Rest, *bot.Client) {
	t.Helper()
	r := &discordtest.Rest{}
	c := discordtest.Client(r)
	c.Caches.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: discordtest.GuildID, OwnerID: ownerID}})
	c.Caches.AddRole(discord.Role{ID: staffRole, GuildID: discordtest.GuildID, Permissions: discord.PermissionSendMessages})
	c.Caches.AddRole(discord.Role{ID: modRole, GuildID: discordtest.GuildID, Permissions: discord.PermissionManageMessages})
	c.Caches.AddRole(discord.Role{ID: plainRole, GuildID: discordtest.GuildID, Permissions: discord.PermissionSendMessages})
	c.Caches.AddRole(discord.Role{ID: adminRole, GuildID: discordtest.GuildID, Permissions: discord.PermissionAdministrator})
	h := host.New(host.Config{GuildID: discordtest.GuildID, Intents: gateway.IntentGuilds, Inline: true},
		slog.New(slog.DiscardHandler))
	shared := core.Fixed(core.Shared{StaffRoles: []snowflake.ID{staffRole}})
	m := New("v1", started(), rows, fixedLatency(5*time.Millisecond), shared, c.Caches)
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
	return h, r, c
}

// slashBy is /status run by user with roles; its member permissions (channel-level, as Discord
// sends them) include Manage Messages, so only the cached roles may decide.
func slashBy(c *bot.Client, user snowflake.ID, roles ...snowflake.ID) (*events.InteractionCreate, *discordtest.Responses) {
	ids := make([]string, len(roles))
	for i, r := range roles {
		ids[i] = fmt.Sprintf("%q", r.String())
	}
	return discordtest.Slash(c, fmt.Sprintf(`{"type":2,"id":"1","application_id":"2","token":"t","guild_id":"%d",
		"member":{"user":{"id":"%d","username":"someone"},"roles":[%s],"permissions":"8192"},
		"data":{"type":1,"id":"4","name":"status"}}`, discordtest.GuildID, user, strings.Join(ids, ",")))
}

// TestSlash runs /status through a host: for staff it defers, then edits in the embed.
func TestSlash(t *testing.T) {
	t.Parallel()
	rows := fixedHealth{{Module: "modlog"}}
	h, r, c := slashHost(t, rows)
	cmds := h.Commands()
	if len(cmds) != 1 || cmds[0].CommandName() != "status" {
		t.Fatalf("commands = %+v", cmds)
	}
	if sc, ok := cmds[0].(discord.SlashCommandCreate); !ok || !sc.DefaultMemberPermissions.IsZero() || sc.Description != "Bot status" {
		t.Errorf("command %+v: want description \"Bot status\" and no Discord-side permission gate", cmds[0])
	}

	ev, got := slashBy(c, userID, plainRole, staffRole)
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

// TestSlashStaffOnly: /status follows the staff rule. Manage Messages without a staff role is
// refused; a cache that can't answer the rule refuses too, through the host's error reply.
func TestSlashStaffOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		user    snowflake.ID
		roles   []snowflake.ID
		allowed bool
		failed  bool // the host's error reply
	}{
		{name: "staff role without Manage Messages", user: userID, roles: []snowflake.ID{staffRole}, allowed: true},
		{name: "owner", user: ownerID, allowed: true},
		{name: "administrator", user: userID, roles: []snowflake.ID{adminRole}, allowed: true},
		{name: "Manage Messages without a staff role", user: userID, roles: []snowflake.ID{modRole}},
		{name: "plain member", user: userID, roles: []snowflake.ID{plainRole}},
		{name: "role not cached", user: userID, roles: []snowflake.ID{staffRole, 1215000000000000099}, failed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, r, c := slashHost(t, fixedHealth{{Module: "modlog"}})
			ev, got := slashBy(c, tt.user, tt.roles...)
			h.OnEvent(ev)
			resp := got.All()
			if len(resp) != 1 {
				t.Fatalf("responses = %+v, want one", resp)
			}
			if tt.allowed {
				if resp[0].Type != discord.InteractionResponseTypeDeferredCreateMessage || len(r.Edits()) != 1 {
					t.Errorf("responses = %+v, edits = %d; want the status", resp, len(r.Edits()))
				}
				return
			}
			mc, ok := resp[0].Data.(discord.MessageCreate)
			if resp[0].Type != discord.InteractionResponseTypeCreateMessage || !ok || mc.Flags&discord.MessageFlagEphemeral == 0 {
				t.Fatalf("response %+v, want an ephemeral message", resp[0])
			}
			if refused := mc.Content == "Not staff."; refused == tt.failed {
				t.Errorf("content = %q, failed = %v", mc.Content, tt.failed)
			}
			if len(r.Edits()) != 0 {
				t.Errorf("edits = %+v, want none", r.Edits())
			}
		})
	}
}
