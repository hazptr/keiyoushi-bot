# kei-kun

A general-purpose, self-hosted Discord bot (moderation, logging, anti-spam), one server per
deployment (`GUILD_ID`). Go + disgo, Postgres (pgx, goose), one binary in Docker. Overview and quick
start: `README.md`; everything else is in `docs/`: setup, operations, architecture, development,
configuration, code standard, one page per feature, ADRs.

## Before any feature or fix

- Do the architecture check (`docs/development.md#architecture-check`, against `docs/architecture.md`):
  which module owns it, which seams and shared types it uses, whether it needs anything new from core.
- If an architecture change would make it cleaner, stop. Don't work around it inside the feature and
  don't make it yourself: write a proposal as an ADR (`docs/adr/README.md`) and send it up the chain
  (whoever assigned the work, then the maintainer). Code that depends on it waits for the decision.
- State the result in the branch description: `Architecture check: fits as-is` or `needs ADR NNNN`.

## Scope and done

One narrow slice per branch. Done means: unit tests for the logic, integration tests against Postgres
for anything touching the DB (`internal/testdb`), `docs/<feature>.md` and `docs/configuration.md` /
`.env.example` updated, `make fmt lint test-db` clean, CI green.

## Generic by design

The bot is for any server that self-hosts it. No server-specific names, IDs, channel or role
wording, or assumptions in code, comments, user-facing text, tests or public docs: everything about
a server is configuration (settings or environment). User-facing text (replies, alerts, audit-log
reasons, setting labels and help) is neutral and professional.

## Wording

All user-facing text (bot replies, embeds, errors, operator log messages, CLI output, the
dashboard) uses terse, direct language: name the thing and its state. No conversational phrasing,
no explainer sentences, no instructions where a state will do. Log attribute keys don't change for
wording. Docs stay plain and neutral: they describe the bot, not the reader's to-do list.

- Replies to members are sentences and end with a period: `Not staff.`, `Expired.`
- Titles, labels, fields and CLI lines don't: `Honeypot: banned`, `antispam saved: version 8`.
- CLI errors and log messages are lowercase: `conflict: antispam is now version 8; nothing written`,
  `settings: env differs from stored value, ignored`.
- Status lines are `Label: value`: `Shadow mode: on`, `Cached messages: ~12`.

## Code standard

`docs/code-standard.md` is binding; `make lint` enforces its mechanical part. The key rules:

- No globals or package-level mutable state; no `init`.
- Constructor injection: dependencies come in through `New(...)`.
- Interfaces are declared by the consumer, with only the methods it uses.
- Logging is `log/slog` through the injected logger, static messages, snake_case attributes; never `fmt.Print`/`log`.
- Errors are wrapped with `%w` and context, never swallowed; no `(nil, nil)`.
- `ctx` is the first parameter of anything doing I/O; no `context.Background()` below entry points.
- Every goroutine has an owner and a way to stop.
- A `//nolint` names one linter and gives a reason; fix findings rather than silence them.

## Commands

```sh
make fmt       # gofumpt + gci
make generate  # query code from internal/<pkg>/queries.sql (sqlc, pinned)
make lint      # format check, go vet, golangci-lint (pinned)
make test      # unit tests, -race (DB tests skip)
make test-db   # all tests against a throwaway Postgres container (compose's version)
make docker    # production image
make hooks     # once per clone: pre-commit format + lint (+ generated-code check, + web/)
make web-lint web-test web-build  # dashboard front end (Node + pnpm, docs/development.md#web-front-end)
```

## Private docs

`private-docs/` is a submodule pointing at a private, access-restricted repository with operational
notes. If you have access, run `git submodule update --init --checkout private-docs` and read
`private-docs/CLAUDE.md` before working; its rules apply on top of this file. Nothing from it is copied
into this repository. It's not needed to build, test or contribute, and recursive clones skip it
(`update = none`).

## Containers

Clean up after yourself: `make test-db` starts its own Postgres container and removes it, and anything
else you start for testing is removed when you're done. Leave containers, images and volumes you
didn't create alone.

## Git

- Commits are SSH-signed (global git config), authored as the maintainer.
- One-line, imperative subjects that say what the change is; no issue numbers, no AI attribution or
  co-author trailers.
- One or two commits per slice (the change, optionally a clean-up). Push the branch; don't merge to
  `main` or open PRs unless asked.
