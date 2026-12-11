package cases_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// ts returns a timestamp Postgres round-trips exactly (microsecond precision, UTC).
func ts(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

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

func readCase(tb testing.TB, q db.DBTX, id int64) caseRow {
	tb.Helper()
	var r caseRow
	err := q.QueryRow(tb.Context(), `
		SELECT number, action, source, target_id, moderator_id, reason, expires_at, log_channel_id, log_message_id, active, extra
		FROM cases WHERE id = $1`, id).
		Scan(&r.number, &r.action, &r.source, &r.target, &r.moderator, &r.reason, &r.expires, &r.logChannel, &r.logMessage,
			&r.active, &r.extra)
	if err != nil {
		tb.Fatalf("read case %d: %v", id, err)
	}
	return r
}

func TestCreate(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	svc := cases.NewService()
	ctx := t.Context()
	expires := ts(time.Now().Add(time.Hour))

	c, err := svc.Create(ctx, pool, cases.New{
		GuildID: 1, Action: "timeout", TargetID: 5, ModeratorID: 6,
		Reason: "spam", Source: "antispam", ExpiresAt: &expires, Extra: map[string]any{"k": "v"},
	})
	if err != nil || c.Number != 1 || c.ID == 0 {
		t.Fatalf("first case: %+v err=%v", c, err)
	}
	r := readCase(t, pool, c.ID)
	if r.number != 1 || r.action != "timeout" || r.source != "antispam" || r.target != 5 || r.moderator != 6 ||
		r.reason == nil || *r.reason != "spam" || r.expires == nil || !r.expires.Equal(expires) || !r.active ||
		r.extra["k"] != "v" || r.logChannel != nil || r.logMessage != nil {
		t.Errorf("case read back as %+v", r)
	}

	// Defaults: source "bot", empty reason stored as NULL, extra {}.
	c2, err := svc.Create(ctx, pool, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6})
	if err != nil || c2.Number != 2 {
		t.Fatalf("second case: %+v err=%v", c2, err)
	}
	r = readCase(t, pool, c2.ID)
	if r.source != "bot" || r.reason != nil || r.expires != nil || len(r.extra) != 0 {
		t.Errorf("defaults: %+v", r)
	}

	// Numbers are per guild.
	if c, err := svc.Create(ctx, pool, cases.New{GuildID: 2, Action: "ban", TargetID: 5, ModeratorID: 6}); err != nil || c.Number != 1 {
		t.Errorf("other guild: %+v err=%v, want number 1", c, err)
	}
}

func TestCreateRejectedLeavesNoGap(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	svc := cases.NewService()
	ctx := t.Context()
	for _, c := range []struct {
		name string
		bad  cases.New
	}{
		{"unknown action", cases.New{GuildID: 1, Action: "explode", TargetID: 5, ModeratorID: 6}},
		{"unknown source", cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6, Source: "nowhere"}},
	} {
		if got, err := svc.Create(ctx, pool, c.bad); err == nil || got != (cases.Case{}) {
			t.Errorf("%s: %+v err=%v, want a zero case and a check constraint error", c.name, got, err)
		}
	}
	// The counter increment rolled back with the failed insert.
	if c, err := svc.Create(ctx, pool, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6}); err != nil || c.Number != 1 {
		t.Errorf("after rejected cases: %+v err=%v, want number 1", c, err)
	}
}

func TestCreateConcurrentNumbersAreUnique(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	svc := cases.NewService()
	ctx := t.Context()
	const workers = 20
	numbers := make([]int, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			var c cases.Case
			c, errs[i] = svc.Create(ctx, pool, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6})
			numbers[i] = c.Number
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

func TestSetLogMessage(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	svc := cases.NewService()
	ctx := t.Context()
	c, err := svc.Create(ctx, pool, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetLogMessage(ctx, pool, c.ID, 7, 8); err != nil {
		t.Fatal(err)
	}
	r := readCase(t, pool, c.ID)
	if r.logChannel == nil || *r.logChannel != 7 || r.logMessage == nil || *r.logMessage != 8 {
		t.Errorf("log message: channel=%v message=%v", r.logChannel, r.logMessage)
	}
}

func TestCreateInTransaction(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	svc := cases.NewService()
	ctx := t.Context()
	errLater := errors.New("later step failed")
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := svc.Create(ctx, tx, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6}); err != nil {
			return err
		}
		return errLater
	})
	if !errors.Is(err, errLater) {
		t.Fatalf("err = %v", err)
	}
	// The rolled-back case took its number with it.
	if c, err := svc.Create(ctx, pool, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6}); err != nil || c.Number != 1 {
		t.Errorf("after rollback: %+v err=%v, want number 1", c, err)
	}
}
