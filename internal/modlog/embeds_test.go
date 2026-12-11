package modlog

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/keiyoushi-bot/internal/store"
)

func TestTruncate(t *testing.T) {
	if got := Truncate("héllo", 10); got != "héllo" {
		t.Errorf("short: %q", got)
	}
	if got := Truncate("héllo world", 5); got != "héll…" || len([]rune(got)) != 5 {
		t.Errorf("long: %q", got)
	}
}

func TestQuoteCannotEscape(t *testing.T) {
	q := Quote("a```b", 100)
	if strings.Count(q, "```") != 2 {
		t.Errorf("inner fence not broken: %q", q)
	}
	if Quote("", 100) != "*(no text)*" {
		t.Error("empty text")
	}
	if n := len([]rune(Quote(strings.Repeat("x", 5000), 1024))); n > 1024 {
		t.Errorf("quote is %d runes, limit 1024", n)
	}
}

func TestRoleDiff(t *testing.T) {
	added, removed := RoleDiff([]snowflake.ID{1, 2, 3}, []snowflake.ID{2, 3, 4})
	if len(added) != 1 || added[0] != 4 || len(removed) != 1 || removed[0] != 1 {
		t.Errorf("added %v removed %v", added, removed)
	}
}

func ptr(s string) *string { return &s }

func TestMemberUpdateEmbeds(t *testing.T) {
	u := discord.User{ID: 42, Username: "someone"}
	old := discord.Member{User: u, Nick: ptr("old"), RoleIDs: []snowflake.ID{1}}
	now := discord.Member{User: u, Nick: ptr("new"), RoleIDs: []snowflake.ID{1, 2}}
	embeds := MemberUpdateEmbeds(old, now)
	if len(embeds) != 2 || embeds[0].Title != "Nickname changed" || embeds[1].Title != "Roles changed" {
		t.Fatalf("embeds = %+v", embeds)
	}
	if len(MemberUpdateEmbeds(discord.Member{}, now)) != 0 {
		t.Error("uncached old member must not produce a diff")
	}
	same := discord.Member{User: u, Nick: ptr(""), RoleIDs: []snowflake.ID{1}}
	if e := MemberUpdateEmbeds(discord.Member{User: u, RoleIDs: []snowflake.ID{1}}, same); len(e) != 0 {
		t.Errorf("nil and empty nick are the same: %+v", e)
	}
}

func TestJoinEmbedFlagsNewAccounts(t *testing.T) {
	now := time.Now()
	fresh := discord.User{ID: snowflake.New(now.Add(-time.Hour)), Username: "fresh"}
	old := discord.User{ID: snowflake.New(now.Add(-365 * 24 * time.Hour)), Username: "old"}
	if e := JoinEmbed(fresh, now); e.Color != ColorOrange {
		t.Error("new account not flagged")
	}
	if e := JoinEmbed(old, now); e.Color != ColorGreen {
		t.Error("old account flagged")
	}
}

func auditEntry(action discord.AuditLogEvent, changes ...discord.AuditLogChange) discord.AuditLogEntry {
	target := snowflake.ID(7)
	reason := "spam"
	return discord.AuditLogEntry{
		ID:         snowflake.New(time.Now()),
		TargetID:   &target,
		UserID:     9,
		ActionType: action,
		Reason:     &reason,
		Changes:    changes,
	}
}

func TestParseAuditEntry(t *testing.T) {
	a, ok := ParseAuditEntry(auditEntry(discord.AuditLogEventMemberBanAdd))
	if !ok || a.Kind != "ban" || a.TargetID != 7 || a.ModeratorID != 9 || a.Reason != "spam" {
		t.Errorf("ban: %+v %v", a, ok)
	}
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	raw, _ := json.Marshal(until)
	a, ok = ParseAuditEntry(auditEntry(discord.AuditLogEventMemberUpdate,
		discord.AuditLogChange{Key: discord.AuditLogChangeKeyCommunicationDisabledUntil, NewValue: raw}))
	if !ok || a.Kind != "timeout" || a.Until == nil || !a.Until.Equal(until) {
		t.Errorf("timeout: %+v %v", a, ok)
	}
	a, ok = ParseAuditEntry(auditEntry(discord.AuditLogEventMemberUpdate,
		discord.AuditLogChange{Key: discord.AuditLogChangeKeyCommunicationDisabledUntil, OldValue: raw}))
	if !ok || a.Kind != "untimeout" {
		t.Errorf("untimeout: %+v %v", a, ok)
	}
	if _, ok := ParseAuditEntry(auditEntry(discord.AuditLogEventMemberUpdate,
		discord.AuditLogChange{Key: discord.AuditLogChangeKeyNick, NewValue: []byte(`"x"`)})); ok {
		t.Error("nick change is not a mod action")
	}
	if _, ok := ParseAuditEntry(auditEntry(discord.AuditLogEventChannelCreate)); ok {
		t.Error("channel create is not a mod action")
	}
}

func TestBulkDeleteMessage(t *testing.T) {
	cached := []store.CachedMessage{
		{MessageID: 1, AuthorID: 5, AuthorTag: "a", Content: "one", CreatedAt: time.Unix(0, 0)},
		{MessageID: 2, AuthorID: 5, AuthorTag: "a", Content: "two", CreatedAt: time.Unix(1, 0),
			Attachments: []store.Attachment{{Filename: "f.png", URL: "https://cdn/f.png"}}},
	}
	mc := BulkDeleteMessage(100, []snowflake.ID{1, 2, 3}, cached)
	if len(mc.Files) != 1 || len(mc.Embeds) != 1 {
		t.Fatalf("message = %+v", mc)
	}
	if !strings.Contains(mc.Embeds[0].Description, "3 messages") || !strings.Contains(mc.Embeds[0].Description, "2 of them cached") {
		t.Errorf("description = %q", mc.Embeds[0].Description)
	}
	tr := Transcript(cached)
	if !strings.Contains(tr, "a (5): two") || !strings.Contains(tr, "attachment: f.png https://cdn/f.png") {
		t.Errorf("transcript = %q", tr)
	}
	if mc := BulkDeleteMessage(100, []snowflake.ID{1}, nil); len(mc.Files) != 0 {
		t.Error("no transcript without cached messages")
	}
}

func TestDeleteEmbed(t *testing.T) {
	e := DeleteEmbed(nil, 10, snowflake.New(time.Now()))
	if !strings.Contains(e.Description, "Not in cache") {
		t.Errorf("uncached: %q", e.Description)
	}
	m := &store.CachedMessage{AuthorID: 5, AuthorTag: "a_b", Content: "bye", CreatedAt: time.Now(),
		Attachments: []store.Attachment{{Filename: "x.txt", URL: "u", Size: 2048}}}
	e = DeleteEmbed(m, 10, 1)
	if !strings.Contains(e.Description, "bye") || !strings.Contains(e.Description, `a\_b`) || len(e.Fields) != 1 {
		t.Errorf("cached: %+v", e)
	}
}
