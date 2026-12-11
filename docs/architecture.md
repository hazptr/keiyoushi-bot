# Architecture

kei-kun is one Go binary (`cmd/kei-kun`) talking to the Discord gateway and REST API through
[disgo](https://github.com/disgoorg/disgo), with its state in Postgres. It serves one guild (`GUILD_ID`).
Decisions behind this shape are recorded in [adr/](adr/README.md).

## Process

On start, `cmd/kei-kun/main.go`:

1. reads and validates the environment ([configuration.md](configuration.md)); any error exits with status 1;
2. sets up the slog logger (JSON or text on stdout) as the process default;
3. connects to Postgres, retrying once a second for up to a minute;
4. applies the embedded goose migrations (`internal/store/migrations`), logging each one applied;
5. builds the feature services (`modlog`, `antispam`) and the slash command router;
6. builds the disgo client: intents Guilds, Guild Members, Guild Messages, Message Content, Guild
   Moderation; caches for guilds, channels, roles and members (members of `GUILD_ID` are chunked on
   connect); disgo's message cache is off, `modlog` keeps its own in Postgres;
7. registers the slash commands as guild commands for `GUILD_ID` (overwriting the set there);
8. opens the gateway and starts the hourly message-cache purge;
9. runs until SIGINT or SIGTERM, then waits for the purge job to stop, closes the gateway (10 s budget)
   and closes the database pool.

## Packages

| Package | Responsibility | Depends on |
|---|---|---|
| `cmd/kei-kun` | Config from the environment, wiring, process lifecycle, `/status` command. The only place that knows every feature. | everything below |
| `internal/antispam` | Honeypot channel and cross-channel duplicate detection ([antispam.md](antispam.md)). `decide.go` is pure logic; `antispam.go` is the event listener and side effects. | `store`, `modlog` (embed helpers, `Post`: the one allowed exception, see [Layers](#layers)) |
| `internal/modlog` | Message cache and event logging ([logging.md](logging.md)). `embeds.go` builds embeds (pure); `modlog.go` handles events and the purge job. | `store`, `gwext` |
| `internal/store` | The pgx pool, embedded migrations, and the queries used so far. | pgx, goose |
| `internal/gwext` | Gateway handler override: one bulk-delete event instead of disgo's per-message deletes. | disgo |
| `internal/testdb` | Test helper: an isolated, migrated schema per test. Imported by tests only. | `store` |
| `internal/discordtest` | Test helper: a recording fake of disgo's `rest.Rest`, a real `bot.Client` around it with seeded caches (self user `SelfID`), and builders for gateway events and interactions. Imported by tests only. | disgo, `gwext` |

Pure decision logic lives apart from code that calls Discord or the database, so it can be
table-tested: `decide.go` and `embeds.go` take no clock (time is a parameter) and do no I/O.

## Layers

Packages under `internal/` are in one of two layers:

- **Feature packages** (`antispam`, `modlog`; later `mod`, `tags`, …) each own one feature: its
  listeners, commands, jobs and decision logic.
- **Shared packages** (`store`, `gwext`, `testdb`; later small helper packages such as a `discordfmt`
  for escaping and truncation) hold what more than one feature needs. Each is named for what it
  provides; grab-bag names (`util`, `common`, `helpers`, …) are rejected by the linter.

A feature may import shared packages, never another feature. A shared package never imports a feature.
`cmd/kei-kun` sits above both and is the only place that knows every feature. depguard enforces this
(`.golangci.yml`, rule `features-independent`); a new feature package adds itself to that rule's deny
list. When two features need the same code, it moves down into a shared package rather than one feature
importing the other.

One exception remains from slice 1: `antispam` imports `modlog` for its embed and posting helpers
(`Post`, `Quote`, `Truncate`, the colours). It is allowed by name (rule `modlog-helpers-antispam-only`)
until slice 0b moves those helpers into a shared package; that ADR settles the exact package set.

**Coming in slice 0b:** a `Module` interface (name, slash commands, event listeners, background jobs,
health) that each feature package implements, Discord REST behind small consumer-side interfaces so
modules are tested with fakes, per-module query files, and a thin core package for shared types.
`cmd/kei-kun` will then only wire modules together. Until then the boundaries above hold by convention.

## Event flow

```
Discord gateway ──> disgo (async event manager: one goroutine per event)
                      │  MESSAGE_DELETE_BULK replaced by gwext.GuildMessageDeleteBulk
                      ├──> handler.Router      slash commands (/status)
                      ├──> modlog.Service      cache messages, post logs
                      └──> antispam.Service    honeypot, duplicates
```

Every listener receives every event and ignores the types and guilds it doesn't handle. Events are
dispatched asynchronously, so listeners run concurrently and events for the same message are not
ordered with respect to each other. disgo hands listeners no context: each listener creates its own
bounded one per event (30 s in `modlog`, 1 min in `antispam`).

## Database

Postgres 17, accessed with pgx v5. The schema lives in `internal/store/migrations/*.sql`, embedded in the
binary and applied with goose at start. A migration is never edited once it has been deployed; a change
is then a new numbered file. Until the first deployment, `00001_init.sql` is still edited in place.
Snowflakes are stored as `BIGINT`.

Migration `00001_init.sql` creates the tables for the whole plan up front:

| Table | Used by | Purpose |
|---|---|---|
| `message_cache` | modlog (slice 1) | content for delete/edit logs, purged after the TTL |
| `honeypot_hits` | antispam (slice 1) | every honeypot message, live or shadow |
| `cases`, `case_counters` | antispam (slice 1), cases (slice 2) | moderation cases numbered per guild |
| `scheduled_actions` | slice 3 | persistent scheduler (tempban expiry, …) |
| `tags`, `tag_aliases` | slices 5–6 | tags |
| `autoresponses` | slice 7 | auto responses |
| `stickies` | slice 8 | sticky messages |
| `xp`, `level_roles` | slices 10–11 | levels |
| `guild_config` | later | runtime settings overriding the environment |

## Shadow mode

`SHADOW_MODE` (default on) is a process-wide switch read at start. A feature that acts on members or
messages (bans, timeouts, deletes, role changes) must check it and, in shadow mode, do everything except
the Discord write and the case: detect, record, log and post a grey `[shadow] would …` alert. Features
that only observe (logging) ignore it. Slice 1 behaviour: [antispam.md](antispam.md#shadow-mode).

## Adding a feature slice

1. **Architecture check first** ([development.md](development.md#architecture-check)): which package owns
   the feature, which seams and shared types it uses, whether it needs anything new from core. If a cleaner
   result needs an architecture change, propose it and get an ADR decided before writing the feature.
2. Put the feature in its own `internal/<feature>` package: pure decision code in its own file with
   table tests, the listener/command code next to it, queries in the store with integration tests
   (`internal/testdb`).
3. Schema changes: a new migration file.
4. Configuration: parse and validate in `cmd/kei-kun/config.go`, document in `.env.example` and
   [configuration.md](configuration.md).
5. Wire it in `cmd/kei-kun/main.go` (listener, commands, background jobs with the process context).
6. Respect shadow mode if it acts on members or messages.
7. Write `docs/<feature>.md`: behaviour, commands, config, permissions, failure behaviour, shadow mode.
