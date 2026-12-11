// Package gwext adjusts disgo's gateway handlers.
//
// disgo turns MESSAGE_DELETE_BULK into one MessageDelete event per message, so a purge of
// 100 messages would read as 100 single deletes. Handlers swaps in a handler that dispatches
// one GuildMessageDeleteBulk event instead.
package gwext

import (
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/bot/handlers"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"
)

// GuildMessageDeleteBulk is one bulk delete in a guild channel.
type GuildMessageDeleteBulk struct {
	*events.GenericEvent
	MessageIDs []snowflake.ID
	ChannelID  snowflake.ID
	GuildID    snowflake.ID
}

// Handlers returns disgo's default gateway handlers with MESSAGE_DELETE_BULK replaced.
func Handlers() map[gateway.EventType]bot.GatewayEventHandler {
	h := handlers.GetGatewayHandlers()
	h[gateway.EventTypeMessageDeleteBulk] = bot.NewGatewayEventHandler(gateway.EventTypeMessageDeleteBulk, handleBulk)
	return h
}

func handleBulk(client *bot.Client, seq int, shardID int, e gateway.EventMessageDeleteBulk) {
	for _, id := range e.IDs {
		client.Caches.RemoveMessage(e.ChannelID, id)
	}
	if e.GuildID == nil {
		return
	}
	client.EventManager.DispatchEvent(&GuildMessageDeleteBulk{
		GenericEvent: events.NewGenericEvent(client, seq, shardID),
		MessageIDs:   e.IDs,
		ChannelID:    e.ChannelID,
		GuildID:      *e.GuildID,
	})
}
