package modlog

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/keiyoushi-bot/internal/store"
)

// Embed colours.
const (
	ColorRed    = 0xE74C3C
	ColorOrange = 0xE67E22
	ColorYellow = 0xF1C40F
	ColorGreen  = 0x2ECC71
	ColorBlue   = 0x3498DB
	ColorGrey   = 0x95A5A6
)

// Discord embed limits.
const (
	maxDescription = 4096
	maxFieldValue  = 1024
)

// NewAccountAge flags joins from accounts younger than this.
const NewAccountAge = 7 * 24 * time.Hour

// Truncate cuts s to at most n runes, marking the cut.
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// Quote renders user text inside a code block, safe against breaking out of it.
func Quote(s string, limit int) string {
	if s == "" {
		return "*(no text)*"
	}
	s = strings.ReplaceAll(s, "```", "`\u200b``")
	return "```\n" + Truncate(s, limit-8) + "\n```"
}

// Relative is Discord's relative timestamp markup.
func Relative(t time.Time) string { return fmt.Sprintf("<t:%d:R>", t.Unix()) }

// Full is Discord's long date-time markup.
func Full(t time.Time) string { return fmt.Sprintf("<t:%d:f>", t.Unix()) }

func userLine(id snowflake.ID, name string) string {
	if name == "" {
		return fmt.Sprintf("<@%d> (`%d`)", id, id)
	}
	return fmt.Sprintf("<@%d> %s (`%d`)", id, discordEscape(name), id)
}

