package db_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// SQLSTATE codes the constraints raise.
const (
	uniqueViolation = "23505"
	checkViolation  = "23514"
	fkViolation     = "23503"
)

// step is one statement of a constraint test and the SQLSTATE it must fail with ("" = succeeds).
type step struct {
	name, sql string
	code      string
}

// runSteps runs steps in order on a fresh schema, each in its own implicit transaction.
func runSteps(t *testing.T, steps []step) {
	t.Helper()
	pool := testdb.Pool(t)
	for _, s := range steps {
		_, err := pool.Exec(t.Context(), s.sql)
		var pgErr *pgconn.PgError
		switch {
		case s.code == "" && err != nil:
			t.Errorf("%s: %v", s.name, err)
		case s.code != "" && !errors.As(err, &pgErr):
			t.Errorf("%s: err = %v, want SQLSTATE %s", s.name, err, s.code)
		case s.code != "" && pgErr.Code != s.code:
			t.Errorf("%s: SQLSTATE %s (%s), want %s", s.name, pgErr.Code, pgErr.Message, s.code)
		}
	}
}

func TestScheduledActionsConstraints(t *testing.T) {
	t.Parallel()
	const unban = `INSERT INTO scheduled_actions (guild_id, action, target_id, run_at) VALUES `
	runSteps(t, []step{
		{"first pending unban", unban + `(1, 'unban', 10, now())`, ""},
		{"second pending unban of the target", unban + `(1, 'unban', 10, now() + interval '1 day')`, uniqueViolation},
		{"pending unban of another target", unban + `(1, 'unban', 11, now())`, ""},
		{"pending unban in another guild", unban + `(2, 'unban', 10, now())`, ""},
		{"pending unlock of the same ID", unban + `(1, 'unlock', 10, now())`, ""},
		{"untimeout is not scheduled", unban + `(1, 'untimeout', 12, now())`, checkViolation},
		{"cancel the pending unban", `UPDATE scheduled_actions SET state = 'cancelled', finished_at = now()
			WHERE guild_id = 1 AND target_id = 10 AND action = 'unban' AND state = 'pending'`, ""},
		{"new pending unban after the cancel", unban + `(1, 'unban', 10, now())`, ""},
		{"finished without finished_at", `UPDATE scheduled_actions SET state = 'done' WHERE target_id = 11`, checkViolation},
		{"pending with finished_at", `UPDATE scheduled_actions SET finished_at = now() WHERE target_id = 11`, checkViolation},
		{"unknown state", `UPDATE scheduled_actions SET state = 'running' WHERE target_id = 11`, checkViolation},
	})
}

