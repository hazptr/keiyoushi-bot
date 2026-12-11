package store_test

import (
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"

	"github.com/hazptr/keiyoushi-bot/internal/store"
	"github.com/hazptr/keiyoushi-bot/internal/testdb"
)

// ts returns a timestamp Postgres round-trips exactly (microsecond precision, UTC).
func ts(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

func TestMigrateIsIdempotent(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	if err := st.Migrate(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	for _, table := range []string{
		"guild_config", "case_counters", "cases", "scheduled_actions", "tags", "tag_aliases",
		"autoresponses", "stickies", "xp", "level_roles", "message_cache", "honeypot_hits",
	} {
		var n int
		if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Errorf("table %s: %v", table, err)
		}
	}
}

func TestUpsertMessage(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	created := ts(time.Now().Add(-time.Minute))
	m := store.CachedMessage{
		MessageID: snowflake.New(created), GuildID: 1, ChannelID: 2, AuthorID: 3, AuthorTag: "before", AuthorBot: true,
		Content: "hello", CreatedAt: created,
		Attachments: []store.Attachment{{
			ID: 9, Filename: "a.png", URL: "https://cdn/a.png", ProxyURL: "https://media/a.png",
			Size: 10, ContentType: "image/png",
		}},
	}
	if err := st.UpsertMessage(ctx, m); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.Message(ctx, m.MessageID)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if got.GuildID != 1 || got.ChannelID != 2 || got.AuthorID != 3 || got.AuthorTag != "before" || !got.AuthorBot ||
		got.Content != "hello" || !got.CreatedAt.Equal(created) || got.EditedAt != nil {
		t.Errorf("first insert read back as %+v", got)
	}
	if !slices.Equal(got.Attachments, m.Attachments) {
		t.Errorf("attachments = %+v, want %+v", got.Attachments, m.Attachments)
	}

	// An edit replaces content, attachments, edited_at and author_tag, and nothing else.
	edited := ts(time.Now())
	upd := m
	upd.ChannelID, upd.AuthorID, upd.AuthorBot, upd.CreatedAt = 20, 30, false, edited
	upd.AuthorTag, upd.Content, upd.Attachments, upd.EditedAt = "after", "edited", nil, &edited
	if err = st.UpsertMessage(ctx, upd); err != nil {
		t.Fatal(err)
	}
	got, _, err = st.Message(ctx, m.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "edited" || got.AuthorTag != "after" || got.EditedAt == nil || !got.EditedAt.Equal(edited) {
		t.Errorf("updated fields: %+v", got)
	}
	if got.ChannelID != 2 || got.AuthorID != 3 || !got.AuthorBot || !got.CreatedAt.Equal(created) {
		t.Errorf("fields that must not change on edit: %+v", got)
	}
	if got.Attachments == nil || len(got.Attachments) != 0 {
		t.Errorf("nil attachments should read back as an empty list, got %#v", got.Attachments)
	}
}

func TestMessageMissing(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	if _, ok, err := st.Message(t.Context(), 12345); ok || err != nil {
		t.Fatalf("missing message: ok=%v err=%v", ok, err)
	}
}

func TestMessages(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	base := ts(time.Now().Add(-time.Hour))
	var ids []snowflake.ID
	// Insert newest first, so ordering comes from the query, not insertion order.
	for i := 3; i >= 1; i-- {
		at := base.Add(time.Duration(i) * time.Second)
		id := snowflake.New(at)
		ids = append(ids, id)
		if err := st.UpsertMessage(ctx, store.CachedMessage{MessageID: id, GuildID: 1, ChannelID: 2, AuthorID: 3, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.Messages(ctx, append(slices.Clone(ids), 999))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d messages, want 3 (the unknown id is skipped)", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].MessageID >= got[i].MessageID {
			t.Errorf("not oldest first: %d before %d", got[i-1].MessageID, got[i].MessageID)
		}
	}
	for _, c := range []struct {
		name string
		ids  []snowflake.ID
	}{
		{"nil", nil},
		{"empty", []snowflake.ID{}},
		{"unknown only", []snowflake.ID{999}},
	} {
		got, err := st.Messages(ctx, c.ids)
		if err != nil || len(got) != 0 {
			t.Errorf("%s: Messages = %v, %v; want nothing", c.name, got, err)
		}
	}
}

func TestPurgeMessages(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	cutoff := ts(time.Now().Add(-7 * 24 * time.Hour))
	at := map[string]time.Time{
		"older":     cutoff.Add(-time.Hour),
		"justolder": cutoff.Add(-time.Microsecond),
		"atcutoff":  cutoff,
		"newer":     cutoff.Add(time.Hour),
	}
	ids := map[string]snowflake.ID{}
	i := 0
	for name, created := range at {
		i++
		ids[name] = snowflake.ID(1000 + i)
		if err := st.UpsertMessage(ctx, store.CachedMessage{
			MessageID: ids[name], GuildID: 1, ChannelID: 2, AuthorID: 3,
			CreatedAt: created,
		}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.PurgeMessages(ctx, cutoff)
	if err != nil || n != 2 {
		t.Fatalf("purge: n=%d err=%v, want 2", n, err)
	}
	for name, want := range map[string]bool{"older": false, "justolder": false, "atcutoff": true, "newer": true} {
		if _, ok, err := st.Message(ctx, ids[name]); err != nil || ok != want {
			t.Errorf("%s: kept=%v err=%v, want kept=%v", name, ok, err, want)
		}
	}
	if n, err := st.PurgeMessages(ctx, cutoff); err != nil || n != 0 {
		t.Errorf("second purge: n=%d err=%v, want 0", n, err)
	}
}

type caseRow struct {
	number                 int
	action, source         string
	target, moderator      int64
	reason                 *string
	expires                *time.Time
	logChannel, logMessage *int64
	active                 bool
	extra                  map[string]any
}

func readCase(tb testing.TB, st *store.Store, id int64) caseRow {
	tb.Helper()
	var r caseRow
	err := st.Pool.QueryRow(tb.Context(), `
		SELECT number, action, source, target_id, moderator_id, reason, expires_at, log_channel_id, log_message_id, active, extra
		FROM cases WHERE id = $1`, id).
		Scan(&r.number, &r.action, &r.source, &r.target, &r.moderator, &r.reason, &r.expires, &r.logChannel, &r.logMessage,
			&r.active, &r.extra)
	if err != nil {
		tb.Fatalf("read case %d: %v", id, err)
	}
	return r
}

func TestCreateCase(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	expires := ts(time.Now().Add(time.Hour))

	id, n, err := st.CreateCase(ctx, store.Case{
		GuildID: 1, Action: "timeout", TargetID: 5, ModeratorID: 6,
		Reason: "spam", Source: "antispam", ExpiresAt: &expires, Extra: map[string]any{"k": "v"},
	})
	if err != nil || n != 1 {
		t.Fatalf("first case: n=%d err=%v", n, err)
	}
	r := readCase(t, st, id)
	if r.number != 1 || r.action != "timeout" || r.source != "antispam" || r.target != 5 || r.moderator != 6 ||
		r.reason == nil || *r.reason != "spam" || r.expires == nil || !r.expires.Equal(expires) || !r.active ||
		r.extra["k"] != "v" || r.logChannel != nil || r.logMessage != nil {
		t.Errorf("case read back as %+v", r)
	}

	// Defaults: source "bot", empty reason stored as NULL, extra {}.
	id2, n2, err := st.CreateCase(ctx, store.Case{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6})
	if err != nil || n2 != 2 {
		t.Fatalf("second case: n=%d err=%v", n2, err)
	}
	r = readCase(t, st, id2)
	if r.source != "bot" || r.reason != nil || r.expires != nil || len(r.extra) != 0 {
		t.Errorf("defaults: %+v", r)
	}

	// Numbers are per guild.
	if _, n, err := st.CreateCase(ctx, store.Case{GuildID: 2, Action: "ban", TargetID: 5, ModeratorID: 6}); err != nil || n != 1 {
		t.Errorf("other guild: n=%d err=%v, want 1", n, err)
	}
}

func TestCreateCaseRejectedLeavesNoGap(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	for _, c := range []struct {
		name string
		bad  store.Case
	}{
		{"unknown action", store.Case{GuildID: 1, Action: "explode", TargetID: 5, ModeratorID: 6}},
		{"unknown source", store.Case{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6, Source: "nowhere"}},
	} {
		if id, n, err := st.CreateCase(ctx, c.bad); err == nil || id != 0 || n != 0 {
			t.Errorf("%s: id=%d n=%d err=%v, want 0, 0 and a check constraint error", c.name, id, n, err)
		}
	}
	// The counter increment rolled back with the failed insert.
	if _, n, err := st.CreateCase(ctx, store.Case{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6}); err != nil || n != 1 {
		t.Errorf("after rejected cases: n=%d err=%v, want 1", n, err)
	}
}

func TestCreateCaseConcurrentNumbersAreUnique(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	const workers = 20
	numbers := make([]int, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			_, numbers[i], errs[i] = st.CreateCase(ctx, store.Case{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6})
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(numbers)
	for i, n := range numbers {
		if n != i+1 {
			t.Fatalf("numbers = %v, want 1..%d", numbers, workers)
		}
	}
}

func TestSetCaseLogMessage(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	id, _, err := st.CreateCase(ctx, store.Case{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetCaseLogMessage(ctx, id, 7, 8); err != nil {
		t.Fatal(err)
	}
	r := readCase(t, st, id)
	if r.logChannel == nil || *r.logChannel != 7 || r.logMessage == nil || *r.logMessage != 8 {
		t.Errorf("log message: channel=%v message=%v", r.logChannel, r.logMessage)
	}
}

func TestRecordHoneypotHit(t *testing.T) {
	t.Parallel()
	st := testdb.Store(t)
	ctx := t.Context()
	caseID, _, err := st.CreateCase(ctx, store.Case{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6, Source: "antispam"})
	if err != nil {
		t.Fatal(err)
	}
	atts := []store.Attachment{{ID: 4, Filename: "x.png", URL: "https://cdn/x.png", Size: 3}}
	if err = st.RecordHoneypotHit(ctx, store.HoneypotHit{
		GuildID: 1, UserID: 5, UserTag: "spammer", ChannelID: 2, MessageID: 3,
		Content: "buy now", Attachments: atts, Action: "ban", CaseID: caseID,
	}); err != nil {
		t.Fatal(err)
	}
	if err = st.RecordHoneypotHit(ctx, store.HoneypotHit{
		GuildID: 1, UserID: 5, ChannelID: 2, MessageID: 4,
		Action: "softban", Shadow: true, Error: "403 Missing Permissions",
	}); err != nil {
		t.Fatal(err)
	}

	type hit struct {
		tag, content, action string
		atts                 []store.Attachment
		shadow               bool
		errText              *string
		caseID               *int64
	}
	rows, err := st.Pool.Query(ctx, `SELECT user_tag, content, action, attachments, shadow, error, case_id
		FROM honeypot_hits WHERE guild_id = 1 AND user_id = 5 ORDER BY message_id`)
	if err != nil {
		t.Fatal(err)
	}
	// CollectRows closes rows on every path, including a failed scan.
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (hit, error) {
		var h hit
		scanErr := row.Scan(&h.tag, &h.content, &h.action, &h.atts, &h.shadow, &h.errText, &h.caseID)
		return h, scanErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("got %d hits, want 2", len(hits))
	}
	if h := hits[0]; h.tag != "spammer" || h.content != "buy now" || h.action != "ban" || h.shadow || h.errText != nil ||
		h.caseID == nil || *h.caseID != caseID || !slices.Equal(h.atts, atts) {
		t.Errorf("live hit: %+v", h)
	}
	if h := hits[1]; h.action != "softban" || !h.shadow || h.errText == nil || *h.errText != "403 Missing Permissions" ||
		h.caseID != nil || h.atts == nil || len(h.atts) != 0 {
		t.Errorf("shadow hit (no case, nil attachments -> []): %+v", h)
	}

	if err := st.RecordHoneypotHit(ctx, store.HoneypotHit{
		GuildID: 1, UserID: 5, ChannelID: 2, MessageID: 5,
		Action: "timeout",
	}); err == nil {
		t.Error("action outside ban/softban: want a check constraint error")
	}
}
