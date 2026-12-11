package modlog

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/host"
	"github.com/hazptr/kei-kun/internal/logpost"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// The characterisation tests below pin what the module caches, which embeds it posts to
// which channel, and what it logs as an error, for every event it handles. They drive it the
// way the bot does, through a host's OnEvent (Inline, so each event runs to completion) with
// events built on discordtest.Client, then flush the log posts; only newHarness knows how the
// module is built.

const (
	guildID      = discordtest.GuildID
	otherGuildID = snowflake.ID(1215000000000000070)
	authorID     = snowflake.ID(1215000000000000020)
	author2ID    = snowflake.ID(1215000000000000021)
	moderatorID  = snowflake.ID(1215000000000000022)
	chanA        = snowflake.ID(1215000000000000041)
	ignoredCh    = snowflake.ID(1215000000000000049)
	messagesLog  = snowflake.ID(1215000000000000051)
	membersLog   = snowflake.ID(1215000000000000052)
	updatesLog   = snowflake.ID(1215000000000000053)
	modLog       = snowflake.ID(1215000000000000054)
	roleA        = snowflake.ID(1215000000000000061)
	roleB        = snowflake.ID(1215000000000000062)
	roleC        = snowflake.ID(1215000000000000063)

	authorName    = "user_one"
	authorEscaped = `user\_one`
)

// sentAt is when test message n was sent: n seconds after a fixed time. Message IDs carry it.
func sentAt(n int) time.Time {
	return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Second)
}

// messageID returns the ID of test message n.
func messageID(n int) snowflake.ID { return snowflake.New(sentAt(n)) }

// clock is the module's clock in tests: a fixed time after every test message, within the
// cache TTL of baseConfig.
func clock() time.Time { return time.Date(2026, 12, 1, 12, 30, 0, 0, time.UTC) }

// Config is the tests' view of what configures the module: newHarness splits it into the
// module's Settings, the shared log channels and the host's guild.
type Config struct {
	GuildID         snowflake.ID
	Channels        core.LogChannels
	IgnoredChannels []snowflake.ID
	CacheTTL        time.Duration
}

func baseConfig() Config {
	return Config{
		GuildID:         guildID,
		Channels:        core.LogChannels{Messages: messagesLog, Members: membersLog, MemberUpdates: updatesLog, Mod: modLog},
		IgnoredChannels: []snowflake.ID{ignoredCh},
		CacheTTL:        time.Hour,
	}
}

type harness struct {
	svc    *dispatcher
	rest   *discordtest.Rest
	client *bot.Client
	db     dbtx
	logs   *logRecorder
}

// dbtx is what the tests need from the database to inspect and break it.
type dbtx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// newHarness builds the service on a fresh database. Rest failures are set on h.rest before
// sending.
func newHarness(tb testing.TB, cfg Config) *harness {
	tb.Helper()
	pool := testdb.Pool(tb)
	r := &discordtest.Rest{}
	c := discordtest.Client(r)
	logs := &logRecorder{}
	log := slog.New(logs)
	posts := logpost.New(r, clock, log)
	m := New(core.Fixed(Settings{IgnoredChannels: cfg.IgnoredChannels, CacheTTL: cfg.CacheTTL}),
		core.Fixed(core.Shared{Logs: cfg.Channels}), pool, posts, c.Caches, r, c, clock, log)
	return &harness{
		svc:    newDispatcher(tb, cfg.GuildID, m, posts, log),
		rest:   r,
		client: c,
		db:     pool,
		logs:   logs,
	}
}

// dispatcher delivers events the way the bot does: a host running the module's subscriptions
// inline, then the log posts flushed. The purge job runs only when a test asks for it.
type dispatcher struct {
	tb    testing.TB
	m     *Module
	host  *host.Host
	posts *logpost.Poster
}

// listener registers the module's subscriptions without its job.
type listener struct{ m *Module }

func (l listener) Name() string                 { return l.m.Name() }
func (l listener) Listen(s *core.Subscriptions) { l.m.Listen(s) }

func newDispatcher(tb testing.TB, guildID snowflake.ID, m *Module, posts *logpost.Poster, log *slog.Logger) *dispatcher {
	tb.Helper()
	intents := gateway.IntentGuildMessages | gateway.IntentGuildMembers | gateway.IntentGuildModeration
	h := host.New(host.Config{GuildID: guildID, Intents: intents, Inline: true}, log)
	if err := h.Register(listener{m: m}); err != nil {
		tb.Fatal(err)
	}
	if err := h.Start(tb.Context()); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := h.Shutdown(context.WithoutCancel(tb.Context())); err != nil {
			tb.Error(err)
		}
	})
	return &dispatcher{tb: tb, m: m, host: h, posts: posts}
}

// OnEvent runs ev through the host and sends what it posted.
func (d *dispatcher) OnEvent(ev bot.Event) {
	d.host.OnEvent(ev)
	d.posts.Flush(d.tb.Context())
}

// RunPurge runs the module's purge job (hourly) until ctx ends.
func (d *dispatcher) RunPurge(ctx context.Context, _ time.Duration) {
	jobs := d.m.Jobs()
	if len(jobs) != 1 || jobs[0].Name != "purge" {
		d.tb.Fatalf("jobs = %+v, want the purge", jobs)
	}
	if err := jobs[0].Run(ctx); err != nil {
		d.tb.Errorf("purge job = %v", err)
	}
}

// breakCache makes every read and write of the message cache fail.
func (h *harness) breakCache(tb testing.TB) {
	tb.Helper()
	if _, err := h.db.Exec(tb.Context(), `ALTER TABLE message_cache RENAME TO message_cache_gone`); err != nil {
		tb.Fatalf("break message cache: %v", err)
	}
}

