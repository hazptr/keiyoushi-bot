# Code standard

This is the standard every change to kei-kun meets. Much of it is enforced by `make lint`
(`.golangci.yml`, golangci-lint v2 at the version pinned in the `Makefile`), the pre-commit hook and CI;
a rule followed by a linter name in parentheses is enforced by that linter, everything else is checked
in review. Reviewers check structure, not just correctness. Why it is this strict:
[ADR 0002](adr/0002-code-standard-and-lint-gate.md).

A finding is fixed, not silenced. Where a fix is impossible or would change behaviour that a later slice
owns, use a scoped `//nolint:<linter> // <reason>` on the line and mention it in the branch description.
nolintlint rejects a directive without a linter name or a reason, and one that no longer suppresses
anything; that it names exactly one linter is checked in review.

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

- Go conventions: `MixedCaps` and initialisms in one case (`ID`, `URL`, `guildID`) (revive `var-naming`),
  one receiver name per type (revive `receiver-naming`). Short receivers (`s *Service`, `d *Detector`)
  and no `Get` prefix (`Message`, not `GetMessage`) are checked in review.
- Packages are short, lower-case nouns named for what they provide (`antispam`, `modlog`, `db`,
  `discordfmt`). Never a grab-bag package: `util`, `common`, `helpers`, `shared`, `misc`, `types`, `lib`
  and the like are rejected (revive `package-naming`).
- Don't repeat the package in the name: `antispam.Config`, not `antispam.AntispamConfig`.
- Snowflake-typed values are `snowflake.ID`, never bare `uint64`, until they reach the database (`id64`).

## Package layout and boundaries

