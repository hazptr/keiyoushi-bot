// Package modlog keeps the message cache and posts event logs to the configured log channels.
package modlog

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/keiyoushi-bot/internal/gwext"
	"github.com/hazptr/keiyoushi-bot/internal/store"
)

// Channels are the log channels per category; zero means the category isn't logged.
type Channels struct {
	Messages      snowflake.ID // edits, deletes, bulk deletes
	Members       snowflake.ID // joins, leaves
	MemberUpdates snowflake.ID // nickname, role, server avatar changes
	Mod           snowflake.ID // bans, unbans, kicks, timeouts (and anti-spam alerts)
}

func (c Channels) all() []snowflake.ID {
	return []snowflake.ID{c.Messages, c.Members, c.MemberUpdates, c.Mod}
}

// Config configures the logger.
type Config struct {
	GuildID         snowflake.ID
	Channels        Channels
	IgnoredChannels []snowflake.ID // no message logging (log channels are always ignored)
	CacheTTL        time.Duration
}

// Service is the modlog event listener.
type Service struct {
	cfg   Config
	store *store.Store
	log   *slog.Logger
}

// New returns a Service.
func New(cfg Config, st *store.Store, log *slog.Logger) *Service {
	return &Service{cfg: cfg, store: st, log: log.With(slog.String("module", "modlog"))}
}

// Post sends a log message to channelID; a zero channel is a no-op. Unless mc sets
// AllowedMentions, the post pings nobody.
func Post(r rest.Rest, channelID snowflake.ID, mc discord.MessageCreate) (*discord.Message, error) {
	if channelID == 0 {
		return nil, nil //nolint:nilnil // a zero channel means this log is off; callers ignore the message
	}
	if mc.AllowedMentions == nil {
		mc.AllowedMentions = &discord.AllowedMentions{}
	}
	msg, err := r.CreateMessage(channelID, mc)
	if err != nil {
		return nil, fmt.Errorf("post to channel %d: %w", channelID, err)
	}
	return msg, nil
}

func (s *Service) post(c *bot.Client, channelID snowflake.ID, embeds ...discord.Embed) {
	if channelID == 0 || len(embeds) == 0 {
		return
	}
	for chunk := range slices.Chunk(embeds, 10) {
		if _, err := Post(c.Rest, channelID, discord.NewMessageCreate().WithEmbeds(chunk...)); err != nil {
			s.log.Error("post log", slog.Uint64("channel", uint64(channelID)), slog.Any("err", err))
		}
	}
}

func (s *Service) messageLogged(channelID snowflake.ID) bool {
	return !slices.Contains(s.cfg.Channels.all(), channelID) && !slices.Contains(s.cfg.IgnoredChannels, channelID)
}

// eventGuild returns the guild of the events the service handles, and false for others.
func eventGuild(ev bot.Event) (snowflake.ID, bool) {
	switch e := ev.(type) {
	case *events.GuildMessageCreate:
		return e.GuildID, true
	case *events.GuildMessageUpdate:
		return e.GuildID, true
	case *events.GuildMessageDelete:
		return e.GuildID, true
	case *gwext.GuildMessageDeleteBulk:
		return e.GuildID, true
	case *events.GuildMemberJoin:
		return e.GuildID, true
	case *events.GuildMemberLeave:
		return e.GuildID, true
	case *events.GuildMemberUpdate:
		return e.GuildID, true
	case *events.GuildAuditLogEntryCreate:
		return e.GuildID, true
	default:
		return 0, false
	}
}

// OnEvent implements bot.EventListener.
func (s *Service) OnEvent(ev bot.Event) {
	if g, ok := eventGuild(ev); !ok || g != s.cfg.GuildID {
		return
	}
	// disgo hands listeners no context; each event gets its own bounded one.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch e := ev.(type) {
	case *events.GuildMessageCreate:
		s.cache(ctx, &e.Message, e.GuildID)
	case *events.GuildMessageUpdate:
		s.onEdit(ctx, e)
	case *events.GuildMessageDelete:
		s.onDelete(ctx, e)
	case *gwext.GuildMessageDeleteBulk:
		s.onBulkDelete(ctx, e)
	case *events.GuildMemberJoin:
		s.post(e.Client(), s.cfg.Channels.Members, JoinEmbed(e.Member.User, time.Now()))
	case *events.GuildMemberLeave:
		s.post(e.Client(), s.cfg.Channels.Members, LeaveEmbed(e.User, e.Member, time.Now()))
	case *events.GuildMemberUpdate:
		s.post(e.Client(), s.cfg.Channels.MemberUpdates, MemberUpdateEmbeds(e.OldMember, e.Member)...)
	case *events.GuildAuditLogEntryCreate:
		s.onAudit(e)
	}
}