// message is test message n by the author in channelID.
func message(n int, channelID snowflake.ID, content string) discord.Message {
	return discord.Message{
		ID:        messageID(n),
		ChannelID: channelID,
		Content:   content,
		Author:    discord.User{ID: authorID, Username: authorName},
		CreatedAt: sentAt(n),
	}
}

// create delivers m as a MESSAGE_CREATE, which caches it.
func (h *harness) create(m discord.Message) { h.svc.OnEvent(discordtest.GuildMessage(h.client, m)) }

type cachedRow struct {
	MessageID   int64
	GuildID     int64
	ChannelID   int64
	AuthorID    int64
	AuthorTag   string
	AuthorBot   bool
	Content     string
	Attachments string
	CreatedAt   time.Time
	EditedAt    *time.Time
}

func (h *harness) cached(tb testing.TB) []cachedRow {
	tb.Helper()
	rows, err := h.db.Query(tb.Context(), `
		SELECT message_id, guild_id, channel_id, author_id, author_tag, author_bot, content, attachments::text,
		       created_at, edited_at
		FROM message_cache ORDER BY message_id`)
	if err != nil {
		tb.Fatalf("read message cache: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[cachedRow])
	if err != nil {
		tb.Fatalf("read message cache: %v", err)
	}
	for i := range out {
		out[i].CreatedAt = out[i].CreatedAt.UTC()
		if out[i].EditedAt != nil {
			u := out[i].EditedAt.UTC()
			out[i].EditedAt = &u
		}
	}
	return out
}

// post is what one log message is expected to carry.
type post struct {
	channel snowflake.ID
	embeds  []discord.Embed
	file    *discordtest.File
}

// checkPosts compares the posted messages with want, in order. Timestamps must be the clock's;
// log posts never ping.
func checkPosts(tb testing.TB, h *harness, want []post) {
	tb.Helper()
	created := h.rest.Created()
	if len(created) != len(want) {
		tb.Fatalf("posted %d messages, want %d: %s", len(created), len(want), describe(created))
	}
	for i, c := range created {
		w := want[i]
		if c.ChannelID != w.channel {
			tb.Errorf("post %d in channel %d, want %d", i, c.ChannelID, w.channel)
		}
		if !c.HasDeadline {
			tb.Errorf("post %d without a deadline", i)
		}
		if c.Message.Content != "" || !reflect.DeepEqual(c.Message.AllowedMentions, &discord.AllowedMentions{}) {
			tb.Errorf("post %d: content %q, allowed mentions %+v; want none", i, c.Message.Content, c.Message.AllowedMentions)
		}
		if len(c.Message.Embeds) != len(w.embeds) {
			tb.Errorf("post %d has %d embeds, want %d", i, len(c.Message.Embeds), len(w.embeds))
			continue
		}
		for j := range w.embeds {
			checkEmbed(tb, c.Message.Embeds[j], w.embeds[j])
		}
		var wantFiles []discordtest.File
		if w.file != nil {
			wantFiles = []discordtest.File{*w.file}
		}
		if !slices.Equal(c.Files, wantFiles) {
			tb.Errorf("post %d files:\n got %+v\nwant %+v", i, c.Files, wantFiles)
		}
	}
	for _, c := range h.rest.Calls() {
		if c.Method != discordtest.MethodCreateMessage && c.Method != discordtest.MethodGetUser {
			tb.Errorf("unexpected %s call", c.Method)
		}
	}
}

func describe(calls []discordtest.Call) string {
	s := ""
	for _, c := range calls {
		s += fmt.Sprintf("[channel %d:", c.ChannelID)
		for i := range c.Message.Embeds {
			s += " " + c.Message.Embeds[i].Title
		}
		s += "] "
	}
	return s
}

// checkEmbed compares got with want; the timestamp must be the clock's.
func checkEmbed(tb testing.TB, got, want discord.Embed) {
	tb.Helper()
	if got.Timestamp == nil || !got.Timestamp.Equal(clock()) {
		tb.Errorf("embed timestamp = %v, want the clock's %v", got.Timestamp, clock())
	}
	got.Timestamp, want.Timestamp = nil, nil
	if !reflect.DeepEqual(got, want) {
		tb.Errorf("embed:\n got %+v\nwant %+v", fields(got), fields(want))
	}
}

func fields(e discord.Embed) map[string]any {
	m := map[string]any{"title": e.Title, "color": fmt.Sprintf("%#x", e.Color), "description": e.Description}
	if e.Footer != nil {
		m["footer"] = e.Footer.Text
	}
	if e.Thumbnail != nil {
		m["thumbnail"] = e.Thumbnail.URL
	}
	for _, f := range e.Fields {
		m["field "+f.Name] = fmt.Sprintf("%q inline=%v", f.Value, f.Inline != nil && *f.Inline)
	}
	return m
}

// logRecorder is a slog handler that keeps every record and, if set, sends each on notify.
type logRecorder struct {
	mu      sync.Mutex
	records []slog.Record
	notify  chan slog.Record
}

func (l *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *logRecorder) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	l.records = append(l.records, r)
	notify := l.notify
	l.mu.Unlock()
	if notify != nil {
		notify <- r
	}
	return nil
}

func (l *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logRecorder) WithGroup(string) slog.Handler      { return l }

// errors counts the error-level records.
func (l *logRecorder) errors() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for i := range l.records {
		if l.records[i].Level >= slog.LevelError {
			n++
		}
	}
	return n
}

func strPtr(s string) *string { return &s }