func discordEscape(s string) string {
	r := strings.NewReplacer("*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, ">", `\>`)
	return r.Replace(s)
}

func attachmentLines(atts []store.Attachment) string {
	var b strings.Builder
	for _, a := range atts {
		fmt.Fprintf(&b, "[%s](%s) (%s)\n", discordEscape(a.Filename), a.URL, humanSize(a.Size))
	}
	return Truncate(b.String(), maxFieldValue)
}

func humanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// EditEmbed logs an edited message, cur being its new state. old is nil when the message
// wasn't cached.
func EditEmbed(old *store.CachedMessage, cur store.CachedMessage, jumpURL string, now time.Time) discord.Embed {
	before := "*(not in cache)*"
	if old != nil {
		before = Quote(old.Content, maxFieldValue)
	}
	return discord.NewEmbed().
		WithTitle("Message edited").
		WithColor(ColorYellow).
		WithDescription(fmt.Sprintf("%s in <#%d> · [jump](%s)", userLine(cur.AuthorID, cur.AuthorTag), cur.ChannelID, jumpURL)).
		AddField("Before", before, false).
		AddField("After", Quote(cur.Content, maxFieldValue), false).
		WithFooterText(fmt.Sprintf("Message %d", cur.MessageID)).
		WithTimestamp(now)
}

// DeleteEmbed logs a deleted message. m is nil when it wasn't cached.
func DeleteEmbed(m *store.CachedMessage, channelID, messageID snowflake.ID, now time.Time) discord.Embed {
	e := discord.NewEmbed().
		WithTitle("Message deleted").
		WithColor(ColorRed).
		WithFooterText(fmt.Sprintf("Message %d", messageID)).
		WithTimestamp(now)
	if m == nil {
		return e.WithDescription(fmt.Sprintf("In <#%d>, sent %s. Not in cache.", channelID, Relative(messageID.Time())))
	}
	e = e.WithDescription(fmt.Sprintf("%s in <#%d>, sent %s\n%s",
		userLine(m.AuthorID, m.AuthorTag), channelID, Relative(m.CreatedAt), Quote(m.Content, maxDescription-200)))
	if len(m.Attachments) > 0 {
		e = e.AddField("Attachments", attachmentLines(m.Attachments), false)
	}
	return e
}

// BulkDeleteMessage logs a bulk delete with a transcript file of what was cached.
func BulkDeleteMessage(channelID snowflake.ID, ids []snowflake.ID, cached []store.CachedMessage, now time.Time) discord.MessageCreate {
	e := discord.NewEmbed().
		WithTitle("Messages bulk deleted").
		WithColor(ColorRed).
		WithDescription(fmt.Sprintf("%d messages in <#%d>, %d of them cached (transcript attached).",
			len(ids), channelID, len(cached))).
		WithTimestamp(now)
	authors := map[snowflake.ID]int{}
	for i := range cached {
		authors[cached[i].AuthorID]++
	}
	if len(authors) > 0 {
		ids := make([]snowflake.ID, 0, len(authors))
		for id := range authors {
			ids = append(ids, id)
		}
		slices.SortFunc(ids, func(a, b snowflake.ID) int { return authors[b] - authors[a] })
		var b strings.Builder
		for _, id := range ids {
			fmt.Fprintf(&b, "<@%d>: %d\n", id, authors[id])
		}
		e = e.AddField("Authors", Truncate(b.String(), maxFieldValue), false)
	}
	mc := discord.NewMessageCreate().WithEmbeds(e)
	if len(cached) > 0 {
		mc.Files = []*discord.File{discord.NewFile(
			fmt.Sprintf("bulk-delete-%d.txt", channelID), "", strings.NewReader(Transcript(cached)),
		)}
	}
	return mc
}

// Transcript renders cached messages as plain text, one block per message.
func Transcript(msgs []store.CachedMessage) string {
	var b strings.Builder
	for i := range msgs {
		m := &msgs[i]
		fmt.Fprintf(&b, "[%s] %s (%d): %s\n", m.CreatedAt.UTC().Format(time.DateTime), m.AuthorTag, m.AuthorID, m.Content)
		for _, a := range m.Attachments {
			fmt.Fprintf(&b, "    attachment: %s %s\n", a.Filename, a.URL)
		}
	}
	return b.String()
}

// JoinEmbed logs a member joining.
func JoinEmbed(u discord.User, now time.Time) discord.Embed {
	created := u.ID.Time()
	e := discord.NewEmbed().
		WithTitle("Member joined").
		WithColor(ColorGreen).
		WithDescription(userLine(u.ID, u.Username)).
		WithThumbnail(u.EffectiveAvatarURL()).
		AddField("Account created", fmt.Sprintf("%s (%s)", Full(created), Relative(created)), false).
		WithTimestamp(now)
	if now.Sub(created) < NewAccountAge {
		e = e.WithColor(ColorOrange).AddField("New account", "Created less than 7 days ago", false)
	}
	if u.Bot {
		e = e.AddField("Bot", "yes", true)
	}
	return e
}

// LeaveEmbed logs a member leaving (or being kicked/banned). member may be zero if not cached.
func LeaveEmbed(u discord.User, member discord.Member, now time.Time) discord.Embed {
	e := discord.NewEmbed().
		WithTitle("Member left").
		WithColor(ColorGrey).
		WithDescription(userLine(u.ID, u.Username)).
		WithThumbnail(u.EffectiveAvatarURL()).
		WithTimestamp(now)
	if member.JoinedAt != nil {
		e = e.AddField("Joined", fmt.Sprintf("%s (%s)", Full(*member.JoinedAt), Relative(*member.JoinedAt)), false)
	}
	if len(member.RoleIDs) > 0 {
		e = e.AddField("Roles", Truncate(roleMentions(member.RoleIDs), maxFieldValue), false)
	}
	return e
}

func roleMentions(ids []snowflake.ID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("<@&%d>", id)
	}
	return strings.Join(parts, " ")
}

// RoleDiff returns roles in after but not before, and roles in before but not after.
func RoleDiff(before, after []snowflake.ID) (added, removed []snowflake.ID) {
	for _, r := range after {
		if !slices.Contains(before, r) {
			added = append(added, r)
		}
	}
	for _, r := range before {
		if !slices.Contains(after, r) {
			removed = append(removed, r)
		}
	}
	return added, removed
}

func nick(p *string) string {
	if p == nil || *p == "" {
		return "*(none)*"
	}
	return discordEscape(*p)
}

func strPtrEq(a, b *string) bool {
	if a == nil || b == nil {
		return (a == nil || *a == "") && (b == nil || *b == "")
	}
	return *a == *b
}

