package modlog

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/keiyoushi-bot/internal/store"
)

func runes(s string) int { return len([]rune(s)) }

// at is the fixed "now" the embed builders get in these tests.
func at() time.Time { return time.Unix(1_750_000_000, 0) }

func checkTimestamp(tb testing.TB, name string, e discord.Embed) {
	tb.Helper()
	if e.Timestamp == nil || !e.Timestamp.Equal(at()) {
		tb.Errorf("%s: timestamp %v, want %v", name, e.Timestamp, at())
	}
}

func field(e discord.Embed, name string) (discord.EmbedField, bool) {
	for _, f := range e.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return discord.EmbedField{}, false
}

func fieldNames(e discord.Embed) []string {
	names := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		names[i] = f.Name
	}
	return names
}

func TestTruncate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"empty", "", 5, ""},
		{"shorter", "héllo", 10, "héllo"},
		{"exactly n runes", "héllo", 5, "héllo"},
		{"cut, counting runes", "héllo world", 5, "héll…"},
		{"only the mark fits", "héllo", 1, "…"},
		{"wide characters", "日本語のテキスト", 4, "日本語…"},
	}
	for _, c := range cases {
		got := Truncate(c.in, c.n)
		if got != c.want {
			t.Errorf("%s: Truncate(%q, %d) = %q, want %q", c.name, c.in, c.n, got, c.want)
		}
		if runes(got) > c.n {
			t.Errorf("%s: Truncate(%q, %d) is %d runes", c.name, c.in, c.n, runes(got))
		}
	}
}

func TestQuote(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		in    string
		limit int
		want  string
	}{
		{"empty", "", 100, "*(no text)*"},
		{"plain", "hi", 100, "```\nhi\n```"},
		{"inner fence broken", "a```b", 100, "```\na`\u200b``b\n```"},
		{"fits exactly", strings.Repeat("x", 12), 20, "```\n" + strings.Repeat("x", 12) + "\n```"},
		{"one over", strings.Repeat("x", 13), 20, "```\n" + strings.Repeat("x", 11) + "…\n```"},
	}
	for _, c := range cases {
		if got := Quote(c.in, c.limit); got != c.want {
			t.Errorf("%s: Quote = %q, want %q", c.name, got, c.want)
		}
	}
	for _, limit := range []int{9, 100, maxFieldValue, maxDescription - 200} {
		if n := runes(Quote(strings.Repeat("y", 5000), limit)); n > limit {
			t.Errorf("Quote at limit %d is %d runes", limit, n)
		}
	}
}

