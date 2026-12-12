# 0005. Generated queries with sqlc

- Status: Accepted (2026-12-12)
- Date: 2026-12-12
- Deciders: the maintainer

## Context

Each package that owns tables ([ADR 0003](0003-module-architecture.md) §4) writes its queries by hand
in `queries.go`: an SQL string literal, positional arguments converted one by one (`db.ID64`), and a
manual `Scan` into locals that are converted back (`db.FromDB`, `json.Unmarshal`). Today that is
`antispam` (one insert), `modlog` (six queries sharing a column list and a `scanMessage`) and `cases`
(the numbering CTE and an update). Nothing checks a query against the schema until an integration test
runs it, and a column added to `message_cache` means editing the column list, the scan and the locals in
step.

What comes next multiplies this: cases (list, search, edit), the scheduler (claim with `FOR UPDATE SKIP
LOCKED`, upsert against a partial unique index, cancel), tags (names, aliases, uses), levels
(leaderboards, awards) and the settings store of [ADR 0004](0004-settings-in-database.md) (JSONB
documents read raw, patched with `||`, versioned, audited). Several of those are written by different
implementers.

Constraints from earlier decisions:

- **SQL is Postgres SQL.** The schema is the goose migrations in `internal/db/migrations`; queries use
  data-modifying CTEs, `ON CONFLICT … WHERE`, `FOR UPDATE SKIP LOCKED`, advisory locks and JSONB.
- **Transactions are the caller's** (ADR 0003): services take a `db.DBTX` (pool or `pgx.Tx`) per call
  and never begin one; `db.InTx` runs a function in one.
- **Table ownership** (ADR 0003, amended): a table belongs to the package named on its migration's
  `-- owner:` line, and `TestTableOwners` fails if another package's SQL names it.
- **No global installs**: tools are pinned and built by `make` (golangci-lint runs with `go run
  …@version`), and CI runs the same targets.

## Options

1. **Keep hand-written SQL** in `queries.go`, perhaps trimming the scans with `pgx.CollectRows` and
   `pgx.RowToStructByName`. Nothing new to learn or run; but queries stay unchecked until a test runs
   them, struct-by-name scanning moves column mismatches to run time, and every package keeps writing
   the same plumbing.
2. **sqlc**: queries are plain SQL in a `.sql` file per package; `sqlc generate` parses them with the
   Postgres parser against the schema (the migrations) and writes typed Go: parameter and row structs,
   one method per query. A wrong table, column, parameter type or ambiguous name fails at generate
   time, without a database. The SQL stays exactly what runs, so every Postgres feature above is
   available. Costs: a code generator in the toolchain, a generated file per package to keep current, and a thin wrapper where our types differ from the
   column types.
3. **An ORM or query builder** (GORM, ent, bun): rejected. GORM builds SQL at run time from struct tags
   and reflection, hides the statements that ownership and review look at, and reaches CTEs, partial
   index upserts and `SKIP LOCKED` through raw-SQL escape hatches, i.e. back to option 1 with a heavier
   runtime. ent generates from a schema written in Go, which would replace the goose migrations as the
   source of truth (and the owner lines with it) and brings its own migration engine. bun is a query
   builder: SQL is assembled in Go again, now out of reach of the owner test, and results are still
   checked only at run time. All three add a large runtime dependency to the binary, where sqlc adds
   none (the generated code uses pgx only).

## Decision

Option 2. The concrete rules:

**Version and how it runs.** sqlc **v1.31.1**, pinned as `SQLC_VERSION` in the `Makefile` and run as
`go run github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)` with the toolchain from `go.mod` and
`CGO_ENABLED=0`, the way golangci-lint is run. Without cgo, sqlc runs Postgres's parser compiled to
WebAssembly (wazero), so no C compiler is needed anywhere. A cold build takes 1–2 minutes on CI and
about 500 MB of Go cache; after that it is cached. Rejected: building with cgo (the native parser): a
warm run is 0.25 s instead of 1.4 s, which doesn't matter for a generate step, and it would make a C
compiler a requirement for every contributor and the hook; a pinned container image (an image pull per
CI job, Docker needed just to lint, and a second way tools run); and a `tool` directive in `go.mod`
(sqlc's ~100 modules would join the bot's module graph, `go mod tidy` and its vulnerability scans, for
a tool the binary never contains). Upgrading sqlc is a `Makefile` edit plus `make generate`; the
version is in every generated header, so the stale check fails until that is done.

