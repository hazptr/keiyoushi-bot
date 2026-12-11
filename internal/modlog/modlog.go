// Package modlog keeps the message cache and posts event logs to the configured log channels.
package modlog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/gwext"
	"github.com/hazptr/kei-kun/internal/logpost"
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

// poster posts to log channels (logpost.Poster).
type poster interface {
	Enqueue(ctx context.Context, channelID snowflake.ID, p logpost.Post)
}

// memberCache reads cached members (the client's caches).
type memberCache interface {
	Member(guildID, userID snowflake.ID) (discord.Member, bool)
}

// identity is the bot's own user ID (the client); it is 0 until READY, so read it per use.
type identity interface {
	ID() snowflake.ID
}

// Service is the modlog event listener.
type Service struct {
	cfg     Config
	db      db.DBTX
	posts   poster
	members memberCache
	self    identity
	log     *slog.Logger
}

// New returns a Service.
func New(cfg Config, q db.DBTX, posts poster, members memberCache, self identity, log *slog.Logger) *Service {
	return &Service{
		cfg: cfg, db: q, posts: posts, members: members, self: self,
		log: log.With(slog.String("module", "modlog")),
	}
}

func (s *Service) post(ctx context.Context, channelID snowflake.ID, embeds ...discord.Embed) {
	s.posts.Enqueue(ctx, channelID, logpost.Post{Embeds: embeds})
}

func (s *Service) messageLogged(channelID snowflake.ID) bool {
	return !slices.Contains(s.cfg.Channels.all(), channelID) && !slices.Contains(s.cfg.IgnoredChannels, channelID)
}

// OnEvent implements bot.EventListener.
func (s *Service) OnEvent(ev bot.Event) {
	guildID, handle := s.route(ev)
	if handle == nil || guildID != s.cfg.GuildID {
		return
	}
	// disgo hands listeners no context; each event gets its own bounded one.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := handle(ctx); err != nil {
		s.log.ErrorContext(ctx, "handle event", slog.String("event", fmt.Sprintf("%T", ev)), slog.Any("err", err))
	}
}

// route returns the guild of an event the service handles and the handler for it, or a nil
// handler for other events. One switch decides both, so a handled event can't be dropped by
// a guild check that doesn't know it.
func (s *Service) route(ev bot.Event) (snowflake.ID, func(context.Context) error) {
	switch e := ev.(type) {
	case *events.GuildMessageCreate:
		return e.GuildID, func(ctx context.Context) error { return s.onCreate(ctx, e) }
	case *events.GuildMessageUpdate:
		return e.GuildID, func(ctx context.Context) error { return s.onEdit(ctx, e) }
	case *events.GuildMessageDelete:
		return e.GuildID, func(ctx context.Context) error { return s.onDelete(ctx, e) }
	case *gwext.GuildMessageDeleteBulk:
		return e.GuildID, func(ctx context.Context) error { return s.onBulkDelete(ctx, e) }
	case *events.GuildMemberJoin:
		return e.GuildID, func(ctx context.Context) error { return s.onJoin(ctx, e) }
	case *events.GuildMemberLeave:
		return e.GuildID, func(ctx context.Context) error { return s.onLeave(ctx, e) }
	case *events.GuildMemberUpdate:
		return e.GuildID, func(ctx context.Context) error { return s.onMemberUpdate(ctx, e) }
	case *events.GuildAuditLogEntryCreate:
		return e.GuildID, func(ctx context.Context) error { return s.onAudit(ctx, e) }
	default:
		return 0, nil
	}
}