func TestDiscordEscape(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in, want string }{
		{"plain", "plain", "plain"},
		{"underscore", "a_b", `a\_b`},
		{"bold and underline", "*bold* __u__", `\*bold\* \_\_u\_\_`},
		{"strike and spoiler", "~~s~~ ||spoiler||", `\~\~s\~\~ \|\|spoiler\|\|`},
		{"code", "`code`", "\\`code\\`"},
		{"quote", "> quote", `\> quote`},
	}
	for _, c := range cases {
		if got := discordEscape(c.in); got != c.want {
			t.Errorf("%s: discordEscape(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestUserLine(t *testing.T) {
	t.Parallel()
	if got := userLine(42, ""); got != "<@42> (`42`)" {
		t.Errorf("no name: %q", got)
	}
	if got := userLine(42, "a_b"); got != "<@42> a\\_b (`42`)" {
		t.Errorf("escaped name: %q", got)
	}
}

func TestHumanSize(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		n    int
		want string
	}{
		{"zero", 0, "0 B"},
		{"largest in bytes", 1023, "1023 B"},
		{"one KB", 1024, "1.0 KB"},
		{"fractional KB", 1536, "1.5 KB"},
		{"largest in KB", 1<<20 - 1, "1024.0 KB"},
		{"one MB", 1 << 20, "1.0 MB"},
		{"upload limit", 25 << 20, "25.0 MB"},
	}
	for _, c := range cases {
		if got := humanSize(c.n); got != c.want {
			t.Errorf("%s: humanSize(%d) = %q, want %q", c.name, c.n, got, c.want)
		}
	}
}

func TestAttachmentLines(t *testing.T) {
	t.Parallel()
	got := attachmentLines([]store.Attachment{{Filename: "a_b.png", URL: "https://cdn/a", Size: 2048}})
	if got != "[a\\_b.png](https://cdn/a) (2.0 KB)\n" {
		t.Errorf("one attachment: %q", got)
	}
	many := make([]store.Attachment, 50)
	for i := range many {
		many[i] = store.Attachment{Filename: "file.png", URL: "https://cdn.discordapp.com/attachments/1/2/file.png", Size: 1}
	}
	if n := runes(attachmentLines(many)); n > maxFieldValue {
		t.Errorf("attachment field is %d runes, limit %d", n, maxFieldValue)
	}
}

func TestEditEmbed(t *testing.T) {
	t.Parallel()
	cur := store.CachedMessage{MessageID: 77, ChannelID: 10, AuthorID: 5, AuthorTag: "u", Content: "after"}
	cases := []struct {
		name       string
		old        *store.CachedMessage
		wantBefore string
	}{
		{"uncached", nil, "*(not in cache)*"},
		{"cached", &store.CachedMessage{Content: "before"}, "```\nbefore\n```"},
		{"cached, was empty", &store.CachedMessage{}, "*(no text)*"},
	}
	for _, c := range cases {
		e := EditEmbed(c.old, cur, "https://discord.com/channels/1/10/77", at())
		checkTimestamp(t, c.name, e)
		before, _ := field(e, "Before")
		after, _ := field(e, "After")
		if before.Value != c.wantBefore || after.Value != "```\nafter\n```" {
			t.Errorf("%s: before %q after %q", c.name, before.Value, after.Value)
		}
		if e.Title != "Message edited" || e.Color != ColorYellow || e.Footer == nil || e.Footer.Text != "Message 77" {
			t.Errorf("%s: %+v", c.name, e)
		}
		if !strings.Contains(e.Description, "<#10>") || !strings.Contains(e.Description, "(https://discord.com/channels/1/10/77)") {
			t.Errorf("%s: description %q", c.name, e.Description)
		}
	}
	long := strings.Repeat("z", 5000)
	e := EditEmbed(&store.CachedMessage{Content: long}, store.CachedMessage{Content: long}, "u", at())
	for _, f := range e.Fields {
		if runes(f.Value) > maxFieldValue {
			t.Errorf("field %s is %d runes", f.Name, runes(f.Value))
		}
	}
}

func TestDeleteEmbed(t *testing.T) {
	t.Parallel()
	sent := time.Unix(1_700_000_000, 0)
	id := snowflake.New(sent)
	e := DeleteEmbed(nil, 10, id, at())
	checkTimestamp(t, "uncached", e)
	if e.Description != "In <#10>, sent <t:1700000000:R>. Not in cache." || len(e.Fields) != 0 {
		t.Errorf("uncached: %+v", e)
	}
	if e.Footer == nil || e.Footer.Text != "Message "+id.String() {
		t.Errorf("footer: %+v", e.Footer)
	}

	m := &store.CachedMessage{AuthorID: 5, AuthorTag: "a_b", Content: "bye", CreatedAt: sent}
	e = DeleteEmbed(m, 10, 1, at())
	if e.Description != "<@5> a\\_b (`5`) in <#10>, sent <t:1700000000:R>\n```\nbye\n```" || len(e.Fields) != 0 {
		t.Errorf("cached without attachments: %+v", e)
	}
	m.Attachments = []store.Attachment{{Filename: "x.txt", URL: "u", Size: 2048}}
	m.Content = strings.Repeat("q", 6000)
	e = DeleteEmbed(m, 10, 1, at())
	if names := fieldNames(e); !slices.Equal(names, []string{"Attachments"}) {
		t.Errorf("fields = %v", names)
	}
	if runes(e.Description) > maxDescription {
		t.Errorf("description is %d runes", runes(e.Description))
	}
}

func TestBulkDeleteMessage(t *testing.T) {
	t.Parallel()
	cached := []store.CachedMessage{
		{MessageID: 1, AuthorID: 5, AuthorTag: "a", Content: "one", CreatedAt: time.Unix(0, 0)},
		{MessageID: 2, AuthorID: 6, AuthorTag: "b", Content: "two", CreatedAt: time.Unix(1, 0)},
		{
			MessageID: 3, AuthorID: 6, AuthorTag: "b", Content: "three", CreatedAt: time.Unix(2, 0),
			Attachments: []store.Attachment{{Filename: "f.png", URL: "https://cdn/f.png"}},
		},
	}
	mc := BulkDeleteMessage(100, []snowflake.ID{1, 2, 3, 4}, cached, at())
	if len(mc.Files) != 1 || len(mc.Embeds) != 1 || mc.Files[0].Name != "bulk-delete-100.txt" {
		t.Fatalf("message = %+v", mc)
	}
	e := mc.Embeds[0]
	checkTimestamp(t, "bulk delete", e)
	if e.Description != "4 messages in <#100>, 3 of them cached (transcript attached)." {
		t.Errorf("description = %q", e.Description)
	}
	if authors, _ := field(e, "Authors"); authors.Value != "<@6>: 2\n<@5>: 1\n" {
		t.Errorf("authors, most messages first: %q", authors.Value)
	}

	none := BulkDeleteMessage(100, []snowflake.ID{1}, nil, at())
	if len(none.Files) != 0 || len(none.Embeds[0].Fields) != 0 {
		t.Errorf("nothing cached: no transcript and no authors field: %+v", none)
	}
}

func TestTranscript(t *testing.T) {
	t.Parallel()
	got := Transcript([]store.CachedMessage{
		{AuthorID: 5, AuthorTag: "a", Content: "one", CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))},
		{
			AuthorID: 6, AuthorTag: "b", Content: "", CreatedAt: time.Unix(0, 0),
			Attachments: []store.Attachment{{Filename: "f.png", URL: "https://cdn/f.png"}, {Filename: "g.txt", URL: "https://cdn/g.txt"}},
		},
	})
	want := "[2026-01-02 02:04:05] a (5): one\n" +
		"[1970-01-01 00:00:00] b (6): \n" +
		"    attachment: f.png https://cdn/f.png\n" +
		"    attachment: g.txt https://cdn/g.txt\n"
	if got != want {
		t.Errorf("Transcript =\n%s\nwant\n%s", got, want)
	}
	if Transcript(nil) != "" {
		t.Error("empty transcript")
	}
}

