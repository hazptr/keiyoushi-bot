package host

import (
	"reflect"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/gwext"
)

// eventInfo is what the host knows about a supported gateway event.
type eventInfo struct {
	name   string
	intent gateway.Intents
	guild  func(bot.Event) snowflake.ID
}

// supportedEvents is the table of events modules may subscribe to: type, guild accessor and
// the intent that delivers it. A new event is a new row.
func supportedEvents() map[reflect.Type]eventInfo {
	t := make(map[reflect.Type]eventInfo)
	add(t, "GuildMessageCreate", gateway.IntentGuildMessages,
		func(e *events.GuildMessageCreate) snowflake.ID { return e.GuildID })
	add(t, "GuildMessageUpdate", gateway.IntentGuildMessages,
		func(e *events.GuildMessageUpdate) snowflake.ID { return e.GuildID })
	add(t, "GuildMessageDelete", gateway.IntentGuildMessages,
		func(e *events.GuildMessageDelete) snowflake.ID { return e.GuildID })
	add(t, "GuildMessageDeleteBulk", gateway.IntentGuildMessages,
		func(e *gwext.GuildMessageDeleteBulk) snowflake.ID { return e.GuildID })
	add(t, "GuildMemberJoin", gateway.IntentGuildMembers,
		func(e *events.GuildMemberJoin) snowflake.ID { return e.GuildID })
	add(t, "GuildMemberLeave", gateway.IntentGuildMembers,
		func(e *events.GuildMemberLeave) snowflake.ID { return e.GuildID })
	add(t, "GuildMemberUpdate", gateway.IntentGuildMembers,
		func(e *events.GuildMemberUpdate) snowflake.ID { return e.GuildID })
	add(t, "GuildAuditLogEntryCreate", gateway.IntentGuildModeration,
		func(e *events.GuildAuditLogEntryCreate) snowflake.ID { return e.GuildID })
	return t
}

func add[E bot.Event](t map[reflect.Type]eventInfo, name string, intent gateway.Intents, guild func(E) snowflake.ID) {
	t[reflect.TypeFor[E]()] = eventInfo{name: name, intent: intent, guild: func(e bot.Event) snowflake.ID {
		ev, ok := e.(E)
		if !ok {
			return 0
		}
		return guild(ev)
	}}
}
