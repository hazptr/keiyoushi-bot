# Code standard

This is the standard every change to keiyoushi-bot meets. Most of it is enforced by `make lint`
(`.golangci.yml`, golangci-lint v2 at the version pinned in the `Makefile`), the pre-commit hook and CI;
the rest is checked in review. Reviewers check structure, not just correctness. Why it is this strict:
[ADR 0002](adr/0002-code-standard-and-lint-gate.md).

A finding is fixed, not silenced. Where a fix is impossible or would change behaviour that a later slice
owns, use a scoped `//nolint:<linter> // <reason>` on the line (nolintlint rejects a bare or unexplained
one) and mention it in the branch description.

## Architecture first

Before writing code for a feature or fix, check how it fits [architecture.md](architecture.md): which
package owns it, which seams and shared types it uses, and whether it needs anything new from core.
If it would be cleaner with an architecture change, don't work around it inside the feature and don't
make the change on your own: write a proposal and get an [ADR](adr/README.md) decided first. Process:
[development.md](development.md#architecture-check).

## Formatting

- `gofumpt` (stricter gofmt; with `extra` rules: grouped parameters of one type, no naked returns) and
  `gci` imports in three groups: standard library, third party, this module. `make fmt` applies both;
  CI fails on any diff.
- `.editorconfig`: UTF-8, LF, final newline, tabs in Go, shell and Makefiles, two spaces elsewhere.
- Lines stay readable without a hard limit; wrap long call chains and argument lists by meaning.

## Naming

- Go conventions (revive `var-naming`, `receiver-naming`): `MixedCaps`, initialisms in one case (`ID`,
  `URL`, `guildID`), short consistent receivers (`s *Service`, `d *Detector`), no `Get` prefix on getters.
- Packages are short, lower-case nouns named for what they provide (`antispam`, `modlog`, `store`);
  no `util`, `common`, `helpers`.
- Don't repeat the package in the name: `antispam.Config`, not `antispam.AntispamConfig`.
- Snowflake-typed values are `snowflake.ID`, never bare `uint64`, until they reach the database (`id64`).

## Package layout and boundaries

- `cmd/bot` wires things together and owns the process; it holds no feature logic. `internal/...` never
  imports `cmd/...` (depguard).
- One feature, one package under `internal/`. Features don't reach into each other; shared types and
  helpers move to a small shared package instead.
- Inside a feature, keep pure decision logic (no Discord, no database, no clock: time is a parameter)
  apart from the code with side effects, so the logic is table-tested without fakes. Slice 1 does this
  with `decide.go` and `embeds.go`.
- A `Module` interface (name, slash commands, listeners, background jobs, health) arrives in slice 0b
  together with consumer-side REST interfaces. Until then follow the same shape by convention:
  constructor in, listeners out, no hidden state.

## Dependencies and state

- **No globals, no package-level mutable state** (gochecknoglobals, gochecknoinits). Constants,
  `Err…` sentinel errors, `//go:embed` file systems and the link-time `version` are the exceptions. Tables and lookup data are
  functions or constants.
- **Constructor injection**: a component gets everything it uses (config, store, logger, clients) as
  `New(...)` arguments and keeps them in unexported fields.
- **Interfaces are defined by the consumer**, next to the code that uses them, with only the methods it
  calls. Packages return concrete types.

```go
// Good: the antispam package declares what it needs from Discord.
type banner interface {
	AddBan(guildID, userID snowflake.ID, deleteSpan time.Duration, opts ...rest.RequestOpt) error
}

// Bad: a provider-side mega-interface every consumer depends on.
type DiscordAPI interface { /* 60 methods */ }
```

- Banned packages (depguard): `log` (use slog), `math/rand` (use `math/rand/v2` or `crypto/rand`),
  `io/ioutil`, `github.com/pkg/errors`, testify.

## Errors

- Return errors; don't log and return the same error. The caller that can't return it logs it, once.
- Wrap with `%w` and context saying what failed (wrapcheck: errors from other modules are always wrapped
  at our boundary). Lower-case messages, no trailing punctuation, no "failed to".

```go
// Good
if err != nil {
	return fmt.Errorf("upsert message %d: %w", m.MessageID, err)
}
// Bad: no context, or the cause is lost
return err
return fmt.Errorf("failed to upsert message: %v", err)
```

- Never swallow an error (errcheck, nilerr). If ignoring one is right, say why: `_ = x.Close() // read-only`.
- Compare with `errors.Is` / `errors.As` (errorlint), never `==` or string matching.
- When callers branch on a failure, export a sentinel (`var ErrNotFound = errors.New(...)`) or a typed error. Otherwise a wrapped error is enough.
- No `(nil, nil)` (nilnil): "not found" is `(zero, false, nil)` or a sentinel.
- No `panic` outside truly impossible states (forbidigo); `main` exits with `os.Exit(1)` after logging.

## Context

- `ctx context.Context` is the first parameter of anything that does I/O or may block (revive
  `context-as-argument`), and it is passed down, never stored in a struct.
- No `context.Background()` / `context.TODO()` below the entry points (contextcheck). Entry points are:
  `main`, an event listener's `OnEvent` (disgo passes none), and a background job's start. Each creates
  a context with a timeout from the process or job context.
- Discord REST calls get the context with `rest.WithCtx(ctx)`; database calls take it directly.

## Logging

- `log/slog` only, through the `*slog.Logger` handed to the constructor; never `fmt.Print*`, `print`,
  `log` or the slog package-level functions (forbidigo, depguard, sloglint `no-global`).
- Static messages, details in typed attributes with `snake_case` keys (sloglint `static-msg`,
  `attr-only`, `key-naming-case`). Use the `…Context` methods when a ctx is in scope.

```go
// Good
log.ErrorContext(ctx, "create case", slog.Uint64("user", uint64(userID)), slog.Any("err", err))
// Bad
log.Error(fmt.Sprintf("could not create case for %d: %v", userID, err))
```

- A component tags its logger once: `log.With(slog.String("module", "antispam"))`.
- Levels: `error` when something the operator should look at failed, `warn` for degraded but handled,
  `info` for state changes and actions taken, `debug` for detail.

## Concurrency

- Every goroutine has an owner that knows how it stops. Background jobs take the process context and
  return when it is done; the starter can wait for them.
- Event listeners run concurrently (disgo async events); shared state needs a mutex or a channel, and
  per-event work must not assume ordering between events.
- Guard state with a `sync.Mutex` in the struct it protects, held for the shortest span, never across
  I/O. Prefer `sync.WaitGroup.Go` and `errgroup` over hand-rolled counting.
- Tests run with `-race`; a race is a bug even if the test passes.

## Tests

- Table-driven, one row per case with a name, checked with plain `if` and `t.Errorf` (no testify).
- `t.Parallel()` wherever the test touches no shared state (tparallel); database tests are parallel too,
  each with its own schema.
- Helpers call `t.Helper()` (thelper) and take `testing.TB` as `tb`.
- Fakes over mocks: a small struct implementing the consumer interface and recording calls, not a
  mocking framework with expectations.
- No sleeps: time is a parameter (see `antispam.Detector`, `JoinEmbed(u, now)`), waits use channels or
  contexts.
- What needs a unit test and what needs an integration test: [development.md](development.md#testing).

## Comments

- Every exported identifier has a doc comment starting with its name (revive `exported`), and every
  package a package comment. Comments are sentences ending with a period (godot).
- Explain why, not what: the constraint, the Discord quirk, the reason a simpler version is wrong.

```go
// Good
// Default on: a missing flag must not let a fresh deployment start banning.
Shadow: r.boolean("SHADOW_MODE", true),
// Bad
// Set Shadow to the SHADOW_MODE env var, default true.
```

## Complexity caps

Functions stay small enough to read in one go: cyclomatic complexity ≤ 15 (cyclop), cognitive
complexity ≤ 20 (gocognit), nesting complexity ≤ 4 (nestif), at most 80 lines and 50 statements
(funlen). Split by meaning, not at arbitrary lines. Test files are exempt from the size caps.

## Commits

- One logical change per commit; a branch lands as one or two commits (the change, and optionally a
  separate clean-up).
- Subject: imperative, says what the change is, ≤ 72 characters, no trailing period
  (`Add honeypot channel and duplicate detector`). At most one short body line if the subject can't carry
  the why.
- No issue numbers, no co-author or tool attribution trailers. Commits are signed.
- `make lint` and `make test-db` pass before pushing; CI must be green before merge.
