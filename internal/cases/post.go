package cases

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/logpost"
)

// poster queues mod-log posts and edits of them (logpost.Poster).
type poster interface {
	Enqueue(ctx context.Context, channelID snowflake.ID, p logpost.Post)
	EnqueueEdit(ctx context.Context, channelID snowflake.ID, e logpost.Edit)
}

// bookkeepingTimeout bounds the database work after a post or edit is sent (recording or
// clearing its message), apart from the send's own deadline, which may be nearly spent by then.
const bookkeepingTimeout = 5 * time.Second

// Post queues the post of case caseID for the mod log: the case's embed (Embed), then with's
// embeds, with with's content and mentions. with is the acting feature's alert (detail embeds,
// a role ping), so one message says both what was detected and what was done; its OnPosted is
// replaced. With the mod log off nothing is posted.
//
// Post reads the case on the pool, outside any transaction, so it posts only a committed case:
// called before the transaction that opened it commits, or after it rolled back, it finds no
// case, logs a warning and posts with alone. Once the post is sent its message and with's embeds
// are recorded on the case; if the case changed in the meantime (a reason edit that found no
// message to edit yet), the post is edited to match.
func (s *Service) Post(ctx context.Context, caseID int64, with logpost.Post) {
	channelID := s.shared.Current().Logs.Mod
	if channelID == 0 {
		return
	}
	with.OnPosted = nil
	c, ok, err := getByID(ctx, s.pool, caseID)
	switch {
	case err != nil:
		s.log.ErrorContext(ctx, "read case to post", slog.Int64("case_id", caseID), slog.Any("err", err))
		s.posts.Enqueue(ctx, channelID, with)
		return
	case !ok:
		s.log.WarnContext(ctx, "case to post not committed", slog.Int64("case_id", caseID))
		s.posts.Enqueue(ctx, channelID, with)
		return
	}
	p := with
	p.Embeds = append([]discord.Embed{Embed(c)}, with.Embeds...)
	p.OnPosted = func(ctx context.Context, messageID snowflake.ID) {
		s.posted(ctx, c.ID, p.Embeds, channelID, messageID)
	}
	s.posts.Enqueue(ctx, channelID, p)
}

// posted records the case's post, sent with embeds (the case's first). The update takes the case
// row's lock, so it orders with a reason edit: an edit that committed first is returned here and
// the post is edited to show it; one that comes after sees the message and edits it itself
// (RefreshPost). The catch-up edit is queued from the sender, which logpost accepts even while
// it drains at shutdown.
func (s *Service) posted(ctx context.Context, caseID int64, embeds []discord.Embed, channelID, messageID snowflake.ID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
	defer cancel()
	c, err := setLogMessage(ctx, s.pool, caseID, channelID, messageID, embeds[1:])
	if err != nil {
		s.log.ErrorContext(ctx, "record case post", slog.Int64("case_id", caseID), slog.Any("err", err))
		return
	}
	if !reflect.DeepEqual(Embed(c), embeds[0]) {
		s.enqueueEdit(ctx, c)
	}
}

// RefreshPost queues an edit that makes the case's mod-log post show the case as it is when the
// edit is sent. Call it after the transaction that changed the case commits. A case without a
// post yet needs nothing: its pending post catches up when it is sent (Post), and a case opened
// while the mod log was off has none.
func (s *Service) RefreshPost(ctx context.Context, c Case) {
	if c.LogMessageID == 0 {
		return
	}
	s.enqueueEdit(ctx, c)
}

// enqueueEdit queues an edit of the case's post that reads the case when it is sent, so of
// several edits queued for one case the last one sent shows the latest state.
func (s *Service) enqueueEdit(ctx context.Context, c Case) {
	s.posts.EnqueueEdit(ctx, c.LogChannelID, logpost.Edit{
		MessageID: c.LogMessageID,
		Update: func(ctx context.Context) (discord.MessageUpdate, error) {
			cur, ok, err := getByID(ctx, s.pool, c.ID)
			if err != nil {
				return discord.MessageUpdate{}, err
			}
			if !ok {
				return discord.MessageUpdate{}, fmt.Errorf("case %d is gone", c.Number)
			}
			return discord.NewMessageUpdate().WithEmbeds(PostEmbeds(cur)...), nil
		},
		OnGone: func(ctx context.Context) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
			defer cancel()
			s.log.WarnContext(ctx, "case post deleted, forgotten", slog.Int("case", c.Number),
				slog.Uint64("message", uint64(c.LogMessageID)))
			if err := clearLogMessage(ctx, s.pool, c.ID, c.LogMessageID); err != nil {
				s.log.ErrorContext(ctx, "forget case post", slog.Int("case", c.Number), slog.Any("err", err))
			}
		},
	})
}

// PostEmbeds is the case's post as it stands now: its embed (Embed), then the detail it was
// posted with. /case shows the same.
func PostEmbeds(c Case) []discord.Embed {
	return append([]discord.Embed{Embed(c)}, c.LogDetail...)
}
