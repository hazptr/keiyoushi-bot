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
	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/logpost"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// The characterisation tests below pin what the service caches, which embeds it posts to
// which channel, and what it logs as an error, for every event it handles. They drive it
// through OnEvent with events built on discordtest.Client; only newHarness knows how the
// service is constructed.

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

func baseConfig() Config {
	return Config{
		GuildID:         guildID,
		Channels:        Channels{Messages: messagesLog, Members: membersLog, MemberUpdates: updatesLog, Mod: modLog},
		IgnoredChannels: []snowflake.ID{ignoredCh},
		CacheTTL:        time.Hour,
	}
}

type harness struct {
	svc    *Service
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
	return &harness{
		svc:    New(cfg, pool, logpost.New(r, log), c.Caches, c, log),
		rest:   r,
		client: c,
		db:     pool,
		logs:   logs,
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

// checkPosts compares the posted messages with want, in order. Timestamps must lie in
// [from, to]; log posts never ping.
func checkPosts(tb testing.TB, h *harness, want []post, from, to time.Time) {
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
			checkEmbed(tb, c.Message.Embeds[j], w.embeds[j], from, to)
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
		if c.Method != discordtest.MethodCreateMessage {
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

// checkEmbed compares got with want, apart from the timestamp, which must lie in [from, to]:
// handlers still call time.Now() until a clock is injected in 0b-modules.
func checkEmbed(tb testing.TB, got, want discord.Embed, from, to time.Time) {
	tb.Helper()
	if got.Timestamp == nil || got.Timestamp.Before(from) || got.Timestamp.After(to) {
		tb.Errorf("embed timestamp = %v, want within [%v, %v]", got.Timestamp, from, to)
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