- `cmd/kei-kun` wires things together and owns the process; it holds no feature logic (review).
- One feature, one package under `internal/`. Packages form layers
  ([architecture.md](architecture.md#layers)): a feature package may import shared packages but never
  another feature, and a shared package never imports a feature (depguard). Code two features need
  moves to a small shared package named for what it provides, not into one of the features.
- Inside a feature, keep pure decision logic (no Discord, no database, no clock: time is a parameter)
  apart from the code with side effects, so the logic is table-tested without fakes. Slice 1 does this
  with `decide.go` and `embeds.go`.
- A feature reaches Discord through interfaces it declares with only the calls it makes, satisfied by
  the disgo client's `Rest`, `Caches` and the client itself (`ID()`), all passed to `New`; handlers
  never take the client from the event, gateway or interaction (forbidigo; the interaction reply
  helpers such as `CreateFollowupMessage` are allowed). A feature is a `core.Module` with the optional
  capabilities it needs, each asserted at compile time (`var _ core.Listener = (*Module)(nil)`):
  [development.md](development.md#writing-a-module).

## Dependencies and state

- **No globals, no package-level mutable state** (gochecknoglobals, gochecknoinits). Constants,
  `Err…` sentinel errors, `//go:embed` file systems and the link-time `version` are the exceptions. Tables and lookup data are
  functions or constants.
- **Constructor injection** (review): a component gets everything it uses (config, store, logger,
  clients) as `New(...)` arguments and keeps them in unexported fields.
- **Interfaces are defined by the consumer** (review), next to the code that uses them, with only the
  methods it calls. Packages return concrete types.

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

- Return errors; don't log and return the same error. The caller that can't return it logs it, once
  (review).
- Wrap with `%w` and context saying what failed (wrapcheck): errors from other modules are always
  wrapped at our boundary. Lower-case messages, no trailing punctuation (revive `error-strings`), no
  "failed to" (review).
- Errors from our own packages may be returned as they are only from packages that wrap everything they
  return; `.golangci.yml` lists them (`ignore-package-globs`, today `internal/db`, `internal/cases` and `internal/logpost`). An error that comes
  through an interface is wrapped at the call site, because the interface hides what produced it: a
  consumer-side interface over Discord REST or another package's service is an adapter boundary, and wrapcheck checks it
  like an external call.

```go
// Good
if err != nil {
	return fmt.Errorf("upsert message %d: %w", m.MessageID, err)
}
// Bad: no context, or the cause is lost
return err
return fmt.Errorf("failed to upsert message: %v", err)
```

- Never swallow an error (errcheck, nilerr), including from `Close` on something we wrote or opened:
  return it (joined with the main error in a deferred close) or, where nothing can return it, log it.
  If ignoring one is right, assign it to `_` with the reason on the line: `_ = x.Close() // read-only`
  (the reason is checked in review; errcheck accepts any `_ =`).
- Close rows and statements on every path (sqlclosecheck); prefer `pgx.CollectRows` / `CollectOneRow`,
  which close for you.
- Compare with `errors.Is` / `errors.As` (errorlint), never `==` or string matching.
- When callers branch on a failure, export a sentinel (`var ErrNotFound = errors.New(...)`) or a typed
  error. Otherwise a wrapped error is enough.
- On error, other results are zero values (review), unless the doc comment says what a partial result
  means (`modlog`'s `takeMessages` returns the messages decoded before a failure).
- No `(nil, nil)` (nilnil): "not found" is `(zero, false, nil)` or a sentinel.
- No `panic` outside truly impossible states (forbidigo); `main` exits with `os.Exit(1)` after logging.

## SQL

- Queries are SQL in the owning package's `queries.sql`, generated with sqlc
  ([ADR 0005](adr/0005-generated-queries-with-sqlc.md)) and wrapped in its `queries.go`
  ([development.md](development.md#writing-a-query)). A package only names tables it owns
  (`TestTableOwners`); others go through the owner.
- Generated code (`internal/<package>/internal/queries`) is never edited by hand and never leaves its
  package: no generated type in an exported signature (review; Go's `internal` rule stops imports).
  Stale generated code fails `make generate-check` (CI).
- Conversions happen in the wrapper: snowflakes with `db.ID64`/`db.FromDB` only, JSONB encoded and
  decoded there, `pgx.ErrNoRows` turned into `(zero, false, nil)` or a sentinel (review).
- Hand-written SQL in non-test code only where sqlc can't run the statement: an identifier or column
  list chosen at run time, or a statement on a connection that isn't pgx (goose's `*sql.Conn` in
  `db`'s migration lock). It sits in the owner's `queries.go` with a comment saying why (review).
  Optional filters (`sqlc.narg(x) IS NULL OR col = sqlc.narg(x)`) and alternative sort orders (one
  query each) are not reasons. Tests may use plain SQL to set up and read back rows.

## Context

- `ctx context.Context` is the first parameter of anything that does I/O or may block (review; revive
  `context-as-argument` checks it comes first when present), and it is passed down, never stored in a
  struct (containedctx).
- No `context.Background()` / `context.TODO()` below the entry points (review; contextcheck catches a
  function that has a ctx and calls on with a new one). Entry points are `main` and the host: modules get
  every context from the host (handler, chain step, interaction, job), each with a timeout from the
  module context.
- Discord REST calls get the context with `rest.WithCtx(ctx)`; database calls take it directly (review).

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

- A component tags its logger once: `log.With(slog.String("module", "antispam"))` (review).
- Levels (review): `error` when something the operator should look at failed, `warn` for degraded but handled,
  `info` for state changes and actions taken, `debug` for detail.

## Concurrency

Checked in review, except where noted:

- Every goroutine has an owner that knows how it stops. Background work is a `core.Job`: it takes the
  job context and returns when it is done; the host waits for it. A module starts no goroutines for
  events; the host's shards run its handlers.
- Handlers run concurrently on the host's shards: only events with the same subscription key are
  ordered (one at a time, in gateway order). Key what must not overtake each other; shared state across
  keys needs a mutex or a channel.
- Guard state with a `sync.Mutex` in the struct it protects, held for the shortest span, never across
  I/O. Prefer `sync.WaitGroup.Go` and `errgroup` over hand-rolled counting.
- Tests run with `-race`; a race is a bug even if the test passes.

## Tests

- Table-driven, one row per case with a name, checked with plain `if` and `t.Errorf` (review; testify
  is banned by depguard).
- Every test and subtest calls `t.Parallel()` (paralleltest, tparallel); database tests are parallel
  too, each with its own schema. A test that can't be parallel says why in its `//nolint:paralleltest`.
- Helpers take `testing.TB` as `tb` (review) and call `tb.Helper()` first (thelper).
- Fakes over mocks (review): a small struct implementing the consumer interface and recording calls,
  not a mocking framework with expectations.
- No sleeps and no wall clock (review): time is a parameter (see `antispam.Detector`, the `modlog`
  embed builders' `now`) and modules take a clock (`now func() time.Time`) in `New`; tests pass a fixed
  one, and waits use channels or contexts.
- What needs a unit test and what needs an integration test: [development.md](development.md#testing).

## Comments

- Every exported identifier has a doc comment starting with its name (revive `exported`), and every
  package a package comment. Comments are sentences ending with a period (godot).
- Explain why, not what (review): the constraint, the Discord quirk, the reason a simpler version is wrong.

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

## Web

The dashboard's front end in `web/` ([ADR 0006](adr/0006-dashboard-web-foundation.md) §11–12).
`make web-lint` enforces the mechanical part (Biome's rule names in parentheses), the pre-commit hook
and CI run it.

- TypeScript strict (tsc): `strict`, `noUncheckedIndexedAccess`, `exactOptionalPropertyTypes`,
  `noImplicitOverride`, `noFallthroughCasesInSwitch`, `verbatimModuleSyntax`, no unused locals or
  parameters. `tsc --noEmit` is part of lint: Vite only strips types.
- Biome formats (two spaces, 100 columns, double quotes) and orders imports; `make web-fmt` applies
  both. Lint is Biome's recommended set plus: no `any` (noExplicitAny), no non-null assertions
  (noNonNullAssertion), no `console` (noConsole), exhaustive hook dependencies
  (useExhaustiveDependencies), no floating or misused promises (noFloatingPromises,
  noMisusedPromises). Generated files in `src/api/gen/` are formatted by their generator, not Biome,
  and still type-checked.
- No inline script, ever: no `dangerouslySetInnerHTML` (noDangerouslySetInnerHtml), no `eval`,
  `new Function` or string timers (noGlobalEval, noImpliedEval), no `<script>` in `index.html` but
  the module entry (the build fails on one without `src`). The server's CSP (`script-src 'self'`, no
  nonce) refuses anything else.
- No HTML from strings: no `innerHTML`, `outerHTML`, `insertAdjacentHTML`,
  `document.write` or setting a script's `textContent` (review: Biome doesn't catch them).
- Every request goes through the API client, which adds the CSRF header and turns the error envelope
  into typed errors (review); no `fetch` elsewhere. GET never changes state (review).
- Nothing loads from a CDN at run time: scripts, styles and fonts are bundled; the only outside origin
  is Discord's CDN for avatars and emoji (`img-src`).
- Components get what they need (the API client among it) from props or React context, so tests pass
  a fake (review).
- User-facing text is explicit and direct: name the thing and its state ("Shadow mode: on", "Not
  staff."); no subtext under page, section or card headers; field help is one short line (review).
- Tests (Vitest, Testing Library on jsdom): query by role and accessible name, not by class or test
  ID; fakes passed in, no `fetch` mocks (review).
- Dependencies: exact versions, lockfile committed, no install or build scripts (`allowBuilds` empty),
  7-day release hold. A new dependency names its reason in the branch description; a runtime one
  needs the maintainer's yes.

## Commits

- One logical change per commit; a branch lands as one or two commits (the change, and optionally a
  separate clean-up).
- Subject: imperative, says what the change is, ≤ 72 characters, no trailing period
  (`Add honeypot channel and duplicate detector`). At most one short body line if the subject can't carry
  the why.
- No issue numbers, no co-author or tool attribution trailers. Commits are signed.
- `make lint` and `make test-db` pass before pushing; CI must be green before merge.
