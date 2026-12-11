package db_test

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/testdb"
)

func TestMigrateIsIdempotent(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	for _, table := range []string{
		"guild_config", "case_counters", "cases", "scheduled_actions", "tags", "tag_aliases",
		"autoresponses", "stickies", "xp", "level_roles", "message_cache", "honeypot_hits",
	} {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Errorf("table %s: %v", table, err)
		}
	}
}

func TestInTx(t *testing.T) {
	t.Parallel()
	errFail := errors.New("fail")
	tests := []struct {
		name   string
		fail   error // returned after the insert
		panics bool  // panic after the insert
		want   int   // rows left
	}{
		{name: "commit", want: 1},
		{name: "rollback on error", fail: errFail},
		{name: "rollback on panic", panics: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pool := testdb.Pool(t)
			ctx := t.Context()
			func() {
				defer func() {
					if r := recover(); (r != nil) != tt.panics {
						t.Errorf("recovered %v, want a panic: %v", r, tt.panics)
					}
				}()
				err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `INSERT INTO case_counters (guild_id, last_number) VALUES (1, 1)`); err != nil {
						return err
					}
					if tt.panics {
						panic("boom") //nolint:forbidigo // the panic path is what is tested
					}
					return tt.fail
				})
				if !errors.Is(err, tt.fail) {
					t.Errorf("err = %v, want %v", err, tt.fail)
				}
			}()
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM case_counters`).Scan(&n); err != nil || n != tt.want {
				t.Errorf("rows = %d (err %v), want %d", n, err, tt.want)
			}
		})
	}
}
