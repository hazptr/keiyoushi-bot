// Package modlog keeps the message cache and posts event logs to the configured log channels: a
// listener for message, member and audit events, with the cache purge as its job.
package modlog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/gwext"
	"github.com/hazptr/kei-kun/internal/logpost"
)

// purgeEvery is how often cached messages past the TTL are deleted.
const purgeEvery = time.Hour

// fetchTimeout bounds the user fetch for a mod action's target.
const fetchTimeout = 5 * time.Second

// freshEdit is how close to the event an uncached message's edit time must be for the update
// to count as an edit: Discord resends the old edit time with pins and link unfurls.
const freshEdit = time.Minute

// Settings are modlog's settings. The log channels are shared (core.Shared.Logs).
type Settings struct {
	IgnoredChannels []snowflake.ID // no message logging (log channels are always ignored)
	CacheTTL        time.Duration
}

// Validate implements core.Settings.
func (s Settings) Validate() error {
	if s.CacheTTL <= 0 {
		// A purge with a TTL of 0 or less empties the cache on every run.
		return errors.New("MESSAGE_CACHE_TTL must be above 0")
	}
	return nil
}

// poster posts to log channels (logpost.Poster).
type poster interface {
	Enqueue(ctx context.Context, channelID snowflake.ID, p logpost.Post)
}

// memberCache reads cached members (the client's caches).
type memberCache interface {
	Member(guildID, userID snowflake.ID) (discord.Member, bool)
}

// users fetches users (the client's REST API).
type users interface {
	GetUser(userID snowflake.ID, opts ...rest.RequestOpt) (*discord.User, error)
}

// identity is the bot's own user ID (the client); it is 0 until READY, so read it per use.
type identity interface {
	ID() snowflake.ID
}

// Module is modlog: the message cache, the event logs and the purge job.
type Module struct {
	settings core.Source[Settings]
	shared   core.Source[core.Shared]
	db       db.DBTX
	posts    poster
	members  memberCache
	users    users
	self     identity
	now      func() time.Time
	log      *slog.Logger
}

var (
	_ core.Listener = (*Module)(nil)
	_ core.Worker   = (*Module)(nil)
	_ core.Reporter = (*Module)(nil)
)

// New returns the module. now is the clock.
func New(settings core.Source[Settings], shared core.Source[core.Shared], q db.DBTX, posts poster,
	members memberCache, u users, self identity, now func() time.Time, log *slog.Logger,
) *Module {
	return &Module{
		settings: settings, shared: shared, db: q, posts: posts, members: members, users: u, self: self, now: now,
		log: log.With(slog.String("module", "modlog")),
	}
}

// Name implements core.Module.
func (s *Module) Name() string { return "modlog" }

// Listen implements core.Listener. Message events are keyed by channel, so a message's create,
// edit and delete reach the cache in gateway order; member events by user; audit entries need
// no order.
func (s *Module) Listen(subs *core.Subscriptions) {
	core.On(subs, func(e *events.GuildMessageCreate) snowflake.ID { return e.ChannelID }, s.onCreate)
	core.On(subs, func(e *events.GuildMessageUpdate) snowflake.ID { return e.ChannelID }, s.onEdit)
	core.On(subs, func(e *events.GuildMessageDelete) snowflake.ID { return e.ChannelID }, s.onDelete)
	core.On(subs, func(e *gwext.GuildMessageDeleteBulk) snowflake.ID { return e.ChannelID }, s.onBulkDelete)
	core.On(subs, func(e *events.GuildMemberJoin) snowflake.ID { return e.Member.User.ID }, s.onJoin)
	core.On(subs, func(e *events.GuildMemberLeave) snowflake.ID { return e.User.ID }, s.onLeave)
	core.On(subs, func(e *events.GuildMemberUpdate) snowflake.ID { return e.Member.User.ID }, s.onMemberUpdate)
	core.On(subs, nil, s.onAudit)
}

// Jobs implements core.Worker: the hourly purge of cached messages past the TTL.
func (s *Module) Jobs() []core.Job {
	return []core.Job{core.Every("purge", func() time.Duration { return purgeEvery }, s.purge)}
}

