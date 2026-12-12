# 0001. Foundations: Go and disgo, Postgres, single binary, shadow mode

- Status: Accepted
- Date: 2026-12-11
- Deciders: the maintainer

## Context

The bot was built to replace three hosted bots on a community server (moderation, logging, tags,
auto responses and sticky messages; levels; anti-spam). The aim is one bot under the operator's
control that covers the parts actually used, maintained by one person and self-hosted on a single
machine. It has to be cheap to operate, easy to back up and safe to introduce next to the bots it
replaces.

## Decision

1. **Go with [disgo](https://github.com/disgoorg/disgo).** disgo covers the gateway, typed
   interactions, a slash command router and a configurable cache. Go gives a single static binary, low
   memory use and straightforward concurrency.
2. **Postgres via `jackc/pgx/v5`, schema migrations with `pressly/goose`, embedded in the binary.**
   Migrations live in `internal/store/migrations`, are applied at start, and are only ever added, never
   edited once deployed (a deployed database has already applied them; goose would not run the edit). Snowflakes are `BIGINT`. The initial migration creates the tables for the whole
   feature plan up front.
3. **One binary, deployed as a Docker image** (static binary on distroless, non-root) with a compose
   file that also runs Postgres. The planned staff dashboard is served by the same binary as server-rendered
   Go templates (with htmx), not a separate front-end; settings will then move from the environment to a
   database table it edits. Backups are a nightly `pg_dump`.
4. **Shadow mode, on by default.** `SHADOW_MODE` unset means on. In shadow mode, features that act on
   members or messages detect, record and post a `[shadow] would …` alert, but make no Discord write and
   open no case. Rollout: run in shadow next to the old bots, then turn features live and remove each old
   bot as its replacement goes live.

## Consequences

- One language and one deployable; no JavaScript build chain, even with the dashboard.
- The bot owns its data (cases, message cache, tags, XP), so data from the bots it replaces has to
  be imported once.
- Postgres is a hard dependency at start: the bot waits up to a minute for it, then exits.
- Every acting feature must implement the shadow branch and document it.
- Snowflakes cross the `uint64`/`int64` boundary only inside the store, through one pair of conversion
  functions (`id64` and `fromDB`).

## Amendment (2026-12-12): dashboard stack

The dashboard is a React + TypeScript single-page app served by the bot from a directory in the image,
with a Go JSON API, not Go templates with htmx ([ADR 0006](0006-dashboard-web-foundation.md)). The bot
stays one Go binary and one deployable; the web build chain lives in `web/` and in the image build only.

## Amendment (2026-12-12): shadow alert titles

Shadow-mode alerts are titled `<feature>: <action> skipped (shadow mode)`, not `[shadow] would …`
(repository `CLAUDE.md`, Wording).