// MemberUpdateEmbeds returns one embed per kind of change between old and cur (nickname,
// roles, server avatar). old must be a cached member; a zero old yields nothing.
func MemberUpdateEmbeds(old, cur discord.Member, now time.Time) []discord.Embed {
	if old.User.ID == 0 {
		return nil
	}
	who := userLine(cur.User.ID, cur.User.Username)
	var out []discord.Embed
	if !strPtrEq(old.Nick, cur.Nick) {
		out = append(out, discord.NewEmbed().
			WithTitle("Nickname changed").
			WithColor(ColorBlue).
			WithDescription(who).
			AddField("Before", nick(old.Nick), true).
			AddField("After", nick(cur.Nick), true).
			WithTimestamp(now))
	}
	if added, removed := RoleDiff(old.RoleIDs, cur.RoleIDs); len(added)+len(removed) > 0 {
		e := discord.NewEmbed().WithTitle("Roles changed").WithColor(ColorBlue).WithDescription(who).WithTimestamp(now)
		if len(added) > 0 {
			e = e.AddField("Added", Truncate(roleMentions(added), maxFieldValue), false)
		}
		if len(removed) > 0 {
			e = e.AddField("Removed", Truncate(roleMentions(removed), maxFieldValue), false)
		}
		out = append(out, e)
	}
	if !strPtrEq(old.Avatar, cur.Avatar) {
		e := discord.NewEmbed().WithTitle("Server avatar changed").WithColor(ColorBlue).WithDescription(who).WithTimestamp(now)
		if u := cur.AvatarURL(); u != nil {
			e = e.WithThumbnail(*u)
		} else {
			e = e.AddField("After", "*(removed)*", false)
		}
		out = append(out, e)
	}
	return out
}

// ModAction is a moderation action read from an audit log entry.
type ModAction struct {
	Kind        string // ban, unban, kick, timeout, untimeout
	TargetID    snowflake.ID
	ModeratorID snowflake.ID
	Reason      string
	Until       *time.Time // timeout end
}

// ParseAuditEntry extracts a moderation action from an audit log entry; ok is false for
// entries that aren't one.
func ParseAuditEntry(e discord.AuditLogEntry) (ModAction, bool) {
	if e.TargetID == nil {
		return ModAction{}, false
	}
	a := ModAction{TargetID: *e.TargetID, ModeratorID: e.UserID}
	if e.Reason != nil {
		a.Reason = *e.Reason
	}
	switch e.ActionType {
	case discord.AuditLogEventMemberBanAdd:
		a.Kind = "ban"
	case discord.AuditLogEventMemberBanRemove:
		a.Kind = "unban"
	case discord.AuditLogEventMemberKick:
		a.Kind = "kick"
	case discord.AuditLogEventMemberUpdate:
		kind, until, ok := timeoutChange(e)
		if !ok {
			return ModAction{}, false
		}
		a.Kind, a.Until = kind, until
		return a, true
	default:
		return ModAction{}, false
	}
	return a, true
}

// timeoutChange reads a member update entry's timeout change: "timeout" with its end when
// the new value lies after the entry was made, otherwise "untimeout". ok is false when the
// entry doesn't change the timeout.
func timeoutChange(e discord.AuditLogEntry) (kind string, until *time.Time, ok bool) {
	for _, c := range e.Changes {
		if c.Key != discord.AuditLogChangeKeyCommunicationDisabledUntil {
			continue
		}
		if len(c.NewValue) > 0 && string(c.NewValue) != "null" {
			var t time.Time
			if err := c.UnmarshalNewValue(&t); err == nil {
				until = &t
			}
		}
		if until != nil && until.After(e.ID.Time()) {
			return "timeout", until, true
		}
		return "untimeout", nil, true
	}
	return "", nil, false
}

// ModActionEmbed logs a moderation action. targetName may be empty.
func ModActionEmbed(a ModAction, targetName string, now time.Time) discord.Embed {
	titles := map[string]string{
		"ban": "Member banned", "unban": "Member unbanned", "kick": "Member kicked",
		"timeout": "Member timed out", "untimeout": "Timeout removed",
	}
	colors := map[string]int{
		"ban": ColorRed, "unban": ColorGreen, "kick": ColorOrange, "timeout": ColorOrange, "untimeout": ColorGreen,
	}
	reason := a.Reason
	if reason == "" {
		reason = "*(no reason)*"
	}
	e := discord.NewEmbed().
		WithTitle(titles[a.Kind]).
		WithColor(colors[a.Kind]).
		AddField("Member", userLine(a.TargetID, targetName), false).
		AddField("Moderator", fmt.Sprintf("<@%d>", a.ModeratorID), true).
		AddField("Reason", Truncate(reason, maxFieldValue), false).
		WithTimestamp(now)
	if a.Until != nil {
		e = e.AddField("Until", fmt.Sprintf("%s (%s)", Full(*a.Until), Relative(*a.Until)), true)
	}
	return e
}