// TestScheduledActionsClaim: runners claiming due rows with FOR UPDATE SKIP LOCKED get disjoint
// rows without waiting, and a cancel after the run finds the row finished.
func TestScheduledActionsClaim(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `INSERT INTO scheduled_actions (guild_id, action, target_id, run_at) VALUES
		(1, 'unban', 10, now() - interval '2 minutes'), (1, 'unban', 11, now() - interval '1 minute'),
		(1, 'unban', 12, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	const claim = `SELECT target_id FROM scheduled_actions WHERE state = 'pending' AND run_at <= now()
		ORDER BY run_at LIMIT 1 FOR UPDATE SKIP LOCKED`

	var claimed []int64
	var txs []pgx.Tx
	defer func() {
		for _, tx := range txs {
			_ = tx.Rollback(ctx) // no-op after commit
		}
	}()
	for range 3 {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		txs = append(txs, tx)
		var target int64
		err = tx.QueryRow(ctx, claim).Scan(&target)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		claimed = append(claimed, target)
	}
	if !slices.Equal(claimed, []int64{10, 11}) {
		t.Errorf("claimed %v, want [10 11]: each due row once, the future one not at all", claimed)
	}

	if _, err := txs[0].Exec(ctx, `UPDATE scheduled_actions SET state = 'done', finished_at = now() WHERE target_id = 10`); err != nil {
		t.Fatal(err)
	}
	if err := txs[0].Commit(ctx); err != nil {
		t.Fatal(err)
	}
	tag, err := pool.Exec(ctx, `UPDATE scheduled_actions SET state = 'cancelled', finished_at = now()
		WHERE target_id = 10 AND state = 'pending'`)
	if err != nil || tag.RowsAffected() != 0 {
		t.Errorf("cancel after the run: %d rows (err %v), want 0", tag.RowsAffected(), err)
	}
}

// upsertUnban is the statement docs/architecture.md prescribes for scheduling a tempban's end:
// it replaces the target's pending unban, if any.
const upsertUnban = `INSERT INTO scheduled_actions (guild_id, action, target_id, run_at, case_id, payload)
	VALUES ($1, 'unban', $2, $3, NULL, $4)
	ON CONFLICT (guild_id, target_id, action) WHERE state = 'pending'
	DO UPDATE SET run_at = EXCLUDED.run_at, case_id = EXCLUDED.case_id, payload = EXCLUDED.payload,
		attempts = 0, last_error = NULL`

// TestScheduledActionsUpsert: two tempbans of one target in concurrent transactions leave one
// pending unban, the later one's: the second upsert waits for the first and then updates it.
func TestScheduledActionsUpsert(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }() // no-op after commit
	second, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(ctx) }() // no-op after commit
	var secondPID int
	if err = second.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&secondPID); err != nil {
		t.Fatal(err)
	}

	runAt := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if _, err = first.Exec(ctx, upsertUnban, 1, 10, runAt, `{"n": 1}`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, upsertErr := second.Exec(ctx, upsertUnban, 1, 10, runAt.Add(time.Hour), `{"n": 2}`)
		done <- upsertErr
	}()
	// Wait (bounded by the test's context) until the second upsert waits on the first.
	for {
		var waiting bool
		if err = pool.QueryRow(ctx, `SELECT coalesce(wait_event_type = 'Lock', false) FROM pg_stat_activity
			WHERE pid = $1`, secondPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
	}
	if err = first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if err = second.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var n int
	var got time.Time
	var payload string
	err = pool.QueryRow(ctx, `SELECT count(*), max(run_at), max(payload::text) FROM scheduled_actions
		WHERE guild_id = 1 AND target_id = 10 AND state = 'pending'`).Scan(&n, &got, &payload)
	if err != nil || n != 1 || !got.Equal(runAt.Add(time.Hour)) || payload != `{"n": 2}` {
		t.Errorf("pending = %d, run_at %v, payload %s (err %v); want one, the second tempban's", n, got, payload, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM scheduled_actions`).Scan(&n); err != nil || n != 1 {
		t.Errorf("rows = %d (err %v), want 1", n, err)
	}
}

func TestTagNamesConstraints(t *testing.T) {
	t.Parallel()
	const name = `INSERT INTO tag_names (guild_id, name, tag_id, is_primary) VALUES `
	runSteps(t, []step{
		{"tags", `INSERT INTO tags (id, guild_id, content, owner_id) VALUES (1, 1, 'a', 9), (2, 1, 'b', 9), (3, 2, 'c', 9), (4, 1, 'd', 9)`, ""},
		{"primary name", name + `(1, 'rules', 1, true)`, ""},
		{"second primary of the tag", name + `(1, 'rules2', 1, true)`, uniqueViolation},
		{"alias", name + `(1, 'r', 1, false)`, ""},
		{"other tag's primary taking an alias", name + `(1, 'R', 2, true)`, uniqueViolation},
		{"alias taking another tag's name", name + `(1, 'RULES', 2, false)`, uniqueViolation},
		{"same name in another guild", name + `(2, 'rules', 3, true)`, ""},
		{"name pointing at another guild's tag", name + `(1, 'faq', 3, false)`, fkViolation},
		{"non-ASCII name", name + `(1, 'Émoji', 4, true)`, ""},
		{"its lower case for another tag", name + `(1, 'émoji', 2, false)`, uniqueViolation},
		{"64 characters", name + `(1, '` + strings.Repeat("é", 64) + `', 4, false)`, ""},
		{"65 characters", name + `(1, '` + strings.Repeat("x", 65) + `', 4, false)`, checkViolation},
		{"empty name", name + `(1, '', 2, true)`, checkViolation},
		{"leading space", name + `(1, ' faq', 2, true)`, checkViolation},
		{"trailing space", name + `(1, 'faq ', 2, true)`, checkViolation},
		{"newline", name + `(1, E'f\naq', 2, true)`, checkViolation},
		{"deleting the tag frees its names", `DELETE FROM tags WHERE id = 1`, ""},
		{"freed name", name + `(1, 'Rules', 2, true)`, ""},
	})
}