// Health implements core.Reporter: the estimated number of cached messages. A failed read is
// Down: without the cache, delete and edit logs have no content.
func (s *Module) Health(ctx context.Context) core.Health {
	n, ok, err := estimateMessages(ctx, s.db)
	if err != nil {
		return core.Health{State: core.StateDown, Detail: "message cache: " + err.Error()}
	}
	v := "not counted yet"
	if ok {
		v = "~" + strconv.FormatInt(n, 10)
	}
	return core.Health{Fields: []core.Field{{Name: "cached messages", Value: v}}}
}

func (s *Module) post(ctx context.Context, channelID snowflake.ID, embeds ...discord.Embed) {
	s.posts.Enqueue(ctx, channelID, logpost.Post{Embeds: embeds})
}

func messageLogged(logs core.LogChannels, ignored []snowflake.ID, channelID snowflake.ID) bool {
	all := []snowflake.ID{logs.Messages, logs.Members, logs.MemberUpdates, logs.Mod}
	return !slices.Contains(all, channelID) && !slices.Contains(ignored, channelID)
}

// logged reports whether message events in channelID are logged, and the messages log channel.
func (s *Module) logged(channelID snowflake.ID) (bool, snowflake.ID) {
	logs := s.shared.Current().Logs
	return messageLogged(logs, s.settings.Current().IgnoredChannels, channelID), logs.Messages
}

func toAttachments(out []Attachment, atts []discord.Attachment) []Attachment {
	for i := range atts {
		a := &atts[i]
		ct := ""
		if a.ContentType != nil {
			ct = *a.ContentType
		}
		out = append(out, Attachment{ID: a.ID, Filename: a.Filename, URL: a.URL, ProxyURL: a.ProxyURL, Size: a.Size, ContentType: ct})
	}
	return out
}

// toCached is the cache row for m. A forwarded message has no text or files of its own; it
// carries the forwarded message's, which are what the channel showed, so they are cached.
func toCached(m *discord.Message, guildID snowflake.ID) CachedMessage {
	content := m.Content
	atts := toAttachments(make([]Attachment, 0, len(m.Attachments)), m.Attachments)
	for i := range m.MessageSnapshots {
		snap := &m.MessageSnapshots[i].Message
		if content == "" {
			content = snap.Content
		}
		atts = toAttachments(atts, snap.Attachments)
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
		Content:     content,
		Attachments: atts,
		CreatedAt:   created,
		EditedAt:    m.EditedTimestamp,
	}
}

func (s *Module) cache(ctx context.Context, m *discord.Message, guildID snowflake.ID) error {
	if err := upsertMessage(ctx, s.db, toCached(m, guildID)); err != nil {
		return fmt.Errorf("cache message: %w", err)
	}
	return nil
}

// onCreate caches the message, unless its channel's messages are never logged.
func (s *Module) onCreate(ctx context.Context, e *events.GuildMessageCreate) error {
	if logged, _ := s.logged(e.ChannelID); !logged {
		return nil
	}
	return s.cache(ctx, &e.Message, e.GuildID)
}

// unlogged reports whether edits and deletes by this author aren't logged: the bot's own
// messages, other bots' and webhooks'.
func (s *Module) unlogged(authorID snowflake.ID, bot bool) bool {
	return bot || authorID == s.self.ID()
}

// onEdit refreshes the cache and logs a text change. A failed cache read logs the edit as
// uncached; a failed cache write still logs it.
func (s *Module) onEdit(ctx context.Context, e *events.GuildMessageUpdate) error {
	logged, logCh := s.logged(e.ChannelID)
	if !logged {
		return nil
	}
	cur := toCached(&e.Message, e.GuildID)
	old, ok, readErr := cachedMessage(ctx, s.db, e.MessageID)
	err := errors.Join(readErr, s.cache(ctx, &e.Message, e.GuildID))
	if s.unlogged(cur.AuthorID, cur.AuthorBot) {
		return err
	}
	var oldPtr *CachedMessage
	if ok {
		if old.Content == cur.Content {
			return err // embed unfurl, pin, ...: no text change
		}
		oldPtr = &old
	} else if !s.freshEdit(e.Message.EditedTimestamp) {
		return err
	}
	s.post(ctx, logCh, EditEmbed(oldPtr, cur, e.Message.JumpURL(), s.now()))
	return err
}

