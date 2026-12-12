package cases

import (
	"github.com/disgoorg/disgo/discord"

	"github.com/hazptr/kei-kun/internal/discordfmt"
)

// maxReason bounds the reason as an embed shows it (Discord's field limit is 1024).
const maxReason = 1024

// ActionLabel names a case's action for people: "warning", "temporary ban". An action it
// doesn't know is shown as stored.
func ActionLabel(action string) string {
	if l, ok := actionLabels()[action]; ok {
		return l
	}
	return action
}

// actionColor is the embed colour of an action: red for bans, orange for kicks and timeouts,
// yellow for warnings, green for lifting one, grey for notes.
func actionColor(action string) int {
	switch action {
	case "ban", "tempban", "softban":
		return discordfmt.ColorRed
	case "kick", "timeout":
		return discordfmt.ColorOrange
	case "warn":
		return discordfmt.ColorYellow
	case "unban", "untimeout":
		return discordfmt.ColorGreen
	default:
		return discordfmt.ColorGrey
	}
}

// sourceLabel names where a case came from, "" for a slash command (the common case).
func sourceLabel(source string) string {
	switch source {
	case "antispam":
		return sourceAntispam
	case "audit":
		return sourceAuditLog
	default:
		return ""
	}
}

// Title is a case's one-line name: "Case 42: warning".
func Title(c Case) string {
	return msgTitle(c.Number, ActionLabel(c.Action))
}

// ReasonText is a case's reason as embeds show it: escaped, at most n runes, "None" if empty.
func ReasonText(c Case, n int) string {
	if c.Reason == "" {
		return valueNoReason
	}
	return discordfmt.Truncate(discordfmt.Escape(c.Reason), n)
}

// Embed is a case as its mod-log post and /case show it: title, member, moderator, where it came
// from, when it expires, the reason and its last edit, the time it was opened. It reads nothing
// but c, so the same case always gives the same embed.
func Embed(c Case) discord.Embed {
	e := discord.NewEmbed().
		WithTitle(Title(c)).
		WithColor(actionColor(c.Action)).
		AddField(fieldMember, discordfmt.UserLine(c.TargetID, ""), true).
		AddField(fieldModerator, discordfmt.UserLine(c.ModeratorID, ""), true)
	if src := sourceLabel(c.Source); src != "" {
		e = e.AddField(fieldSource, src, true)
	}
	if c.ExpiresAt != nil {
		e = e.AddField(fieldExpires, msgExpires(*c.ExpiresAt), true)
	}
	if !c.Active {
		e = e.AddField(fieldActive, valueInactive, true)
	}
	e = e.AddField(fieldReason, ReasonText(c, maxReason), false)
	if c.ReasonEditedAt != nil {
		e = e.AddField(fieldReasonEdited, msgReasonEdited(c.ReasonEditedBy, *c.ReasonEditedAt), false)
	}
	return e.WithTimestamp(c.CreatedAt)
}