// TestTagNameRules runs the statements docs/architecture.md prescribes for the tags package:
// promoting an alias (demote, then promote) and removing an alias (never the primary name).
func TestTagNameRules(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `
		INSERT INTO tags (id, guild_id, content, owner_id) VALUES (1, 1, 'a', 9);
		INSERT INTO tag_names (guild_id, name, tag_id, is_primary) VALUES (1, 'rules', 1, true), (1, 'r', 1, false)`); err != nil {
		t.Fatal(err)
	}
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE tag_names SET is_primary = false WHERE tag_id = $1 AND is_primary`, 1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE tag_names SET is_primary = true
			WHERE guild_id = $1 AND lower(name) = lower($2) AND tag_id = $3`, 1, "R", 1)
		return err
	})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	var primary string
	if err := pool.QueryRow(ctx, `SELECT name FROM tag_names WHERE tag_id = 1 AND is_primary`).Scan(&primary); err != nil || primary != "r" {
		t.Errorf("primary = %q (err %v), want r", primary, err)
	}

	const removeAlias = `DELETE FROM tag_names WHERE guild_id = $1 AND lower(name) = lower($2) AND NOT is_primary`
	for _, tt := range []struct {
		name string
		want int64
	}{{"R", 0}, {"RULES", 1}} {
		tag, err := pool.Exec(ctx, removeAlias, 1, tt.name)
		if err != nil || tag.RowsAffected() != tt.want {
			t.Errorf("remove alias %q: %d rows (err %v), want %d", tt.name, tag.RowsAffected(), err, tt.want)
		}
	}
}

func TestCasesAuditEntry(t *testing.T) {
	t.Parallel()
	const c = `INSERT INTO cases (guild_id, number, action, target_id, moderator_id, source, audit_entry_id) VALUES `
	runSteps(t, []step{
		{"audit case with its entry", c + `(1, 1, 'ban', 10, 20, 'audit', 500)`, ""},
		{"replayed entry", c + `(1, 2, 'ban', 10, 20, 'audit', 500)`, uniqueViolation},
		{"audit case without an entry", c + `(1, 3, 'ban', 10, 20, 'audit', NULL)`, checkViolation},
		{"bot case with an entry", c + `(1, 4, 'ban', 10, 20, 'bot', 501)`, checkViolation},
		{"antispam case with an entry", c + `(1, 5, 'ban', 10, 20, 'antispam', 502)`, checkViolation},
		{"antispam case", c + `(1, 6, 'ban', 10, 20, 'antispam', NULL)`, ""},
	})
}

// TestCasesPairs: a case's post is a channel and a message, and a reason edit a who and a when;
// neither half is stored alone.
func TestCasesPairs(t *testing.T) {
	t.Parallel()
	const c = `INSERT INTO cases (guild_id, number, action, target_id, moderator_id, log_channel_id, log_message_id,
		reason_edited_by, reason_edited_at) VALUES `
	runSteps(t, []step{
		{"neither", c + `(1, 1, 'warn', 10, 20, NULL, NULL, NULL, NULL)`, ""},
		{"both", c + `(1, 2, 'warn', 10, 20, 30, 40, 50, now())`, ""},
		{"channel without message", c + `(1, 3, 'warn', 10, 20, 30, NULL, NULL, NULL)`, checkViolation},
		{"message without channel", c + `(1, 4, 'warn', 10, 20, NULL, 40, NULL, NULL)`, checkViolation},
		{"editor without time", c + `(1, 5, 'warn', 10, 20, NULL, NULL, 50, NULL)`, checkViolation},
		{"time without editor", c + `(1, 6, 'warn', 10, 20, NULL, NULL, NULL, now())`, checkViolation},
		{"log detail not a list", `INSERT INTO cases (guild_id, number, action, target_id, moderator_id, log_extra)
			VALUES (1, 7, 'warn', 10, 20, '{}')`, checkViolation},
	})
}