// freshEdit reports whether an uncached message's update is an edit made just now. Pins and
// link unfurls resend the message with its last edit time, which can be long past.
func (s *Module) freshEdit(edited *time.Time) bool {
	if edited == nil {
		return false
	}
	d := s.now().Sub(*edited)
	return d <= freshEdit && d >= -freshEdit
}

// onDelete removes the message from the cache and logs it with what the cache held.
func (s *Module) onDelete(ctx context.Context, e *events.GuildMessageDelete) error {
	m, ok, err := takeMessage(ctx, s.db, e.MessageID)
	logged, logCh := s.logged(e.ChannelID)
	if !logged || (ok && s.unlogged(m.AuthorID, m.AuthorBot)) {
		return err
	}
	var mp *CachedMessage
	if ok {
		mp = &m
	}
	s.post(ctx, logCh, DeleteEmbed(mp, e.ChannelID, e.MessageID, s.now()))
	return err
}

// onBulkDelete removes the messages from the cache and logs one post for all of them.
func (s *Module) onBulkDelete(ctx context.Context, e *gwext.GuildMessageDeleteBulk) error {
	cached, err := takeMessages(ctx, s.db, e.MessageIDs)
	logged, logCh := s.logged(e.ChannelID)
	if !logged || logCh == 0 {
		return err
	}
	mc := BulkDeleteMessage(e.ChannelID, e.MessageIDs, cached, s.now())
	s.posts.Enqueue(ctx, logCh, logpost.Post{Embeds: mc.Embeds, Files: mc.Files})
	return err
}

func (s *Module) onJoin(ctx context.Context, e *events.GuildMemberJoin) error {
	s.post(ctx, s.shared.Current().Logs.Members, JoinEmbed(e.Member.User, s.now()))
	return nil
}

func (s *Module) onLeave(ctx context.Context, e *events.GuildMemberLeave) error {
	s.post(ctx, s.shared.Current().Logs.Members, LeaveEmbed(e.User, e.Member, s.now()))
	return nil
}

func (s *Module) onMemberUpdate(ctx context.Context, e *events.GuildMemberUpdate) error {
	s.post(ctx, s.shared.Current().Logs.MemberUpdates, MemberUpdateEmbeds(e.OldMember, e.Member, s.now())...)
	return nil
}

// onAudit logs a moderation action from the audit log. The bot's own actions are skipped:
// the module that took one posts its own alert or case. The target's name comes from the
// member cache, or is fetched when a ban or kick has already removed them from it; if that
// fails, the post names only the ID.
func (s *Module) onAudit(ctx context.Context, e *events.GuildAuditLogEntryCreate) error {
	a, ok := ParseAuditEntry(e.AuditLogEntry)
	logCh := s.shared.Current().Logs.Mod
	if !ok || logCh == 0 {
		return nil
	}
	if self := s.self.ID(); self != 0 && a.ModeratorID == self {
		return nil
	}
	name, err := s.userName(ctx, e.GuildID, a.TargetID)
	s.post(ctx, logCh, ModActionEmbed(a, name, s.now()))
	return err
}

// userName is a user's name from the member cache, or fetched; "" with the error if the fetch
// fails.
func (s *Module) userName(ctx context.Context, guildID, userID snowflake.ID) (string, error) {
	if m, ok := s.members.Member(guildID, userID); ok {
		return m.User.Username, nil
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	u, err := s.users.GetUser(userID, rest.WithCtx(ctx))
	if err != nil {
		return "", fmt.Errorf("fetch user %d: %w", userID, err)
	}
	return u.Username, nil
}

// purge deletes cached messages older than the TTL. A failure is logged and the next run
// tries again; at shutdown (ctx ended) it is expected and not logged.
func (s *Module) purge(ctx context.Context) error {
	n, err := purgeMessages(ctx, s.db, s.now().Add(-s.settings.Current().CacheTTL))
	if err != nil {
		if ctx.Err() == nil {
			s.log.ErrorContext(ctx, "purge message cache", slog.Any("err", err))
		}
		return nil
	}
	if n > 0 {
		s.log.InfoContext(ctx, "purged message cache", slog.Int64("rows", n))
	}
	return nil
}
