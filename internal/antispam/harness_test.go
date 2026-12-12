package antispam

import (
	"context"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/host"
	"github.com/hazptr/kei-kun/internal/logpost"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// The characterisation tests below pin what the module does on Discord and in the database
// for each path. They drive it the way the bot does, through a host's OnEvent (Inline, so each
// event runs to completion) with events built on discordtest.Client, then flush the log posts;
// only newHarness knows how the module is built.

const (
	guildID      = discordtest.GuildID
	ownerID      = snowflake.ID(1215000000000000010)
	userID       = snowflake.ID(1215000000000000020)
	staffRole    = snowflake.ID(1215000000000000030)
	modRole      = snowflake.ID(1215000000000000031) // moderator permissions, not a staff role
	plainRole    = snowflake.ID(1215000000000000032)
	adminRole    = snowflake.ID(1215000000000000033) // grants Administrator
	exemptRole   = snowflake.ID(1215000000000000034) // anti-spam exempt, not staff
	honeypotCh   = snowflake.ID(1215000000000000040)
	chanA        = snowflake.ID(1215000000000000041)
	chanB        = snowflake.ID(1215000000000000042)
	chanC        = snowflake.ID(1215000000000000043)
	alertCh      = snowflake.ID(1215000000000000050)
	alertRole    = snowflake.ID(1215000000000000060)
	otherGuildID = snowflake.ID(1215000000000000070)
	username     = "spam_bot"
)

// sentAt is when test message n was sent: n seconds after a fixed time. Message IDs carry it.
func sentAt(n int) time.Time {
	return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Second)
}

// messageID returns the ID of test message n.
func messageID(n int) snowflake.ID { return snowflake.New(sentAt(n)) }

// clock is the module's clock in tests: a fixed time after every test message.
func clock() time.Time { return time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC) }

// Config is the tests' view of what configures the module: newHarness splits it into the
// module's Settings, the shared settings and the host's guild.
type Config struct {
	GuildID     snowflake.ID
	Shadow      bool
	StaffRoles  []snowflake.ID
	ExemptRoles []snowflake.ID

	HoneypotChannel    snowflake.ID
	HoneypotAction     Action
	HoneypotDeleteSpan time.Duration

	Dup           DupConfig
	DupMinTextLen int
	DupTimeout    time.Duration
	AlertChannel  snowflake.ID
	AlertRoleID   snowflake.ID
}

func baseConfig() Config {
	return Config{
		GuildID:            guildID,
		StaffRoles:         []snowflake.ID{staffRole},
		ExemptRoles:        []snowflake.ID{exemptRole},
		HoneypotChannel:    honeypotCh,
		HoneypotAction:     ActionBan,
		HoneypotDeleteSpan: 24 * time.Hour,
		Dup:                DupConfig{Channels: 3, Window: time.Minute},
		DupMinTextLen:      10,
		DupTimeout:         10 * time.Minute,
		AlertChannel:       alertCh,
		AlertRoleID:        alertRole,
	}
}

type harness struct {
	svc    *dispatcher
	rest   *discordtest.Rest
	client *bot.Client
	db     dbtx
	logs   *logRecorder
	clock  *testClock
}

// testClock is the module's clock: clock() until a test moves it on.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// dbtx is what the tests need from the database to inspect and break it.
type dbtx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// newHarness builds the service on a fresh database, with a guild owned by ownerID and roles
// cached for the staff check. Rest failures are set on h.rest before sending.
func newHarness(tb testing.TB, cfg Config) *harness {
	tb.Helper()
	pool := testdb.Pool(tb)
	r := &discordtest.Rest{}
	c := discordtest.Client(r)
	c.Caches.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: guildID, OwnerID: ownerID}})
	c.Caches.AddRole(discord.Role{ID: staffRole, GuildID: guildID})
	c.Caches.AddRole(discord.Role{ID: modRole, GuildID: guildID, Permissions: discord.PermissionManageGuild |
		discord.PermissionBanMembers | discord.PermissionKickMembers | discord.PermissionModerateMembers |
		discord.PermissionManageMessages})
	c.Caches.AddRole(discord.Role{ID: adminRole, GuildID: guildID, Permissions: discord.PermissionAdministrator})
	c.Caches.AddRole(discord.Role{ID: exemptRole, GuildID: guildID})
	c.Caches.AddRole(discord.Role{ID: plainRole, GuildID: guildID, Permissions: discord.PermissionSendMessages})
	logs := &logRecorder{}
	log := slog.New(logs)
	tc := &testClock{t: clock()}
	posts := logpost.New(r, tc.now, log)
	settings := Settings{
		Shadow: cfg.Shadow, ExemptRoles: cfg.ExemptRoles,
		HoneypotChannel: cfg.HoneypotChannel, HoneypotAction: cfg.HoneypotAction, HoneypotDeleteSpan: cfg.HoneypotDeleteSpan,
		Dup: cfg.Dup, DupMinTextLen: cfg.DupMinTextLen, DupTimeout: cfg.DupTimeout, AlertRoleID: cfg.AlertRoleID,
	}
	shared := core.Shared{StaffRoles: cfg.StaffRoles, Logs: core.LogChannels{Mod: cfg.AlertChannel}}
	m := New(core.Fixed(settings), core.Fixed(shared), pool, cases.NewService(pool, core.Fixed(shared), posts, log), r,
		c.Caches, c, posts, tc.now, log)
	return &harness{
		svc:    newDispatcher(tb, cfg.GuildID, m, log, posts),
		rest:   r,
		client: c,
		db:     pool,
		logs:   logs,
		clock:  tc,
	}
}