func TestJoinEmbed(t *testing.T) {
	t.Parallel()
	created := time.Unix(1_700_000_000, 0)
	id := snowflake.New(created)
	cases := []struct {
		name      string
		now       time.Time
		bot       bool
		wantColor int
		wantNames []string
	}{
		{"old account", created.Add(365 * 24 * time.Hour), false, ColorGreen, []string{"Account created"}},
		{"exactly seven days", created.Add(NewAccountAge), false, ColorGreen, []string{"Account created"}},
		{
			"just under seven days", created.Add(NewAccountAge - time.Millisecond), false, ColorOrange,
			[]string{"Account created", "New account"},
		},
		{"brand new", created.Add(time.Minute), false, ColorOrange, []string{"Account created", "New account"}},
		{"bot", created.Add(365 * 24 * time.Hour), true, ColorGreen, []string{"Account created", "Bot"}},
	}
	for _, c := range cases {
		e := JoinEmbed(discord.User{ID: id, Username: "n", Discriminator: "0", Bot: c.bot}, c.now)
		if e.Color != c.wantColor || !slices.Equal(fieldNames(e), c.wantNames) {
			t.Errorf("%s: colour %#x fields %v", c.name, e.Color, fieldNames(e))
		}
		if e.Thumbnail == nil || e.Thumbnail.URL == "" {
			t.Errorf("%s: no avatar thumbnail", c.name)
		}
		if e.Timestamp == nil || !e.Timestamp.Equal(c.now) {
			t.Errorf("%s: timestamp %v, want %v", c.name, e.Timestamp, c.now)
		}
	}
}