**Layout.** One `sqlc.yaml` at the repository root with one entry per package that owns tables:

- queries in `internal/<package>/queries.sql`;
- generated code in `internal/<package>/internal/queries` (package `queries`), which Go's `internal`
  rule lets only `<package>` import;
- `internal/<package>/queries.go` wraps the generated methods in the package's own unexported
  functions and types (`takeMessage`, `recordHoneypotHit`, `Service.Create`). Generated types
  (`queries.MessageCache`, `…Params`, `…Row`) never appear in a package's exported API.

Generating into the package itself was rejected: sqlc always emits a `New` and exported `Queries`,
`DBTX` and parameter types, which would clash with the module's `New` and export generated types as
part of the module.

**Schema source.** `schema: internal/db/migrations`, the goose files themselves. sqlc reads goose's
annotations and takes only the `-- +goose Up` part; verified with v1.31.1: every migration's Down drops
its tables, and queries on those tables generate. A schema change is a migration and a `make generate`;
there is no second schema file.

**Driver and generated code.** `sql_package: pgx/v5`; `emit_methods_with_db_argument: true`;
`emit_pointers_for_null_types: true`; `omit_unused_structs: true` (only the row structs a package's
queries use, not one per table of the whole schema).

**DBTX and transactions.** With `emit_methods_with_db_argument` each generated method takes the
connection per call (`queries.New().TakeMessage(ctx, q, id)`), and `Queries` holds nothing. The
generated `DBTX` interface has exactly `db.DBTX`'s methods (`Exec`, `Query`, `QueryRow` with pgx
types), so a `db.DBTX` (the pool, or the `pgx.Tx` that `db.InTx` hands out) is passed as it is.
`db.DBTX` stays the type in every signature outside the generated packages; services keep taking it
per call and never begin a transaction (ADR 0003 unchanged). If pgx's method set ever changes, both
interfaces change with it and the calls stop compiling.

**Types.**

- Snowflakes: no override. `BIGINT` columns generate `int64` and the wrapper converts with
  `db.ID64`/`db.FromDB`, which stay the one conversion point. An override to `snowflake.ID` would rely
  on pgx encoding a `uint64` type by reflection and would have to be listed per column, since IDs,
  counters and XP share the type; a missed column would silently be the wrong type.
- `timestamptz` → `time.Time`, nullable → `*time.Time` (overrides; sqlc's pgx default is
  `pgtype.Timestamptz`).
- `jsonb` → `[]byte`, encoded and decoded by the owning package (attachments, case extras). The
  settings store reads documents raw and patches with `value || sqlc.arg(patch)::jsonb`, so `[]byte` is
  what it wants too; no override.
- `integer` → `int32`, `real` → `float32`: the wrapper converts to the package's types.
- Arrays: `= ANY(sqlc.arg(ids)::bigint[])` takes `[]int64`; a nil slice is NULL and matches nothing.

**Nullable values.** A nullable column is a pointer in the generated structs (`*string`, `*int64`,
`*time.Time`), the same types the hand-written scans used. A parameter that is never NULL but lands in
a nullable column is cast to its type (`sqlc.arg(x)::bigint`), so it generates a plain value; a
nullable parameter in an expression is `sqlc.narg(x)`. Where a package uses zero values for "none"
(`Reason ""`, `CaseID 0`), the wrapper maps them to `nil`, as before.

**Naming.** Query names are UpperCamelCase verb-first and match their wrapper (`TakeMessage` ↔
`takeMessage`, `CreateCase` ↔ `Service.Create`). Parameters whose name sqlc can't take from a column
(casts, expressions, CTEs) are named with `sqlc.arg(name)` / `sqlc.narg(name)`, never left as
`Column2`. A comment on the lines after `-- name:` becomes the method's doc comment; queries.sql has no
file header, because sqlc attaches one to the first query.

**Generated files** are committed, start with sqlc's `// Code generated by sqlc. DO NOT EDIT.` header
(with the sqlc version) and are marked `linguist-generated` in `.gitattributes`. golangci-lint skips
them through that header (its default `generated: lax`), so `.golangci.yml` needs no exclusion; the
wrappers are linted as usual.

