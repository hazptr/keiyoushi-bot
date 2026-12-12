package db_test

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"testing"
	"time"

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
		"guild_settings", "guild_settings_audit", "case_counters", "cases", "scheduled_actions", "tags", "tag_names",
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

// TestOpenPasswordFromEnv: a URL without a password takes it from PGPASSWORD, which is how
// compose passes it (no password in DATABASE_URL).
func TestOpenPasswordFromEnv(t *testing.T) {
	base, err := url.Parse(testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	password, ok := base.User.Password()
	if !ok {
		t.Skip("the test database URL has no password")
	}
	base.User = url.User(base.User.Username())
	tests := []struct {
		name, password string
		ok             bool
	}{
		{"right password", password, true},
		{"wrong password", password + "x", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PGPASSWORD", tt.password)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			pool, err := db.Open(ctx, base.String())
			if err == nil {
				pool.Close()
			}
			if (err == nil) != tt.ok {
				t.Errorf("Open: %v, want success: %v", err, tt.ok)
			}
		})
	}
}

// TestConnectFailsFast: Connect makes one attempt; a server that isn't there is an error within
// the timeout, not after Open's wait for the context.
func TestConnectFailsFast(t *testing.T) {
	t.Parallel()
	start := time.Now()
	pool, err := db.Connect(t.Context(), "postgres://x@127.0.0.1:1/x?sslmode=disable", 2*time.Second)
	if err == nil {
		pool.Close()
		t.Fatal("connected to nothing")
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %v", took)
	}
}

// TestConnectRefusedLogin: a wrong password fails at once too.
func TestConnectRefusedLogin(t *testing.T) {
	t.Parallel()
	u, err := url.Parse(testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	ok, err := db.Connect(t.Context(), u.String(), 5*time.Second)
	if err != nil {
		t.Fatalf("right password: %v", err)
	}
	ok.Close()
	u.User = url.UserPassword(u.User.Username(), "wrong")
	if pool, err := db.Connect(t.Context(), u.String(), 5*time.Second); err == nil {
		pool.Close()
		t.Fatal("connected with a wrong password")
	}
}