func TestLeaveEmbed(t *testing.T) {
	t.Parallel()
	u := discord.User{ID: 42, Username: "gone"}
	joined := time.Unix(1_600_000_000, 0)
	cases := []struct {
		name   string
		member discord.Member
		want   []string
	}{
		{"not cached", discord.Member{}, []string{}},
		{"joined only", discord.Member{JoinedAt: &joined}, []string{"Joined"}},
		{"joined and roles", discord.Member{JoinedAt: &joined, RoleIDs: []snowflake.ID{1, 2}}, []string{"Joined", "Roles"}},
	}
	for _, c := range cases {
		e := LeaveEmbed(u, c.member, at())
		checkTimestamp(t, c.name, e)
		if !slices.Equal(fieldNames(e), c.want) {
			t.Errorf("%s: fields %v, want %v", c.name, fieldNames(e), c.want)
		}
		if roles, ok := field(e, "Roles"); ok && roles.Value != "<@&1> <@&2>" {
			t.Errorf("%s: roles %q", c.name, roles.Value)
		}
	}
}

func TestRoleDiff(t *testing.T) {
	t.Parallel()
	ids := func(v ...snowflake.ID) []snowflake.ID { return v }
	cases := []struct {
		name                 string
		before, after        []snowflake.ID
		wantAdded, wantRemov []snowflake.ID
	}{
		{"none", nil, nil, nil, nil},
		{"same, reordered", ids(1, 2), ids(2, 1), nil, nil},
		{"added and removed", ids(1, 2, 3), ids(2, 3, 4), ids(4), ids(1)},
		{"all new", nil, ids(1, 2), ids(1, 2), nil},
		{"all removed", ids(1, 2), nil, nil, ids(1, 2)},
	}
	for _, c := range cases {
		added, removed := RoleDiff(c.before, c.after)
		if !slices.Equal(added, c.wantAdded) || !slices.Equal(removed, c.wantRemov) {
			t.Errorf("%s: added %v removed %v", c.name, added, removed)
		}
	}
}

func ptr(s string) *string { return &s }

func TestMemberUpdateEmbeds(t *testing.T) {
	t.Parallel()
	u := discord.User{ID: 42, Username: "someone"}
	update := func(old, cur discord.Member) []discord.Embed { return MemberUpdateEmbeds(old, cur, at()) }
	member := func(nick, avatar *string, roles ...snowflake.ID) discord.Member {
		return discord.Member{User: u, GuildID: 1, Nick: nick, Avatar: avatar, RoleIDs: roles}
	}
	cases := []struct {
		name     string
		old, cur discord.Member
		want     []string
	}{
		{"uncached old member", discord.Member{}, member(ptr("x"), nil, 1), nil},
		{"nothing changed", member(ptr("a"), ptr("h"), 1, 2), member(ptr("a"), ptr("h"), 2, 1), nil},
		{"nil and empty nick are equal", member(nil, nil, 1), member(ptr(""), nil, 1), nil},
		{"nil and empty avatar are equal", member(nil, ptr(""), 1), member(nil, nil, 1), nil},
		{"nickname", member(ptr("old"), nil), member(ptr("new"), nil), []string{"Nickname changed"}},
		{"nickname cleared", member(ptr("old"), nil), member(nil, nil), []string{"Nickname changed"}},
		{"roles", member(nil, nil, 1), member(nil, nil, 1, 2), []string{"Roles changed"}},
		{"avatar", member(nil, nil), member(nil, ptr("hash")), []string{"Server avatar changed"}},
		{
			"everything", member(ptr("a"), nil, 1), member(ptr("b"), ptr("hash"), 2),
			[]string{"Nickname changed", "Roles changed", "Server avatar changed"},
		},
	}
	for _, c := range cases {
		var titles []string
		for _, e := range update(c.old, c.cur) {
			titles = append(titles, e.Title)
			checkTimestamp(t, c.name, e)
		}
		if !slices.Equal(titles, c.want) {
			t.Errorf("%s: embeds %v, want %v", c.name, titles, c.want)
		}
	}

	nickCleared := update(member(ptr("old_nick"), nil), member(nil, nil))[0]
	if b, _ := field(nickCleared, "Before"); b.Value != `old\_nick` {
		t.Errorf("before = %q", b.Value)
	}
	if a, _ := field(nickCleared, "After"); a.Value != "*(none)*" {
		t.Errorf("after = %q", a.Value)
	}

	roles := update(member(nil, nil, 1, 2), member(nil, nil, 2, 3))[0]
	if !slices.Equal(fieldNames(roles), []string{"Added", "Removed"}) {
		t.Errorf("role fields %v", fieldNames(roles))
	}
	onlyRemoved := update(member(nil, nil, 1, 2), member(nil, nil, 2))[0]
	if r, _ := field(onlyRemoved, "Removed"); !slices.Equal(fieldNames(onlyRemoved), []string{"Removed"}) || r.Value != "<@&1>" {
		t.Errorf("only removed: %+v", onlyRemoved.Fields)
	}

	set := update(member(nil, nil), member(nil, ptr("hash")))[0]
	if set.Thumbnail == nil || !strings.Contains(set.Thumbnail.URL, "hash") || len(set.Fields) != 0 {
		t.Errorf("avatar set: %+v", set)
	}
	removed := update(member(nil, ptr("hash")), member(nil, nil))[0]
	if a, _ := field(removed, "After"); removed.Thumbnail != nil || a.Value != "*(removed)*" {
		t.Errorf("avatar removed: %+v", removed)
	}
}

