package discordtest

import (
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/gwext"
)

// Builders shaped like what disgo dispatches for each gateway event. A message whose GuildID
// is nil gets GuildID, as Discord sends it on guild messages.

// GuildMessage returns the MESSAGE_CREATE event for m.
func GuildMessage(c *bot.Client, m discord.Message) *events.GuildMessageCreate {
	return &events.GuildMessageCreate{GenericGuildMessage: genericMessage(c, m)}
}

// GuildMessageUpdate returns the MESSAGE_UPDATE event for m. old is what disgo's message cache
// held; the bot runs with that cache off, so it is usually zero.
func GuildMessageUpdate(c *bot.Client, m, old discord.Message) *events.GuildMessageUpdate {
	return &events.GuildMessageUpdate{GenericGuildMessage: genericMessage(c, m), OldMessage: old}
}

// GuildMessageDelete returns the MESSAGE_DELETE event for a message in guildID. With disgo's
// message cache off, the event carries no message, only its IDs.
func GuildMessageDelete(c *bot.Client, guildID, channelID, messageID snowflake.ID) *events.GuildMessageDelete {
	return &events.GuildMessageDelete{GenericGuildMessage: &events.GenericGuildMessage{
		GenericEvent: events.NewGenericEvent(c, 0, 0),
		MessageID:    messageID,
		ChannelID:    channelID,
		GuildID:      guildID,
	}}
}

// BulkDelete returns the bulk-delete event gwext dispatches for MESSAGE_DELETE_BULK.
func BulkDelete(c *bot.Client, guildID, channelID snowflake.ID, ids ...snowflake.ID) *gwext.GuildMessageDeleteBulk {
	return &gwext.GuildMessageDeleteBulk{
		GenericEvent: events.NewGenericEvent(c, 0, 0),
		MessageIDs:   ids,
		ChannelID:    channelID,
		GuildID:      guildID,
	}
}

// MemberJoin returns the GUILD_MEMBER_ADD event for m in guildID.
func MemberJoin(c *bot.Client, guildID snowflake.ID, m discord.Member) *events.GuildMemberJoin {
	m.GuildID = guildID
	return &events.GuildMemberJoin{GenericGuildMember: &events.GenericGuildMember{
		GenericEvent: events.NewGenericEvent(c, 0, 0), GuildID: guildID, Member: m,
	}}
}

// MemberLeave returns the GUILD_MEMBER_REMOVE event for u; member is the cached member, zero
// if it wasn't cached.
func MemberLeave(c *bot.Client, guildID snowflake.ID, u discord.User, member discord.Member) *events.GuildMemberLeave {
	return &events.GuildMemberLeave{GenericEvent: events.NewGenericEvent(c, 0, 0), GuildID: guildID, User: u, Member: member}
}

// MemberUpdate returns the GUILD_MEMBER_UPDATE event from old (the cached member, zero if it
// wasn't cached) to cur.
func MemberUpdate(c *bot.Client, guildID snowflake.ID, old, cur discord.Member) *events.GuildMemberUpdate {
	cur.GuildID = guildID
	return &events.GuildMemberUpdate{
		GenericGuildMember: &events.GenericGuildMember{
			GenericEvent: events.NewGenericEvent(c, 0, 0), GuildID: guildID, Member: cur,
		},
		OldMember: old,
	}
}

// AuditLogEntry returns the GUILD_AUDIT_LOG_ENTRY_CREATE event for entry.
func AuditLogEntry(c *bot.Client, guildID snowflake.ID, entry discord.AuditLogEntry) *events.GuildAuditLogEntryCreate {
	return &events.GuildAuditLogEntryCreate{
		GenericGuild:  &events.GenericGuild{GenericEvent: events.NewGenericEvent(c, 0, 0), GuildID: guildID},
		AuditLogEntry: entry,
	}
}

func genericMessage(c *bot.Client, m discord.Message) *events.GenericGuildMessage {
	if m.GuildID == nil {
		id := GuildID
		m.GuildID = &id
	}
	return &events.GenericGuildMessage{
		GenericEvent: events.NewGenericEvent(c, 0, 0),
		MessageID:    m.ID,
		Message:      m,
		ChannelID:    m.ChannelID,
		GuildID:      *m.GuildID,
	}
}
