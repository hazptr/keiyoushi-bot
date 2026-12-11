package testdb_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hazptr/keiyoushi-bot/internal/testdb"
)

func TestStoresAreIsolated(t *testing.T) {
	t.Parallel()
	a, b := testdb.Store(t), testdb.Store(t)
	ctx := t.Context()
	if _, err := a.Pool.Exec(ctx, `INSERT INTO case_counters (guild_id, last_number) VALUES (1, 41)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := b.Pool.QueryRow(ctx, `SELECT count(*) FROM case_counters`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("second store sees %d rows (err %v), want 0", n, err)
	}
}

func TestSchemaDroppedAfterTest(t *testing.T) {
	t.Parallel()
	var schema string
	// The parent's cleanup runs once the subtest and its own cleanups have finished.
	t.Cleanup(func() {
		if schema == "" {
			return // the subtest skipped or failed
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, os.Getenv(testdb.EnvURL))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := conn.Close(ctx); err != nil {
				t.Errorf("close connection: %v", err)
			}
		}()
		var exists bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Errorf("schema %s still exists after its test ended", schema)
		}
	})
	t.Run("inner", func(t *testing.T) {
		t.Parallel()
		st := testdb.Store(t)
		if err := st.Pool.QueryRow(t.Context(), `SELECT current_schema()`).Scan(&schema); err != nil {
			t.Fatal(err)
		}
	})
}