// dispatcher delivers events the way the bot does: a host with the module as its only chain
// step, run inline, then the log posts flushed.
type dispatcher struct {
	tb    testing.TB
	m     *Module
	host  *host.Host
	posts []*logpost.Poster
}

func newDispatcher(tb testing.TB, guildID snowflake.ID, m *Module, log *slog.Logger, posts ...*logpost.Poster) *dispatcher {
	tb.Helper()
	h := host.New(host.Config{GuildID: guildID, Intents: gateway.IntentGuildMessages, Inline: true}, log)
	if err := h.Register(m); err != nil {
		tb.Fatal(err)
	}
	if err := h.Chain(m); err != nil {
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
	d.flush()
}

// flush sends what the module and its cases posted.
func (d *dispatcher) flush() {
	for _, p := range d.posts {
		p.Flush(d.tb.Context())
	}
}

// send delivers m as a MESSAGE_CREATE.
func (h *harness) send(m discord.Message) { h.svc.OnEvent(discordtest.GuildMessage(h.client, m)) }

// rejectWrites makes inserts into table fail from now on.
func (h *harness) rejectWrites(tb testing.TB, table string) {
	tb.Helper()
	if _, err := h.db.Exec(tb.Context(),
		`ALTER TABLE `+pgx.Identifier{table}.Sanitize()+` ADD CONSTRAINT test_reject CHECK (false) NOT VALID`); err != nil {
		tb.Fatalf("break %s: %v", table, err)
	}
}

// message is a plain member's message, with a role that makes nobody staff.
func message(n int, channelID snowflake.ID, content string) discord.Message {
	return discord.Message{
		ID:        messageID(n),
		ChannelID: channelID,
		Content:   content,
		Author:    discord.User{ID: userID, Username: username},
		Member:    &discord.Member{RoleIDs: []snowflake.ID{plainRole}},
	}
}

type caseRow struct {
	ID          int64
	Number      int
	Action      string
	TargetID    int64
	ModeratorID int64
	Reason      *string
	Source      string
	ExpiresAt   *time.Time
	LogChannel  *int64
	LogMessage  *int64
	Active      bool
	AuditEntry  *int64
	Extra       string
}

func (h *harness) cases(tb testing.TB) []caseRow {
	tb.Helper()
	rows, err := h.db.Query(tb.Context(), `
		SELECT id, number, action, target_id, moderator_id, reason, source, expires_at,
		       log_channel_id, log_message_id, active, audit_entry_id, extra::text
		FROM cases ORDER BY id`)
	if err != nil {
		tb.Fatalf("read cases: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[caseRow])
	if err != nil {
		tb.Fatalf("read cases: %v", err)
	}
	return out
}

type hitRow struct {
	GuildID     int64
	UserID      int64
	UserTag     string
	ChannelID   int64
	MessageID   int64
	Content     string
	Attachments string
	Action      string
	Shadow      bool
	Error       *string
	CaseID      *int64
}

func (h *harness) hits(tb testing.TB) []hitRow {
	tb.Helper()
	rows, err := h.db.Query(tb.Context(), `
		SELECT guild_id, user_id, user_tag, channel_id, message_id, content, attachments::text,
		       action, shadow, error, case_id
		FROM honeypot_hits ORDER BY id`)
	if err != nil {
		tb.Fatalf("read honeypot hits: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[hitRow])
	if err != nil {
		tb.Fatalf("read honeypot hits: %v", err)
	}
	return out
}

// checkEmbed compares got with want; the timestamp must be the clock's.
func checkEmbed(tb testing.TB, got, want discord.Embed) {
	tb.Helper()
	if got.Timestamp == nil || !got.Timestamp.Equal(clock()) {
		tb.Errorf("embed timestamp = %v, want the clock's %v", got.Timestamp, clock())
	}
	got.Timestamp, want.Timestamp = nil, nil
	if !reflect.DeepEqual(got, want) {
		tb.Errorf("embed:\n got %s\nwant %s", embedString(got), embedString(want))
	}
}

func embedString(e discord.Embed) string {
	s := "title=" + e.Title + " color=" + slog.IntValue(e.Color).String() + " desc=" + e.Description
	for _, f := range e.Fields {
		inline := f.Inline != nil && *f.Inline
		s += " | " + f.Name + "=" + f.Value + " inline=" + slog.BoolValue(inline).String()
	}
	return s
}

func strPtr(s string) *string { return &s }

func int64Ptr(n int64) *int64 { return &n }

// logRecorder is a slog handler that keeps the level and message of every record.
type logRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (l *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *logRecorder) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, r)
	return nil
}

func (l *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logRecorder) WithGroup(string) slog.Handler      { return l }

// count counts the records at level.
func (l *logRecorder) count(level slog.Level) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for i := range l.records {
		if l.records[i].Level == level {
			n++
		}
	}
	return n
}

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