**Make and CI.** `make generate` runs `sqlc generate`; `make generate-check` runs `sqlc diff`, which
fails with the diff if any generated file differs from what the query files, migrations and config
produce. CI runs `make generate-check` in the lint job, and the pre-commit hook runs it when a `.sql`
file, `sqlc.yaml`, the `Makefile` or generated code is staged, and also fails if generated files
are left unstaged. `TestQueryFilesGenerated` (in `db`) parses `sqlc.yaml` and fails if a non-migration
`.sql` file isn't a `queries.sql` listed there, or a generated directory doesn't hold exactly `db.go`,
`models.go` and `queries.sql.go` next to a `queries.sql`: the cases `sqlc diff` can't see.

**Ownership.** `TestTableOwners` reads each package's query files whole (all of it is SQL, so no
keyword gate; comment lines and comments outside quotes stripped) as well as the string literals of
its Go files, generated ones included; everything under `internal/<package>/` counts as that package,
so its generated sub-package is its own.

**What stays hand-written.** All non-test SQL of a package that owns tables goes through sqlc. The
exceptions, each because sqlc can't run it:

- `db.schemaLock`: the migration advisory lock runs on the `*sql.Conn` goose hands its session locker
  (`database/sql`), not on pgx. It names no table.
- `testdb`: `CREATE SCHEMA` / `DROP SCHEMA` with a generated identifier; identifiers can't be
  parameters. Test-only.
- Test code: tests set up rows and read them back with plain SQL, independent of the code under test.

A future query whose shape is decided at run time (a column list or table chosen by the caller) is
hand-written in the owner's `queries.go`, with a comment saying why; optional filters are not that
(`sqlc.narg(x) IS NULL OR col = sqlc.narg(x)`), nor are two sort orders (two queries).

**Checked against what comes next** (sqlc v1.31.1, against the migrations, not committed): the
scheduler's upsert `ON CONFLICT (guild_id, target_id, action) WHERE state = 'pending' DO UPDATE …`,
its claim `… ORDER BY run_at LIMIT sqlc.arg(n) FOR UPDATE SKIP LOCKED`, a transaction-level advisory
lock `SELECT pg_advisory_xact_lock(hashtextextended(…, 0))`, and a JSONB patch `UPDATE … SET value =
value || sqlc.arg(patch)::jsonb … RETURNING value` all generate. The numbering CTE of `cases` (an
`INSERT … ON CONFLICT … RETURNING` inside `WITH`, feeding an `INSERT … SELECT`) and `modlog`'s
`WITH gone AS (DELETE … RETURNING …) SELECT … ORDER BY` generate as they were written.

## Consequences

- Queries are checked against the schema at generate time, and a schema change that breaks one fails
  `make generate` (and CI) before any test runs. The plumbing per query is the wrapper's conversions
  and error context, no scans.
- Moved: `antispam` (`RecordHoneypotHit`), `cases` (`CreateCase`, `SetLogMessage`), `modlog`
  (`UpsertMessage`, `CachedMessage`, `TakeMessage`, `TakeMessages`, `PurgeMessages`,
  `EstimateMessages`). Their functions and signatures are unchanged, and so is the SQL that runs,
  apart from sqlc's leading `-- name:` comment, `SetLogMessage`'s parameter order and casts, and the
  `pg_catalog.` qualifier sqlc needs on `pg_class`. The query and characterisation tests pass
  unchanged.
- One behaviour narrows: `takeMessages` used to return the rows read before a failure part way through
  the result. The generated `:many` method returns nothing when the stream fails, so now only a decode
  failure returns the messages before it. A stream failure most likely means the connection broke
  before the implicit transaction committed, so the delete would roll back; the log post just loses
  the content of messages it could have shown.
- Error texts lose two prefixes: `scan cached message: ` (read and take of one message) and
  `read cached messages: ` (a stream failure of `takeMessages`, now `take cached messages: `).
- Writing a query: add it to `queries.sql`, `make generate`, wrap it in `queries.go`, test the wrapper
  with `testdb` ([development.md](../development.md#writing-a-query)).
- A new owning package (`settings`, `scheduler`, `tags`, `autoresp`, `sticky`, `levels`) adds its
  `sqlc.yaml` entry; `TestQueryFilesGenerated` fails until it does.
- On acceptance: `development.md` (writing a query, `make generate`), `architecture.md` (packages,
  database), `code-standard.md` (where SQL lives, when hand-written SQL is allowed).