func auditEntry(action discord.AuditLogEvent, changes ...discord.AuditLogChange) discord.AuditLogEntry {
	target := snowflake.ID(7)
	reason := "spam"
	return discord.AuditLogEntry{
		ID:         snowflake.New(at()),
		TargetID:   &target,
		UserID:     9,
		ActionType: action,
		Reason:     &reason,
		Changes:    changes,
	}
}

func timeoutEdit(tb testing.TB, newValue any) discord.AuditLogChange {
	tb.Helper()
	c := discord.AuditLogChange{Key: discord.AuditLogChangeKeyCommunicationDisabledUntil}
	if newValue != nil {
		raw, err := json.Marshal(newValue)
		if err != nil {
			tb.Fatal(err)
		}
		c.NewValue = raw
	}
	return c
}

func TestParseAuditEntry(t *testing.T) {
	t.Parallel()
	// auditEntry's entries are made at at(); a timeout is "set" when it ends after that.
	future := at().Add(time.Hour).UTC()
	past := at().Add(-time.Hour).UTC()
	noTarget := auditEntry(discord.AuditLogEventMemberBanAdd)
	noTarget.TargetID = nil
	noReason := auditEntry(discord.AuditLogEventMemberKick)
	noReason.Reason = nil
	nickThenTimeout := auditEntry(discord.AuditLogEventMemberUpdate,
		discord.AuditLogChange{Key: discord.AuditLogChangeKeyNick, NewValue: []byte(`"x"`)}, timeoutEdit(t, future))

	cases := []struct {
		name       string
		entry      discord.AuditLogEntry
		wantOK     bool
		wantKind   string
		wantReason string
		wantUntil  *time.Time
	}{
		{"ban", auditEntry(discord.AuditLogEventMemberBanAdd), true, "ban", "spam", nil},
		{"unban", auditEntry(discord.AuditLogEventMemberBanRemove), true, "unban", "spam", nil},
		{"kick without reason", noReason, true, "kick", "", nil},
		{"timeout", auditEntry(discord.AuditLogEventMemberUpdate, timeoutEdit(t, future)), true, "timeout", "spam", &future},
		{"timeout after another change", nickThenTimeout, true, "timeout", "spam", &future},
		{"timeout cleared (null)", auditEntry(discord.AuditLogEventMemberUpdate, timeoutEdit(t, nil)), true, "untimeout", "spam", nil},
		{
			"timeout cleared (explicit null)", auditEntry(discord.AuditLogEventMemberUpdate,
				discord.AuditLogChange{Key: discord.AuditLogChangeKeyCommunicationDisabledUntil, NewValue: []byte("null")}),
			true, "untimeout", "spam", nil,
		},
		{"timeout set in the past", auditEntry(discord.AuditLogEventMemberUpdate, timeoutEdit(t, past)), true, "untimeout", "spam", nil},
		{"nick change", auditEntry(discord.AuditLogEventMemberUpdate,
			discord.AuditLogChange{Key: discord.AuditLogChangeKeyNick, NewValue: []byte(`"x"`)}), false, "", "", nil},
		{"member update without changes", auditEntry(discord.AuditLogEventMemberUpdate), false, "", "", nil},
		{"channel create", auditEntry(discord.AuditLogEventChannelCreate), false, "", "", nil},
		{"no target", noTarget, false, "", "", nil},
	}
	for _, c := range cases {
		a, ok := ParseAuditEntry(c.entry)
		if ok != c.wantOK || a.Kind != c.wantKind || a.Reason != c.wantReason {
			t.Errorf("%s: got %+v ok=%v", c.name, a, ok)
			continue
		}
		if ok && (a.TargetID != 7 || a.ModeratorID != 9) {
			t.Errorf("%s: target %d moderator %d", c.name, a.TargetID, a.ModeratorID)
		}
		if (a.Until == nil) != (c.wantUntil == nil) || (a.Until != nil && !a.Until.Equal(*c.wantUntil)) {
			t.Errorf("%s: until %v, want %v", c.name, a.Until, c.wantUntil)
		}
	}
}

