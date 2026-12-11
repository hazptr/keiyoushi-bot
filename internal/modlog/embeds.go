package modlog

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/discordfmt"
)

// Discord embed limits.
const (
	maxDescription = 4096
	maxFieldValue  = 1024
)

// NewAccountAge flags joins from accounts younger than this.
const NewAccountAge = 7 * 24 * time.Hour

func attachmentLines(atts []Attachment) string {
	var b strings.Builder
	for _, a := range atts {
		fmt.Fprintf(&b, "[%s](%s) (%s)\n", discordfmt.Escape(a.Filename), a.URL, humanSize(a.Size))
	}
	return discordfmt.Truncate(b.String(), maxFieldValue)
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
func EditEmbed(old *CachedMessage, cur CachedMessage, jumpURL string, now time.Time) discord.Embed {
	before := "*(not in cache)*"
	if old != nil {
		before = discordfmt.Quote(old.Content, maxFieldValue)
	}
	return discord.NewEmbed().
		WithTitle("Message edited").
		WithColor(discordfmt.ColorYellow).
		WithDescription(fmt.Sprintf("%s in <#%d> · [jump](%s)", discordfmt.UserLine(cur.AuthorID, cur.AuthorTag), cur.ChannelID, jumpURL)).
		AddField("Before", before, false).
		AddField("After", discordfmt.Quote(cur.Content, maxFieldValue), false).
		WithFooterText(fmt.Sprintf("Message %d", cur.MessageID)).
		WithTimestamp(now)
}

// DeleteEmbed logs a deleted message. m is nil when it wasn't cached.
func DeleteEmbed(m *CachedMessage, channelID, messageID snowflake.ID, now time.Time) discord.Embed {
	e := discord.NewEmbed().
		WithTitle("Message deleted").
		WithColor(discordfmt.ColorRed).
		WithFooterText(fmt.Sprintf("Message %d", messageID)).
		WithTimestamp(now)
	if m == nil {
		return e.WithDescription(fmt.Sprintf("In <#%d>, sent %s. Not in cache.", channelID, discordfmt.Relative(messageID.Time())))
	}
	e = e.WithDescription(fmt.Sprintf("%s in <#%d>, sent %s\n%s",
		discordfmt.UserLine(m.AuthorID, m.AuthorTag), channelID, discordfmt.Relative(m.CreatedAt), discordfmt.Quote(m.Content, maxDescription-200)))
	if len(m.Attachments) > 0 {
		e = e.AddField("Attachments", attachmentLines(m.Attachments), false)
	}
	return e
}

// BulkDeleteMessage logs a bulk delete with a transcript file of what was cached.
func BulkDeleteMessage(channelID snowflake.ID, ids []snowflake.ID, cached []CachedMessage, now time.Time) discord.MessageCreate {
	e := discord.NewEmbed().
		WithTitle("Messages bulk deleted").
		WithColor(discordfmt.ColorRed).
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
		e = e.AddField("Authors", discordfmt.Truncate(b.String(), maxFieldValue), false)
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
func Transcript(msgs []CachedMessage) string {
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
		WithColor(discordfmt.ColorGreen).
		WithDescription(discordfmt.UserLine(u.ID, u.Username)).
		WithThumbnail(u.EffectiveAvatarURL()).
		AddField("Account created", fmt.Sprintf("%s (%s)", discordfmt.Full(created), discordfmt.Relative(created)), false).
		WithTimestamp(now)
	if now.Sub(created) < NewAccountAge {
		e = e.WithColor(discordfmt.ColorOrange).AddField("New account", "Created less than 7 days ago", false)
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
		WithColor(discordfmt.ColorGrey).
		WithDescription(discordfmt.UserLine(u.ID, u.Username)).
		WithThumbnail(u.EffectiveAvatarURL()).
		WithTimestamp(now)
	if member.JoinedAt != nil {
		e = e.AddField("Joined", fmt.Sprintf("%s (%s)", discordfmt.Full(*member.JoinedAt), discordfmt.Relative(*member.JoinedAt)), false)
	}
	if len(member.RoleIDs) > 0 {
		e = e.AddField("Roles", discordfmt.Truncate(roleMentions(member.RoleIDs), maxFieldValue), false)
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
	return discordfmt.Escape(*p)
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
	who := discordfmt.UserLine(cur.User.ID, cur.User.Username)
	var out []discord.Embed
	if !strPtrEq(old.Nick, cur.Nick) {
		out = append(out, discord.NewEmbed().
			WithTitle("Nickname changed").
			WithColor(discordfmt.ColorBlue).
			WithDescription(who).
			AddField("Before", nick(old.Nick), true).
			AddField("After", nick(cur.Nick), true).
			WithTimestamp(now))
	}
	if added, removed := RoleDiff(old.RoleIDs, cur.RoleIDs); len(added)+len(removed) > 0 {
		e := discord.NewEmbed().WithTitle("Roles changed").WithColor(discordfmt.ColorBlue).WithDescription(who).WithTimestamp(now)
		if len(added) > 0 {
			e = e.AddField("Added", discordfmt.Truncate(roleMentions(added), maxFieldValue), false)
		}
		if len(removed) > 0 {
			e = e.AddField("Removed", discordfmt.Truncate(roleMentions(removed), maxFieldValue), false)
		}
		out = append(out, e)
	}
	if !strPtrEq(old.Avatar, cur.Avatar) {
		e := discord.NewEmbed().WithTitle("Server avatar changed").WithColor(discordfmt.ColorBlue).WithDescription(who).WithTimestamp(now)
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
		"ban": discordfmt.ColorRed, "unban": discordfmt.ColorGreen, "kick": discordfmt.ColorOrange, "timeout": discordfmt.ColorOrange, "untimeout": discordfmt.ColorGreen,
	}
	reason := discordfmt.Truncate(discordfmt.Escape(a.Reason), maxFieldValue)
	if reason == "" {
		reason = "*(no reason)*"
	}
	e := discord.NewEmbed().
		WithTitle(titles[a.Kind]).
		WithColor(colors[a.Kind]).
		AddField("Member", discordfmt.UserLine(a.TargetID, targetName), false).
		AddField("Moderator", fmt.Sprintf("<@%d>", a.ModeratorID), true).
		AddField("Reason", reason, false).
		WithTimestamp(now)
	if a.Until != nil {
		e = e.AddField("Until", fmt.Sprintf("%s (%s)", discordfmt.Full(*a.Until), discordfmt.Relative(*a.Until)), true)
	}
	return e
}
