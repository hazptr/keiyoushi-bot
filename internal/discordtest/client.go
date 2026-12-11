package discordtest

import (
	"log/slog"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// IDs the fakes and builders use by default. They are real snowflakes from 2024, so their
// timestamps are plausible.
const (
	// GuildID is the guild events are built for when the test gives none.
	GuildID snowflake.ID = 1215000000000000001
	// SelfID is the bot's own user ID, seeded into the caches so bot.Client.ID works.
	SelfID snowflake.ID = 1215000000000000002
)

// Caches returns disgo's real caches with the flags the bot runs with, seeded with the bot's
// self user (SelfID). Tests add guilds, roles and members through its Add methods.
func Caches() cache.Caches {
	c := cache.New(cache.WithCaches(cache.FlagGuilds, cache.FlagChannels, cache.FlagRoles, cache.FlagMembers))
	c.SetSelfUser(discord.OAuth2User{User: discord.User{ID: SelfID, Username: "kei-kun", Bot: true}})
	return c
}

// Client returns a real bot.Client whose REST client is r and whose caches come from Caches.
// Pass its Rest, Caches and the client itself (for ID) to the code under test; events built on
// it and the interaction helpers, which reach the client internally, work too.
func Client(r *Rest) *bot.Client {
	return &bot.Client{
		Logger: slog.New(slog.DiscardHandler),
		Rest:   r,
		Caches: Caches(),
	}
}