// TestSchemaShape pins columns and indexes removed on purpose: derived or per-message state
// isn't stored, and the message cache keeps only the indexes its queries use.
func TestSchemaShape(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	for _, col := range [][2]string{{"xp", "level"}, {"stickies", "messages_since"}} {
		var n int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`, col[0], col[1]).Scan(&n)
		if err != nil || n != 0 {
			t.Errorf("%s.%s: %d columns (err %v), want none", col[0], col[1], n, err)
		}
	}
	rows, err := pool.Query(ctx, `SELECT indexname FROM pg_indexes
		WHERE schemaname = current_schema() AND tablename = 'message_cache' ORDER BY indexname`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"message_cache_created_idx", "message_cache_pkey"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("message_cache indexes = %v (err %v), want %v", got, err, want)
	}
}

// openURL opens a pool on url, closed when tb ends.
func openURL(tb testing.TB, url string) *pgxpool.Pool {
	tb.Helper()
	pool, err := db.Open(tb.Context(), url)
	if err != nil {
		tb.Fatalf("open: %v", err)
	}
	tb.Cleanup(pool.Close)
	return pool
}

// TestMigrateConcurrent: migrators starting together on one schema apply each migration once.
// goose's version table exists already (as on a deployed database getting a new migration), so
// without the lock they would all run the first CREATE TABLE at once.
func TestMigrateConcurrent(t *testing.T) {
	t.Parallel()
	url := testdb.URL(t)
	const n = 6
	pools := make([]*pgxpool.Pool, n)
	for i := range pools {
		pools[i] = openURL(t, url)
	}
	// goose's own definition (its Postgres dialect), with the zero version it starts from.
	if _, err := pools[0].Exec(t.Context(), `
		CREATE TABLE goose_db_version (
			id integer PRIMARY KEY GENERATED BY DEFAULT AS IDENTITY,
			version_id bigint NOT NULL,
			is_applied boolean NOT NULL,
			tstamp timestamp NOT NULL DEFAULT now()
		);
		INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, true)`); err != nil {
		t.Fatal(err)
	}
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, p := range pools {
		wg.Go(func() {
			<-start
			errs[i] = db.Migrate(t.Context(), p, slog.New(slog.DiscardHandler))
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("migrator %d: %v", i, err)
		}
	}
	var applied, distinct int
	err := pools[0].QueryRow(t.Context(),
		`SELECT count(*), count(DISTINCT version_id) FROM goose_db_version WHERE version_id > 0`).Scan(&applied, &distinct)
	if err != nil || applied != distinct || applied == 0 {
		t.Errorf("goose_db_version: %d rows for %d versions (err %v), want one each", applied, distinct, err)
	}
}

// recorder is a slog handler keeping record messages.
type recorder struct {
	mu   sync.Mutex
	msgs []string
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	r.msgs = append(r.msgs, rec.Message)
	r.mu.Unlock()
	return nil
}

func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func (r *recorder) has(msg string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.msgs, msg)
}

// TestMigrateWaitsForLock: while another session holds the schema's migration lock, Migrate
// says it waits, waits in the server (a waiting advisory lock in pg_locks) and changes nothing;
// once the lock is released, it runs.
func TestMigrateWaitsForLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := testdb.URL(t)
	holder, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close(context.WithoutCancel(ctx)) }() // test connection
	// The same key as db's lockKey: the lock of this connection's schema.
	const key = `hashtextextended('kei-kun migrations ' || coalesce(current_schema(), ''), 0)`
	if _, lockErr := holder.Exec(ctx, `SELECT pg_advisory_lock(`+key+`)`); lockErr != nil {
		t.Fatal(lockErr)
	}

	pool := openURL(t, url)
	logs := &recorder{}
	done := make(chan error, 1)
	go func() { done <- db.Migrate(ctx, pool, slog.New(logs)) }()

	// Wait (bounded by the test's context) until the migrator's lock request is queued.
	for {
		var waiting bool
		err := holder.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND ((classid::bigint << 32) | objid::bigint) = `+key+`)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("Migrate returned while another session held the lock: %v", err)
		default:
		}
	}
	if !logs.has("waiting for another migrator") {
		t.Error("no log line about waiting for the lock")
	}
	var exists bool
	if err := holder.QueryRow(ctx, `SELECT to_regclass('message_cache') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Errorf("schema changed while locked: message_cache exists = %v (err %v)", exists, err)
	}

	if _, err := holder.Exec(ctx, `SELECT pg_advisory_unlock(`+key+`)`); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("Migrate after release: %v", err)
	}
}
