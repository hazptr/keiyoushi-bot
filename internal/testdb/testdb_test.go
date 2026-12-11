package testdb_test

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hazptr/keiyoushi-bot/internal/testdb"
)

func TestStoresAreIsolated(t *testing.T) {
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
	var schema string
	t.Run("inner", func(t *testing.T) {
		st := testdb.Store(t)
		if err := st.Pool.QueryRow(t.Context(), `SELECT current_schema()`).Scan(&schema); err != nil {
			t.Fatal(err)
		}
	})
	if schema == "" {
		t.Skip("inner test skipped")
	}
	conn, err := pgx.Connect(t.Context(), os.Getenv(testdb.EnvURL))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var exists bool
	if err := conn.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Errorf("schema %s still exists after its test ended", schema)
	}
}