func TestModActionEmbed(t *testing.T) {
	t.Parallel()
	until := time.Unix(1_700_000_000, 0)
	cases := []struct {
		name       string
		action     ModAction
		wantTitle  string
		wantColor  int
		wantFields []string
	}{
		{"ban", ModAction{Kind: "ban", Reason: "spam"}, "Member banned", ColorRed, []string{"Member", "Moderator", "Reason"}},
		{"unban", ModAction{Kind: "unban"}, "Member unbanned", ColorGreen, []string{"Member", "Moderator", "Reason"}},
		{"kick", ModAction{Kind: "kick"}, "Member kicked", ColorOrange, []string{"Member", "Moderator", "Reason"}},
		{
			"timeout",
			ModAction{Kind: "timeout", Until: &until},
			"Member timed out", ColorOrange,
			[]string{"Member", "Moderator", "Reason", "Until"},
		},
		{"untimeout", ModAction{Kind: "untimeout"}, "Timeout removed", ColorGreen, []string{"Member", "Moderator", "Reason"}},
	}
	for _, c := range cases {
		c.action.TargetID, c.action.ModeratorID = 7, 9
		e := ModActionEmbed(c.action, "t_name", at())
		if e.Title != c.wantTitle || e.Color != c.wantColor || !slices.Equal(fieldNames(e), c.wantFields) {
			t.Errorf("%s: %q %#x %v", c.name, e.Title, e.Color, fieldNames(e))
		}
		checkTimestamp(t, c.name, e)
		member, _ := field(e, "Member")
		mod, _ := field(e, "Moderator")
		reason, _ := field(e, "Reason")
		wantReason := c.action.Reason
		if wantReason == "" {
			wantReason = "*(no reason)*"
		}
		if member.Value != "<@7> t\\_name (`7`)" || mod.Value != "<@9>" || reason.Value != wantReason {
			t.Errorf("%s: member %q moderator %q reason %q", c.name, member.Value, mod.Value, reason.Value)
		}
	}
	long := ModActionEmbed(ModAction{Kind: "ban", Reason: strings.Repeat("r", 2000)}, "", at())
	if r, _ := field(long, "Reason"); runes(r.Value) > maxFieldValue {
		t.Errorf("reason is %d runes", runes(r.Value))
	}
	timeout := ModActionEmbed(ModAction{Kind: "timeout", Until: &until}, "", at())
	if u, _ := field(timeout, "Until"); u.Value != "<t:1700000000:f> (<t:1700000000:R>)" {
		t.Errorf("until = %q", u.Value)
	}
}

func TestChannelsString(t *testing.T) {
	t.Parallel()
	c := Channels{Messages: 1, Members: 2, MemberUpdates: 3, Mod: 4}
	if got := c.String(); got != "messages=1 members=2 member_updates=3 mod=4" {
		t.Errorf("String() = %q", got)
	}
}
