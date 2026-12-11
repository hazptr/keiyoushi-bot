// Package logpost posts to log channels on behalf of every feature.
//
// Features hand it a Post and return; posting failures are logged here, not returned. For now
// Enqueue sends on the caller's goroutine and context; per-channel queues, coalescing and
// draining at shutdown come with the module host (ADR 0003, §7).
package logpost

import (
	"context"
	"log/slog"
	"slices"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// maxEmbeds is how many embeds Discord accepts in one message.
const maxEmbeds = 10

// Post is one log entry. Its embeds are split over as many messages as Discord's limit needs;
// content, files and mentions go with the first.
type Post struct {
	Content string
	Embeds  []discord.Embed
	Files   []*discord.File
	// AllowedMentions nil means the post pings nobody.
	AllowedMentions *discord.AllowedMentions
	// OnPosted, if set, gets the ID of the first message sent for this post.
	OnPosted func(ctx context.Context, messageID snowflake.ID)
}

func (p *Post) empty() bool { return p.Content == "" && len(p.Embeds) == 0 && len(p.Files) == 0 }

type sender interface {
	CreateMessage(channelID snowflake.ID, mc discord.MessageCreate, opts ...rest.RequestOpt) (*discord.Message, error)
}

// Poster posts log entries.
type Poster struct {
	rest sender
	log  *slog.Logger
}

// New returns a Poster sending through r (the client's REST API).
func New(r sender, log *slog.Logger) *Poster {
	return &Poster{rest: r, log: log.With(slog.String("module", "logpost"))}
}

// Enqueue posts p to channelID. A zero channel means that log is off, and an empty post is
// dropped. A failed message is logged and the rest of the post still goes out.
func (p *Poster) Enqueue(ctx context.Context, channelID snowflake.ID, post Post) {
	if channelID == 0 || post.empty() {
		return
	}
	mentions := post.AllowedMentions
	if mentions == nil {
		mentions = &discord.AllowedMentions{}
	}
	chunks := slices.Collect(slices.Chunk(post.Embeds, maxEmbeds))
	if len(chunks) == 0 {
		chunks = [][]discord.Embed{nil}
	}
	for i, embeds := range chunks {
		mc := discord.MessageCreate{Embeds: embeds, AllowedMentions: mentions}
		if i == 0 {
			mc.Content, mc.Files = post.Content, post.Files
		}
		msg, err := p.rest.CreateMessage(channelID, mc, rest.WithCtx(ctx))
		if err != nil {
			p.log.ErrorContext(ctx, "post log", slog.Uint64("channel", uint64(channelID)), slog.Any("err", err))
			continue
		}
		if i == 0 && post.OnPosted != nil {
			post.OnPosted(ctx, msg.ID)
		}
	}
}
