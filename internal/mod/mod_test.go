package mod

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/host"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// IDs of the tests' guild members and roles.
const (
	ownerID   = snowflake.ID(1215000000000000010)
	staffID   = snowflake.ID(1215000000000000020)
	memberID  = snowflake.ID(1215000000000000021) // the member the cases are about
	staffRole = snowflake.ID(1215000000000000030)
	modRole   = snowflake.ID(1215000000000000031) // moderation permissions, not a staff role
	adminRole = snowflake.ID(1215000000000000033)
	unknown   = snowflake.ID(1215000000000000099) // a role not in the cache
)

type testEnv struct {
	host   *host.Host
	client *bot.Client
	pool   *pgxpool.Pool
	svc    *cases.Service
}

// newEnv builds the module on an inline host over a fresh database, with the guild and its roles
// cached for the staff rule.
func newEnv(t *testing.T) testEnv {
	t.Helper()
	pool := testdb.Pool(t)
	r := &discordtest.Rest{}
	c := discordtest.Client(r)
	c.Caches.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: discordtest.GuildID, OwnerID: ownerID}})
	c.Caches.AddRole(discord.Role{ID: staffRole, GuildID: discordtest.GuildID})
	c.Caches.AddRole(discord.Role{ID: modRole, GuildID: discordtest.GuildID, Permissions: discord.PermissionBanMembers |
		discord.PermissionModerateMembers | discord.PermissionManageMessages})
	c.Caches.AddRole(discord.Role{ID: adminRole, GuildID: discordtest.GuildID, Permissions: discord.PermissionAdministrator})
	log := slog.New(slog.DiscardHandler)
	shared := core.Fixed(core.Shared{StaffRoles: []snowflake.ID{staffRole}})
	svc := cases.NewService(pool, shared, nil, log)
	h := host.New(host.Config{GuildID: discordtest.GuildID, Intents: gateway.IntentGuilds, Inline: true}, log)
	if err := h.Register(New(pool, svc, shared, c.Caches, log)); err != nil {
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
	return testEnv{host: h, client: c, pool: pool, svc: svc}
}

