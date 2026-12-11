# 0002. Written code standard and lint gate

- Status: Accepted
- Date: 2026-12-11
- Deciders: the maintainer

## Context

The bot is built in narrow slices, many by different implementers, and kept by one maintainer. Without a
written standard each slice brings its own style and structure, and review time goes on taste instead
of behaviour. Slice 1 landed before any standard existed.

## Decision

1. The standard is written down in [docs/code-standard.md](../code-standard.md): formatting, naming,
   package boundaries, errors, context, logging, state, concurrency, tests, comments and commits.
2. Its mechanical part is enforced up front by golangci-lint v2 at a pinned version (`.golangci.yml`):
   a strict linter set including errcheck (with no exclusion preset), wrapcheck, sloglint, forbidigo,
   depguard (banned packages and the package layers), gochecknoglobals, containedctx, sqlclosecheck,
   paralleltest and complexity caps (cyclop 15, gocognit 20, nestif 4, funlen 80 lines / 50
   statements). Formatting is gofumpt plus gci import groups. Every rule in the standard says whether a
   linter enforces it or review does.
3. The gate runs in three places: `make lint`, a pre-commit hook on staged files (`make hooks`), and CI
   on every push, which also runs the tests with Postgres under the race detector and builds the image.
4. Findings are fixed, not silenced. A `//nolint` names one linter and gives a reason (nolintlint
   requires a linter and a reason; that it is only one linter is checked in review).
5. Every feature starts with an architecture check; changes to the architecture go through an ADR
   ([adr/README.md](README.md)).

Deviations from the starting brief, and why:

- **sloglint `attr-only` instead of `kv-only`.** Both forbid mixing styles; the code already logs typed
  attributes (`slog.String`, `slog.Any`) everywhere, and typed attributes can't get out of key/value step.
- **gocritic `hugeParam` off.** disgo passes large event and message structs by value throughout its API;
  taking pointers everywhere would fight the library. `rangeValCopy` stays on.
- **gocritic `unnamedResult` off.** `(id, number, err)`-style results with doc comments read better than
  forcing named results.
- **testifylint not enabled.** testify isn't used, and depguard bans it.
- **Size and complexity caps off in `_test.go`.** Table-driven tests are long by design.
- **exhaustive `default-signifies-exhaustive`.** A switch with a `default` counts as exhaustive.
  Switches over Discord's enums (the audit log event type has about 70 values) pick out the few the bot
  acts on; listing the rest would bury them.

## Consequences

- Slice 1 was brought up to the standard in slice 0 without behaviour changes: functions split under the
  complexity caps, errors wrapped at the store boundary, logging moved to the `…Context` methods, globals
  replaced by constants and functions, ctx threaded through to every Discord post, the embed builders
  given `now` instead of reading the clock, the purge job waited for on shutdown, getters renamed
  without `Get`. Two scoped `//nolint` remain (`modlog.Post`'s `(nil, nil)` for an
  unset channel; `main`'s final log line on the default logger), plus the documented snowflake conversion.
- golangci-lint must be built with at least the Go version of the module, so it runs through `go run`
  with the toolchain from `go.mod` rather than a prebuilt binary.
- New linters or relaxed rules are changes to this ADR's decision: a new ADR.