func toCached(m *discord.Message, guildID snowflake.ID) CachedMessage {
	atts := make([]Attachment, len(m.Attachments))
	for i := range m.Attachments {
		a := &m.Attachments[i]
		ct := ""
		if a.ContentType != nil {
			ct = *a.ContentType
		}
		atts[i] = Attachment{ID: a.ID, Filename: a.Filename, URL: a.URL, ProxyURL: a.ProxyURL, Size: a.Size, ContentType: ct}
	}
	created := m.CreatedAt
	if created.IsZero() {
		created = m.ID.Time()
	}
	return CachedMessage{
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

func (s *Service) cache(ctx context.Context, m *discord.Message, guildID snowflake.ID) error {
	if err := upsertMessage(ctx, s.db, toCached(m, guildID)); err != nil {
		return fmt.Errorf("cache message: %w", err)
	}
	return nil
}

func (s *Service) onCreate(ctx context.Context, e *events.GuildMessageCreate) error {
	return s.cache(ctx, &e.Message, e.GuildID)
}

// onEdit refreshes the cache and logs a text change. A failed cache read logs the edit as
// uncached; a failed cache write still logs it.
func (s *Service) onEdit(ctx context.Context, e *events.GuildMessageUpdate) error {
	cur := toCached(&e.Message, e.GuildID)
	old, ok, readErr := cachedMessage(ctx, s.db, e.MessageID)
	err := errors.Join(readErr, s.cache(ctx, &e.Message, e.GuildID))
	if e.Message.Author.ID == s.self.ID() || !s.messageLogged(e.ChannelID) {
		return err
	}
	var oldPtr *CachedMessage
	if ok {
		if old.Content == cur.Content {
			return err // embed unfurl, pin, ...: no text change
		}
		oldPtr = &old
	} else if e.Message.EditedTimestamp == nil {
		return err
	}
	s.post(ctx, s.cfg.Channels.Messages, EditEmbed(oldPtr, cur, e.Message.JumpURL(), time.Now()))
	return err
}

func (s *Service) onDelete(ctx context.Context, e *events.GuildMessageDelete) error {
	m, ok, err := cachedMessage(ctx, s.db, e.MessageID)
	if !s.messageLogged(e.ChannelID) || (ok && m.AuthorID == s.self.ID()) {
		return err
	}
	var mp *CachedMessage
	if ok {
		mp = &m
	}
	s.post(ctx, s.cfg.Channels.Messages, DeleteEmbed(mp, e.ChannelID, e.MessageID, time.Now()))
	return err
}

func (s *Service) onBulkDelete(ctx context.Context, e *gwext.GuildMessageDeleteBulk) error {
	if !s.messageLogged(e.ChannelID) || s.cfg.Channels.Messages == 0 {
		return nil
	}
	cached, err := cachedMessages(ctx, s.db, e.MessageIDs)
	mc := BulkDeleteMessage(e.ChannelID, e.MessageIDs, cached, time.Now())
	s.posts.Enqueue(ctx, s.cfg.Channels.Messages, logpost.Post{Embeds: mc.Embeds, Files: mc.Files})
	return err
}

func (s *Service) onJoin(ctx context.Context, e *events.GuildMemberJoin) error {
	s.post(ctx, s.cfg.Channels.Members, JoinEmbed(e.Member.User, time.Now()))
	return nil
}

func (s *Service) onLeave(ctx context.Context, e *events.GuildMemberLeave) error {
	s.post(ctx, s.cfg.Channels.Members, LeaveEmbed(e.User, e.Member, time.Now()))
	return nil
}

func (s *Service) onMemberUpdate(ctx context.Context, e *events.GuildMemberUpdate) error {
	s.post(ctx, s.cfg.Channels.MemberUpdates, MemberUpdateEmbeds(e.OldMember, e.Member, time.Now())...)
	return nil
}

func (s *Service) onAudit(ctx context.Context, e *events.GuildAuditLogEntryCreate) error {
	a, ok := ParseAuditEntry(e.AuditLogEntry)
	if !ok {
		return nil
	}
	name := ""
	if m, ok := s.members.Member(e.GuildID, a.TargetID); ok {
		name = m.User.Username
	}
	s.post(ctx, s.cfg.Channels.Mod, ModActionEmbed(a, name, time.Now()))
	return nil
}

// RunPurge deletes cached messages older than the TTL every interval until ctx ends.
func (s *Service) RunPurge(ctx context.Context, interval time.Duration) {
	purge := func() {
		n, err := purgeMessages(ctx, s.db, time.Now().Add(-s.cfg.CacheTTL))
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

// CachedCount returns how many messages the cache holds.
func (s *Service) CachedCount(ctx context.Context) (int64, error) {
	return countMessages(ctx, s.db)
}

// String describes the configured channels for the startup log.
func (c Channels) String() string {
	return fmt.Sprintf("messages=%d members=%d member_updates=%d mod=%d", c.Messages, c.Members, c.MemberUpdates, c.Mod)
}