// openCases opens n warnings about memberID, case i with reason "reason i".
func (e testEnv) openCases(t *testing.T, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		if _, err := e.svc.Create(t.Context(), e.pool, cases.New{
			GuildID: discordtest.GuildID, Action: "warn", TargetID: memberID, ModeratorID: staffID, Reason: fmt.Sprintf("reason %d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// memberJSON is the interaction's member: user with roles; its permissions (channel-level, as
// Discord sends them) include Ban Members, so only the cached roles may decide.
func memberJSON(user snowflake.ID, roles ...snowflake.ID) string {
	ids := make([]string, len(roles))
	for i, r := range roles {
		ids[i] = fmt.Sprintf("%q", r.String())
	}
	return fmt.Sprintf(`{"user":{"id":"%d","username":"someone"},"roles":[%s],"permissions":"4"}`, user, strings.Join(ids, ","))
}

func caseCmd(c *bot.Client, number int, user snowflake.ID, roles ...snowflake.ID) (*events.InteractionCreate, *discordtest.Responses) {
	return discordtest.Slash(c, fmt.Sprintf(`{"type":2,"id":"1","application_id":"2","token":"t","guild_id":"%d","member":%s,
		"data":{"type":1,"id":"4","name":"case","options":[{"type":4,"name":"number","value":%d}]}}`,
		discordtest.GuildID, memberJSON(user, roles...), number))
}

func historyCmd(c *bot.Client, target, user snowflake.ID, roles ...snowflake.ID) (*events.InteractionCreate, *discordtest.Responses) {
	return discordtest.Slash(c, fmt.Sprintf(`{"type":2,"id":"1","application_id":"2","token":"t","guild_id":"%d","member":%s,
		"data":{"type":1,"id":"4","name":"history","options":[{"type":6,"name":"member","value":"%d"}],
		"resolved":{"users":{"%d":{"id":"%d","username":"target"}}}}}`,
		discordtest.GuildID, memberJSON(user, roles...), target, target, target))
}

func pageButton(c *bot.Client, customID string, user snowflake.ID, roles ...snowflake.ID) (*events.InteractionCreate, *discordtest.Responses) {
	return discordtest.Interaction(c, fmt.Sprintf(`{"type":3,"id":"1","application_id":"2","token":"t","guild_id":"%d","member":%s,
		"message":{"id":"9","channel_id":"8"},"data":{"component_type":2,"custom_id":%q}}`,
		discordtest.GuildID, memberJSON(user, roles...), customID))
}

// one returns the only response, failing unless there is exactly one.
func one(t *testing.T, got *discordtest.Responses) discordtest.Response {
	t.Helper()
	all := got.All()
	if len(all) != 1 {
		t.Fatalf("responses = %+v, want one", all)
	}
	return all[0]
}

// ephemeralMessage returns the response as an ephemeral new message, failing otherwise.
func ephemeralMessage(t *testing.T, r discordtest.Response) discord.MessageCreate {
	t.Helper()
	mc, ok := r.Data.(discord.MessageCreate)
	if r.Type != discord.InteractionResponseTypeCreateMessage || !ok || mc.Flags&discord.MessageFlagEphemeral == 0 {
		t.Fatalf("response %+v, want an ephemeral message", r)
	}
	return mc
}

func TestCommands(t *testing.T) {
	t.Parallel()
	m := New(nil, nil, core.Fixed(core.Shared{}), nil, slog.New(slog.DiscardHandler))
	if m.Name() != "mod" {
		t.Errorf("name = %q", m.Name())
	}
	cmds := m.Commands()
	if len(cmds) != 2 || cmds[0].Create.Name != "case" || cmds[1].Create.Name != "history" {
		t.Fatalf("commands = %+v, want /case and /history", cmds)
	}
	for _, c := range cmds {
		if !c.Create.DefaultMemberPermissions.IsZero() || !reflect.DeepEqual(c.Create.Contexts,
			[]discord.InteractionContextType{discord.InteractionContextTypeGuild}) {
			t.Errorf("/%s: permissions %v contexts %v, want no Discord-side gate, guild only", c.Create.Name,
				c.Create.DefaultMemberPermissions, c.Create.Contexts)
		}
		if len(c.Create.Options) != 1 {
			t.Errorf("/%s options = %+v, want one", c.Create.Name, c.Create.Options)
		}
	}
	if o, ok := cmds[0].Create.Options[0].(discord.ApplicationCommandOptionInt); !ok || !o.Required || o.MinValue == nil || *o.MinValue != 1 {
		t.Errorf("/case option = %+v, want a required integer from 1", cmds[0].Create.Options[0])
	}
	if o, ok := cmds[1].Create.Options[0].(discord.ApplicationCommandOptionUser); !ok || !o.Required {
		t.Errorf("/history option = %+v, want a required user", cmds[1].Create.Options[0])
	}
}

// TestStaffOnly: /case, /history and the page buttons follow the staff rule. Moderation
// permissions without a staff role are refused; a cache that can't answer the rule gives the
// host's error reply, never the data.
func TestStaffOnly(t *testing.T) {
	t.Parallel()
	callers := []struct {
		name    string
		user    snowflake.ID
		roles   []snowflake.ID
		allowed bool
		failed  bool
	}{
		{name: "staff role", user: staffID, roles: []snowflake.ID{staffRole}, allowed: true},
		{name: "owner", user: ownerID, allowed: true},
		{name: "administrator", user: staffID, roles: []snowflake.ID{adminRole}, allowed: true},
		{name: "moderation permissions without a staff role", user: staffID, roles: []snowflake.ID{modRole}},
		{name: "no roles", user: staffID},
		{name: "role not cached", user: staffID, roles: []snowflake.ID{staffRole, unknown}, failed: true},
	}
	type send func(c *bot.Client, user snowflake.ID, roles ...snowflake.ID) (*events.InteractionCreate, *discordtest.Responses)
	uses := []struct {
		name string
		send send
	}{
		{"case", func(c *bot.Client, u snowflake.ID, r ...snowflake.ID) (*events.InteractionCreate, *discordtest.Responses) {
			return caseCmd(c, 1, u, r...)
		}},
		{"history", func(c *bot.Client, u snowflake.ID, r ...snowflake.ID) (*events.InteractionCreate, *discordtest.Responses) {
			return historyCmd(c, memberID, u, r...)
		}},
		{"page button", func(c *bot.Client, u snowflake.ID, r ...snowflake.ID) (*events.InteractionCreate, *discordtest.Responses) {
			return pageButton(c, fmt.Sprintf("/mod/history/%d/2", memberID), u, r...)
		}},
	}
	// One database and host for every caller: the cases are only read.
	e := newEnv(t)
	e.openCases(t, 11)
	for _, use := range uses {
		for _, tt := range callers {
			t.Run(use.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				ev, got := use.send(e.client, tt.user, tt.roles...)
				e.host.OnEvent(ev)
				r := one(t, got)
				if tt.allowed {
					checkAnswered(t, r)
					return
				}
				mc := ephemeralMessage(t, r)
				if len(mc.Embeds) != 0 || len(mc.Components) != 0 {
					t.Errorf("refusal carries data: %+v", mc)
				}
				if refused := mc.Content == "Not staff."; refused == tt.failed {
					t.Errorf("content = %q, failed = %v", mc.Content, tt.failed)
				}
			})
		}
	}
}

// checkAnswered checks that r is an answer with data: an ephemeral embed, or the page update.
func checkAnswered(t *testing.T, r discordtest.Response) {
	t.Helper()
	if r.Type == discord.InteractionResponseTypeUpdateMessage {
		return
	}
	if mc := ephemeralMessage(t, r); len(mc.Embeds) != 1 {
		t.Errorf("answer %+v, want the embed", mc)
	}
}

func TestCase(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.openCases(t, 2)

	ev, got := caseCmd(e.client, 2, staffID, staffRole)
	e.host.OnEvent(ev)
	mc := ephemeralMessage(t, one(t, got))
	want, ok, err := e.svc.Get(t.Context(), e.pool, discordtest.GuildID, 2)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if len(mc.Embeds) != 1 || !reflect.DeepEqual(mc.Embeds[0], cases.Embed(want)) {
		t.Errorf("embeds = %+v, want case 2's", mc.Embeds)
	}

	// A posted case shows the alert it was posted with too.
	if _, err := e.pool.Exec(t.Context(), `UPDATE cases SET log_channel_id = 1, log_message_id = 2,
		log_extra = '[{"title": "Honeypot: banned"}]' WHERE number = 2`); err != nil {
		t.Fatal(err)
	}
	ev, got = caseCmd(e.client, 2, staffID, staffRole)
	e.host.OnEvent(ev)
	if mc := ephemeralMessage(t, one(t, got)); len(mc.Embeds) != 2 || mc.Embeds[1].Title != "Honeypot: banned" {
		t.Errorf("posted case: embeds %+v, want the case and its alert", mc.Embeds)
	}

	ev, got = caseCmd(e.client, 3, staffID, staffRole)
	e.host.OnEvent(ev)
	if mc := ephemeralMessage(t, one(t, got)); mc.Content != "Case 3: not found." || len(mc.Embeds) != 0 {
		t.Errorf("missing case: %+v", mc)
	}
}

// checkHistory checks a /history answer: title, footer, the case numbers listed, and the
// buttons' custom IDs and states (nil when there are none).
func checkHistory(t *testing.T, embeds []discord.Embed, comps []discord.LayoutComponent, title, footer string, numbers []int,
	buttons []string,
) {
	t.Helper()
	if len(embeds) != 1 {
		t.Fatalf("embeds = %+v, want one", embeds)
	}
	e := embeds[0]
	if e.Title != title || e.Footer == nil || e.Footer.Text != footer {
		t.Errorf("title %q footer %+v, want %q and %q", e.Title, e.Footer, title, footer)
	}
	lines := strings.Split(e.Description, "\n")
	if lines[0] != fmt.Sprintf("Member: <@%d> (`%d`)", memberID, memberID) {
		t.Errorf("first line = %q", lines[0])
	}
	var got []int
	for _, l := range lines[1:] {
		var n int
		if _, err := fmt.Sscanf(l, "**Case %d:", &n); err == nil {
			got = append(got, n)
			if !strings.Contains(l, fmt.Sprintf("reason %d", n)) {
				t.Errorf("line %q lacks its reason", l)
			}
		}
	}
	if !reflect.DeepEqual(got, numbers) {
		t.Errorf("cases listed = %v, want %v", got, numbers)
	}
	var gotButtons []string
	for _, c := range comps {
		row, ok := c.(discord.ActionRowComponent)
		if !ok {
			t.Fatalf("component %+v is not an action row", c)
		}
		for _, b := range row.Components {
			btn, ok := b.(discord.ButtonComponent)
			if !ok {
				t.Fatalf("component %+v is not a button", b)
			}
			gotButtons = append(gotButtons, fmt.Sprintf("%s %s disabled=%v", btn.Label, btn.CustomID, btn.Disabled))
		}
	}
	if !reflect.DeepEqual(gotButtons, buttons) {
		t.Errorf("buttons = %q, want %q", gotButtons, buttons)
	}
}

func span(from, to int) []int {
	var out []int
	for n := from; n >= to; n-- {
		out = append(out, n)
	}
	return out
}

// TestHistoryPaging: /history lists the newest ten; the buttons turn the pages, and a page past
// the last shows the last.
func TestHistoryPaging(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.openCases(t, 23)
	id := func(page int) string { return fmt.Sprintf("/mod/history/%d/%d", memberID, page) }

	ev, got := historyCmd(e.client, memberID, staffID, staffRole)
	e.host.OnEvent(ev)
	mc := ephemeralMessage(t, one(t, got))
	checkHistory(t, mc.Embeds, mc.Components, "History: 23 cases", "Page 1 of 3", span(23, 14),
		[]string{"Previous " + id(0) + " disabled=true", "Next " + id(2) + " disabled=false"})
	if mc.AllowedMentions != nil && !reflect.DeepEqual(mc.AllowedMentions, &discord.AllowedMentions{}) {
		t.Errorf("allowed mentions = %+v", mc.AllowedMentions)
	}

	for _, tt := range []struct {
		page    int
		footer  string
		numbers []int
		buttons []string
	}{
		{2, "Page 2 of 3", span(13, 4), []string{"Previous " + id(1) + " disabled=false", "Next " + id(3) + " disabled=false"}},
		{3, "Page 3 of 3", span(3, 1), []string{"Previous " + id(2) + " disabled=false", "Next " + id(4) + " disabled=true"}},
		{9, "Page 3 of 3", span(3, 1), []string{"Previous " + id(2) + " disabled=false", "Next " + id(4) + " disabled=true"}},
	} {
		ev, got := pageButton(e.client, id(tt.page), staffID, staffRole)
		e.host.OnEvent(ev)
		r := one(t, got)
		mu, ok := r.Data.(discord.MessageUpdate)
		if r.Type != discord.InteractionResponseTypeUpdateMessage || !ok || mu.Embeds == nil || mu.Components == nil {
			t.Fatalf("page %d: response %+v, want an update of the message", tt.page, r)
		}
		checkHistory(t, *mu.Embeds, *mu.Components, "History: 23 cases", tt.footer, tt.numbers, tt.buttons)
	}

	// A page number too large for an int is a page past the last too.
	huge, gotHuge := pageButton(e.client, fmt.Sprintf("/mod/history/%d/%s", memberID, strings.Repeat("9", 40)), staffID, staffRole)
	e.host.OnEvent(huge)
	r := one(t, gotHuge)
	if mu, ok := r.Data.(discord.MessageUpdate); !ok || mu.Embeds == nil || (*mu.Embeds)[0].Footer.Text != "Page 3 of 3" {
		t.Errorf("huge page: response %+v, want the last page", r)
	}
}

func TestHistoryEmptyAndSingle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ev, got := historyCmd(e.client, memberID, staffID, staffRole)
	e.host.OnEvent(ev)
	mc := ephemeralMessage(t, one(t, got))
	checkHistory(t, mc.Embeds, mc.Components, "History: 0 cases", "Page 1 of 1", nil, nil)

	e.openCases(t, 1)
	ev, got = historyCmd(e.client, memberID, staffID, staffRole)
	e.host.OnEvent(ev)
	mc = ephemeralMessage(t, one(t, got))
	checkHistory(t, mc.Embeds, mc.Components, "History: 1 case", "Page 1 of 1", []int{1}, nil)
}

// TestHistoryBadButton: a custom ID that isn't a member and a page gets the host's error reply.
func TestHistoryBadButton(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, id := range []string{
		"/mod/history/x/1", fmt.Sprintf("/mod/history/%d/0", memberID), fmt.Sprintf("/mod/history/%d/y", memberID),
		fmt.Sprintf("/mod/history/%d/-%s", memberID, strings.Repeat("9", 40)),
	} {
		ev, got := pageButton(e.client, id, staffID, staffRole)
		e.host.OnEvent(ev)
		if mc := ephemeralMessage(t, one(t, got)); len(mc.Embeds) != 0 || mc.Content == "" {
			t.Errorf("%s: %+v, want the error reply", id, mc)
		}
	}
}

func TestHistoryView(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	p := cases.Page{Number: 1, Pages: 1, Total: 1, Cases: []cases.Case{
		{Number: 4, Action: "tempban", Reason: "  x_y\n\n  second\tline ", CreatedAt: created},
	}}
	v := History(memberID, p)
	want := fmt.Sprintf("Member: <@%d> (`%d`)\n\n**Case 4: temporary ban** · <t:%d:d> · x\\_y second line", memberID, memberID,
		created.Unix())
	if len(v.Embeds) != 1 || v.Embeds[0].Description != want || len(v.Components) != 0 {
		t.Errorf("view = %+v, want description %q and no buttons", v, want)
	}
}

// TestStaffFailsClosed: an interaction without a guild (a DM) or without member data is refused,
// never treated as staff. The host already drops interactions from outside the guild; this is
// the module's own guard behind it.
func TestStaffFailsClosed(t *testing.T) {
	t.Parallel()
	m := New(nil, nil, core.Fixed(core.Shared{}), discordtest.Caches(), slog.New(slog.DiscardHandler))
	guildID := discordtest.GuildID
	member := &discord.ResolvedMember{Member: discord.Member{User: discord.User{ID: ownerID}}}
	for _, tt := range []struct {
		name   string
		guild  *snowflake.ID
		member *discord.ResolvedMember
	}{
		{"DM", nil, member},
		{"no member", &guildID, nil},
		{"neither", nil, nil},
	} {
		if g, ok, err := m.staff(tt.guild, tt.member); ok || err != nil || g != 0 {
			t.Errorf("%s: guild %d ok=%v err=%v, want refused", tt.name, g, ok, err)
		}
	}
}
