// Package testdb gives integration tests an isolated, migrated database.
//
// Tests run against the Postgres server named by KEIKUN_TEST_DATABASE_URL. Each call creates a
// fresh schema on that server, points a new connection pool at it through search_path, and
// drops the schema when the test ends, so tests can run in parallel and never see each
// other's rows. Without KEIKUN_TEST_DATABASE_URL the test is skipped, unless
// KEIKUN_TEST_DB_REQUIRED is set (CI sets it), in which case it fails.
//
// `make test-db` starts a throwaway server and sets both variables.
package testdb

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/db"
)

// Environment variables read by this package.
const (
	EnvURL      = "KEIKUN_TEST_DATABASE_URL"
	EnvRequired = "KEIKUN_TEST_DB_REQUIRED"
)

// setupTimeout bounds creating, migrating and dropping a test schema.
const setupTimeout = 30 * time.Second

// URL returns a connection URL whose search_path is a new, empty schema that is dropped
// when t ends. It skips t (or fails it, under KEIKUN_TEST_DB_REQUIRED) when no test database
// is configured.
func URL(tb testing.TB) string {
	tb.Helper()
	base := os.Getenv(EnvURL)
	if base == "" {
		if os.Getenv(EnvRequired) != "" {
			tb.Fatalf("%s is set but %s is not", EnvRequired, EnvURL)
		}
		tb.Skipf("%s not set; run `make test-db`", EnvURL)
	}

	u, err := url.Parse(base)
	if err != nil {
		tb.Fatalf("parse %s: %v", EnvURL, err)
	}
	// Lower case: search_path folds unquoted names.
	schema := "keikun_test_" + strings.ToLower(rand.Text())

	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		tb.Fatalf("connect to test database: %v", err)
	}
	defer closeConn(ctx, tb, admin)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		tb.Fatalf("create schema %s: %v", schema, err)
	}
	tb.Cleanup(func() { dropSchema(tb, base, schema) })

	// pgx passes unknown URL parameters to the server as run-time parameters.
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// Pool returns a pool connected to a fresh schema with every migration applied. The pool is
// closed and the schema dropped when t ends.
func Pool(tb testing.TB) *pgxpool.Pool {
	tb.Helper()
	dsn := URL(tb)
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		tb.Fatalf("open database: %v", err)
	}
	// Registered after the schema drop, so it runs first.
	tb.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool, slog.New(slog.DiscardHandler)); err != nil {
		tb.Fatalf("migrate: %v", err)
	}
	return pool
}

func dropSchema(tb testing.TB, base, schema string) {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		tb.Errorf("drop schema %s: %v", schema, err)
		return
	}
	defer closeConn(ctx, tb, conn)
	if _, err := conn.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
		tb.Errorf("drop schema %s: %v", schema, err)
	}
}

// closeConn closes an admin connection, failing tb if that goes wrong.
func closeConn(ctx context.Context, tb testing.TB, conn *pgx.Conn) {
	tb.Helper()
	if err := conn.Close(ctx); err != nil {
		tb.Errorf("close test database connection: %v", err)
	}
}
