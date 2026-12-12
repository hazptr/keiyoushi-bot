// Package db holds the Postgres connection pool, the embedded schema migrations, transactions and
// the snowflake conversion every query uses. Queries live in the package that owns their tables.
package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*.sql
var migrations embed.FS

// DBTX is a pool or a transaction.
type DBTX interface { //nolint:revive // the name ADR 0003 gives it; callers read db.DBTX
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Open connects to Postgres, waiting up to the context deadline for it to come up. Settings the
// URL leaves out come from the libpq environment variables (PGPASSWORD for the password).
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	for {
		err = pool.Ping(ctx)
		if err == nil {
			return pool, nil
		}
		select {
		case <-ctx.Done():
			pool.Close()
			return nil, fmt.Errorf("ping database: %w", err)
		case <-time.After(time.Second):
		}
	}
}

// Connect is Open without the wait, for a command that should fail fast: one attempt to reach
// Postgres, bounded by timeout (dialling and authenticating included), and a pool whose later
// connections get the same bound. A server that is down or refuses the login is an error at once.
func Connect(ctx context.Context, url string, timeout time.Duration) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	cfg.ConnConfig.ConnectTimeout = timeout
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to the database: %w", err)
	}
	return pool, nil
}

// Migrate applies all pending embedded migrations. Migrators of one schema run one at a time
// (schemaLock), so two processes starting together apply each migration once.
func Migrate(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) (err error) {
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() {
		if cerr := sqlDB.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close migration handle: %w", cerr))
		}
	}()
	fsys, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return fmt.Errorf("migrations dir: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys, goose.WithSessionLocker(schemaLock{log: log}))
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	results, err := p.Up(ctx)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	for _, r := range results {
		log.InfoContext(ctx, "applied migration", slog.String("file", r.Source.Path), slog.Duration("took", r.Duration))
	}
	v, err := p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("schema version: %w", err)
	}
	log.InfoContext(ctx, "schema ready", slog.Int64("version", v))
	return nil
}

// lockKey is the advisory lock key of the current schema's migrations. Keyed by schema, so
// migrators of different schemas (the tests' parallel ones) don't wait for each other; an empty
// search_path (no current schema) still gives a key.
const lockKey = `hashtextextended('kei-kun migrations ' || coalesce(current_schema(), ''), 0)`

// LockTimeout bounds the wait for another migrator; one holding the lock longer is stuck.
const LockTimeout = 5 * time.Minute

// schemaLock is a goose session locker on a session-level advisory lock. pg_advisory_lock waits
// in the server rather than polling; the lock goes with the session if the process dies.
type schemaLock struct {
	log *slog.Logger
}

var _ lock.SessionLocker = schemaLock{}

// SessionLock implements lock.SessionLocker: take the lock at once if it is free, else say so
// and wait up to LockTimeout.
func (l schemaLock) SessionLock(ctx context.Context, conn *sql.Conn) error {
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(`+lockKey+`)`).Scan(&got); err != nil {
		return fmt.Errorf("lock schema for migrations: %w", err)
	}
	if got {
		return nil
	}
	l.log.InfoContext(ctx, "waiting for another migrator", slog.Duration("timeout", LockTimeout))
	ctx, cancel := context.WithTimeout(ctx, LockTimeout)
	defer cancel()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(`+lockKey+`)`); err != nil {
		return fmt.Errorf("lock schema for migrations: %w", err)
	}
	return nil
}

// SessionUnlock implements lock.SessionLocker.
func (schemaLock) SessionUnlock(ctx context.Context, conn *sql.Conn) error {
	var released bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock(`+lockKey+`)`).Scan(&released); err != nil {
		return fmt.Errorf("unlock schema after migrations: %w", err)
	}
	if !released {
		return errors.New("unlock schema after migrations: lock not held")
	}
	return nil
}

// InTx runs fn in a transaction: commit on nil, rollback on error or panic.
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) error {
	if err := pgx.BeginFunc(ctx, pool, fn); err != nil {
		return fmt.Errorf("transaction: %w", err)
	}
	return nil
}

// ID64 converts a snowflake to its BIGINT column value. A snowflake's top 42 bits are
// milliseconds since 2015, and the highest of them stays clear until 2084, so the value fits.
func ID64(id snowflake.ID) int64 { return int64(id) } //nolint:gosec // see above

// FromDB converts a BIGINT column value back to a snowflake; the column only ever holds ID64 output.
func FromDB(v int64) snowflake.ID { return snowflake.ID(v) } //nolint:gosec // see above