func toCached(m *discord.Message, guildID snowflake.ID) store.CachedMessage {
	atts := make([]store.Attachment, len(m.Attachments))
	for i := range m.Attachments {
		a := &m.Attachments[i]
		ct := ""
		if a.ContentType != nil {
			ct = *a.ContentType
		}
		atts[i] = store.Attachment{ID: a.ID, Filename: a.Filename, URL: a.URL, ProxyURL: a.ProxyURL, Size: a.Size, ContentType: ct}
	}
	created := m.CreatedAt
	if created.IsZero() {
		created = m.ID.Time()
	}
	return store.CachedMessage{
		MessageID:   m.ID,
		GuildID:     guildID,
		ChannelID:   m.ChannelID,
		AuthorID:    m.Author.ID,
		AuthorTag:   m.Author.Username,
		AuthorBot:   m.Author.Bot || m.WebhookID != nil,
		Content:     m.Content,
		Attachments: atts,
		CreatedAt:   created,
		EditedAt:    m.EditedTimestamp,
	}
}

func (s *Service) cache(ctx context.Context, m *discord.Message, guildID snowflake.ID) {
	if err := s.store.UpsertMessage(ctx, toCached(m, guildID)); err != nil {
		s.log.ErrorContext(ctx, "cache message", slog.Uint64("message", uint64(m.ID)), slog.Any("err", err))
	}
}

func (s *Service) onEdit(ctx context.Context, e *events.GuildMessageUpdate) {
	now := toCached(&e.Message, e.GuildID)
	old, ok, err := s.store.GetMessage(ctx, e.MessageID)
	if err != nil {
		s.log.ErrorContext(ctx, "read cached message", slog.Any("err", err))
	}
	s.cache(ctx, &e.Message, e.GuildID)
	if e.Message.Author.ID == e.Client().ID() || !s.messageLogged(e.ChannelID) {
		return
	}
	var oldPtr *store.CachedMessage
	if ok {
		if old.Content == now.Content {
			return // embed unfurl, pin, ...: no text change
		}
		oldPtr = &old
	} else if e.Message.EditedTimestamp == nil {
		return
	}
	s.post(e.Client(), s.cfg.Channels.Messages, EditEmbed(oldPtr, now, e.Message.JumpURL()))
}

func (s *Service) onDelete(ctx context.Context, e *events.GuildMessageDelete) {
	m, ok, err := s.store.GetMessage(ctx, e.MessageID)
	if err != nil {
		s.log.ErrorContext(ctx, "read cached message", slog.Any("err", err))
	}
	if !s.messageLogged(e.ChannelID) || (ok && m.AuthorID == e.Client().ID()) {
		return
	}
	var mp *store.CachedMessage
	if ok {
		mp = &m
	}
	s.post(e.Client(), s.cfg.Channels.Messages, DeleteEmbed(mp, e.ChannelID, e.MessageID))
}

func (s *Service) onBulkDelete(ctx context.Context, e *gwext.GuildMessageDeleteBulk) {
	if !s.messageLogged(e.ChannelID) || s.cfg.Channels.Messages == 0 {
		return
	}
	cached, err := s.store.GetMessages(ctx, e.MessageIDs)
	if err != nil {
		s.log.ErrorContext(ctx, "read cached messages", slog.Any("err", err))
	}
	if _, err := Post(e.Client().Rest, s.cfg.Channels.Messages, BulkDeleteMessage(e.ChannelID, e.MessageIDs, cached)); err != nil {
		s.log.ErrorContext(ctx, "post bulk delete log", slog.Any("err", err))
	}
}

func (s *Service) onAudit(e *events.GuildAuditLogEntryCreate) {
	a, ok := ParseAuditEntry(e.AuditLogEntry)
	if !ok {
		return
	}
	name := ""
	if m, ok := e.Client().Caches.Member(e.GuildID, a.TargetID); ok {
		name = m.User.Username
	}
	s.post(e.Client(), s.cfg.Channels.Mod, ModActionEmbed(a, name))
}

// RunPurge deletes cached messages older than the TTL every interval until ctx ends.
func (s *Service) RunPurge(ctx context.Context, interval time.Duration) {
	purge := func() {
		n, err := s.store.PurgeMessages(ctx, time.Now().Add(-s.cfg.CacheTTL))
		if err != nil {
			if ctx.Err() == nil {
				s.log.ErrorContext(ctx, "purge message cache", slog.Any("err", err))
			}
			return
		}
		if n > 0 {
			s.log.InfoContext(ctx, "purged message cache", slog.Int64("rows", n))
		}
	}
	purge()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			purge()
		}
	}
}

// String describes the configured channels for the startup log.
func (c Channels) String() string {
	return fmt.Sprintf("messages=%d members=%d member_updates=%d mod=%d", c.Messages, c.Members, c.MemberUpdates, c.Mod)
}
