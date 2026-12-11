# Development

## Setup

- Go: the version in `go.mod` (`toolchain` line). With `GOTOOLCHAIN=auto` (Go's default) any Go 1.21+
  downloads it.
- Docker, for `make test-db` and `make docker`.
- Nothing else to install: `make lint` and `make fmt` build the pinned golangci-lint with `go run`
  (cached after the first run).
- `make hooks` once per clone to enable the pre-commit hook.

To run the bot locally, see the README quick start; configuration is in [configuration.md](configuration.md).

## Make targets

| Target | Does |
|---|---|
| `make fmt` | Formats everything with gofumpt and gci. |
| `make fmt-check` | Fails with the diff if anything is unformatted. |
| `make vet` | `go vet ./...` |
| `make lint` | `fmt-check`, `vet`, then golangci-lint with `.golangci.yml`. CI runs it too, after checking that `go mod tidy` changes nothing. |
| `make test` | `go test -race ./...`. Database tests skip. |
| `make test-db` | Every test, including database integration tests, against a throwaway `postgres:17` container (`kei-kun-test-<pid>-<n>`, tmpfs storage, removed afterwards even on failure). Extra `go test` flags: `scripts/test-db.sh -run TestX ./internal/modlog`. |
| `make build` | Static binary `./kei-kun` with the version from `git describe`. |
| `make docker` | The production image, tagged `kei-kun:<version>` and `:latest`. |
| `make hooks` | Points git at `scripts/hooks`. |
| `make help` | Lists targets. |

## Code standard

Every change follows [code-standard.md](code-standard.md). `make lint` enforces the mechanical part;
reviewers check the rest.

## Hooks

`make hooks` sets `core.hooksPath` to `scripts/hooks`. The pre-commit hook runs on the staged `.go`
files only: the format check on those files, then golangci-lint on their packages. It checks the files
as they are in the working tree, so stage what you lint. `git commit --no-verify` skips it; CI runs
the full checks anyway.

## Architecture check

Every feature or fix starts with an architecture check against [architecture.md](architecture.md):

1. Which package (module, from slice 0b) owns it?
2. Which seams and shared types does it use (`db`, `cases`, `logpost`, `discordfmt`, config, the `Module` interface
   once it exists)?
3. Does it need anything new from core (a shared type, a new seam, a schema change outside its own
   tables)?

If it fits, build it. If it would be cleaner with an architecture change (a new shared abstraction, a
boundary move, a schema reshaping, a change to the `Module` interface), **stop**: don't work around it
inside the feature and don't make the change unilaterally. Investigate, then send a proposal up the
chain (whoever assigned the work, and ultimately the maintainer) covering:

- the problem, with the code that shows it;
- the options, including "do nothing";
- the recommendation;
- the migration: steps, and whether it can land ahead of the feature;
- the impact on existing modules and their tests.

The decision is recorded as an ADR ([adr/README.md](adr/README.md)) before the code that depends on it.

Every branch or PR description states the result in one line: `Architecture check: fits as-is` or
`Architecture check: needs ADR NNNN`.

## Testing

Run `make test-db` before pushing; CI runs the same suite with `-race -shuffle=on` and a Postgres
service, and fails database tests that would skip.

**Unit tests** (no Discord, no database, no network) are required for:

- all decision logic: what to do with an event (anti-spam decisions, matchers, permission checks,
  XP maths, parsing of commands and audit entries);
- every embed or message builder: titles, fields, truncation to Discord's limits, escaping of user text;
- configuration parsing and validation, including each error;
- anything with edge cases in time, Unicode or limits.

**Integration tests** against Postgres are required for every query and migration: each query (in the
owning package's `queries.go`) gets a test that writes, reads back and checks the edge cases (missing rows, conflicts, constraint
violations, ordering, concurrency where it matters). Use `internal/testdb`:

```go
func TestSomething(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t) // fresh schema, all migrations applied, dropped after the test
	...
}
```

A development database migrated before the schema was split by owner (goose version 1 already
applied) must be dropped and recreated; the split files don't apply on top of it.

`testdb.URL(t)` gives a bare connection URL with its own empty schema when a test needs to run
migrations itself. Tests of `internal/db` are in the external package `db_test`, because `testdb`
imports `db`. `TestTableOwners` there checks that each package's SQL only names tables its migrations
own (`-- owner:` lines).

**Discord side effects** (bans, posts) are tested with `internal/discordtest`: `discordtest.Rest`
records every REST call (method, IDs, audit log reason, whether a deadline was set, message and files)
and fails chosen calls on request (`Fail`, `FailWhere`); `discordtest.Client(r)` is a real `bot.Client`
around it whose caches hold the bot's own user, so `ID()` works; `GuildMessage`, `MemberJoin`,
`AuditLogEntry`, … build the events disgo dispatches, and `Slash`/`Interaction` build interactions
from Discord's JSON with a recording responder. The characterisation tests of `antispam` and `modlog`
(`honeypot_test.go`, `duplicates_test.go`, `messages_test.go`, `members_test.go`) drive each
listener's `OnEvent` this way against `testdb`, and pin the REST calls, rows and alerts of every path.
Only their `newHarness` knows how a service is built: features take `discordtest.Rest` (through
`logpost.New(r, log)` for posts), `client.Caches` and the client itself (`ID()`) like `main` passes
the real ones.
Both helper packages are test-only (depguard rule `test-only`).

Conventions: table-driven tests, `t.Parallel()` where safe, helpers with `t.Helper()`, fakes over mocks,
no sleeps. See [code-standard.md](code-standard.md#tests).

## Commits and branches

- One branch per slice or fix, landing as one or two commits (the change, and optionally a clean-up).
- Commit subject: imperative, says what the change is, ≤ 72 characters; at most one short body line.
  No issue numbers or attribution trailers. Commits are signed.
- The branch description states the architecture check result (above).
- CI (`.github/workflows/ci.yml`: format and lint, tests with Postgres, Docker build) must be green
  before merge.

## Private docs submodule

`private-docs/` points at a private repository with operational notes for the maintainers. It's marked
`update = none`, so ordinary and recursive clones skip it, and nothing in the build or tests uses it.
With access: `git submodule update --init --checkout private-docs`.
