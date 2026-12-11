# Architecture

kei-kun is one Go binary (`cmd/kei-kun`) talking to the Discord gateway and REST API through
[disgo](https://github.com/disgoorg/disgo), with its state in Postgres. It serves one guild (`GUILD_ID`).
Decisions behind this shape are recorded in [adr/](adr/README.md).

## Process

On start, `cmd/kei-kun/main.go`:

1. reads and validates the environment ([configuration.md](configuration.md)); any error exits with status 1;
2. sets up the slog logger (JSON or text on stdout) as the process default;
3. connects to Postgres, retrying once a second for up to a minute;
4. applies the embedded goose migrations (`internal/db/migrations`), logging each one applied;
5. builds the disgo client and the slash command router: intents Guilds, Guild Members, Guild Messages,
   Message Content, Guild Moderation; caches for guilds, channels, roles and members (members of
   `GUILD_ID` are chunked on connect); disgo's message cache is off, `modlog` keeps its own in Postgres;
6. builds the shared services (`logpost`, `cases`) and the feature services (`modlog`, `antispam`),
   handing each the client's REST API, caches and identity it uses, and adds the features as listeners;
7. registers the slash commands as guild commands for `GUILD_ID` (overwriting the set there);
8. opens the gateway and starts the hourly message-cache purge;
9. runs until SIGINT or SIGTERM, then waits for the purge job to stop, closes the gateway (10 s budget)
   and closes the database pool.

## Packages

| Package | Responsibility | Depends on |
|---|---|---|
| `cmd/kei-kun` | Config from the environment, wiring, process lifecycle, `/status` command. The only place that knows every feature. | everything below |
| `internal/antispam` | Honeypot channel and cross-channel duplicate detection ([antispam.md](antispam.md)). `decide.go` is pure logic; `antispam.go` is the event listener and side effects; `queries.go` owns `honeypot_hits`. | `db`, `cases`, `logpost`, `discordfmt` |
| `internal/modlog` | Message cache and event logging ([logging.md](logging.md)). `embeds.go` builds embeds (pure); `modlog.go` handles events and the purge job; `queries.go` owns `message_cache`. | `db`, `logpost`, `discordfmt`, `gwext` |
| `internal/core` | The contract between modules and the host ([ADR 0003](adr/0003-module-architecture.md)): `Module` and its optional capabilities (`Commander`, `Interactive`, `Listener`, `Trigger`, `Worker`, `Reporter`), `Command`, `Subscriptions` and `On`, the chain's `Message` and `Verdict`, `Job` and `Every`, health types, settings sources (`Source`, `Fixed`) and the shared settings group `Shared`. No other logic. | disgo |
| `internal/host` | Runs modules: registration with its checks, the one disgo listener, per-module shards, the message chain, the interaction router and its error policy, jobs, health, shutdown. Only `cmd/kei-kun` and tests import it (depguard `host-from-main`). Built in `0b-host`; modules move onto it in `0b-modules`. | `core`, `gwext`, disgo |
| `internal/cases` | Moderation cases, numbered per guild: open a case, record its log message. Each call runs on the `db.DBTX` it is given, so a caller can commit a case with its own rows. | `db` |
| `internal/logpost` | Posting to log channels: splits embeds into messages of 10, pings nobody unless the post says so, a zero channel is off, failures are logged here. Sends synchronously for now (queues and coalescing come with the module host, ADR 0003). | disgo |
| `internal/discordfmt` | Text for Discord: escaping, code-block quoting, truncation, user lines, timestamps, colours. | — |
| `internal/db` | The pgx pool (`Open`), embedded migrations (`Migrate`), `DBTX` (pool or transaction), `InTx`, snowflake conversion (`ID64`, `FromDB`). | pgx, goose |
| `internal/gwext` | Gateway handler override: one bulk-delete event instead of disgo's per-message deletes. | disgo |
| `internal/testdb` | Test helper: an isolated, migrated schema per test (`Pool`, `URL`). Imported by tests only. | `db` |
| `internal/discordtest` | Test helper: a recording fake of disgo's `rest.Rest`, a real `bot.Client` around it with seeded caches (self user `SelfID`), and builders for gateway events and interactions. Imported by tests only. | disgo, `gwext` |

Each feature reaches Discord through small interfaces it declares itself (the REST calls, cache reads and
bot identity it uses), satisfied by the disgo client's `Rest`, `Caches` and the client; handlers never
take the client from the event (forbidigo). Handlers have the shape `func(ctx, *events.X) error`: a
failed step doesn't stop the later ones, the failures are joined and returned, and the listener's
`OnEvent` logs them once.

Pure decision logic lives apart from code that calls Discord or the database, so it can be
table-tested: `decide.go` and `embeds.go` take no clock (time is a parameter) and do no I/O.

## Layers

Packages under `internal/` are in one of two layers:

- **Feature packages** (`antispam`, `modlog`; later `mod`, `tags`, …) each own one feature: its
  listeners, commands, jobs and decision logic.
- **Shared packages** (`core`, `db`, `cases`, `logpost`, `discordfmt`, `gwext`, `testdb`, `discordtest`) hold
  what more than one feature needs. Each is named for what it
  provides; grab-bag names (`util`, `common`, `helpers`, …) are rejected by the linter.

A feature may import shared packages, never another feature. A shared package never imports a feature.
`cmd/kei-kun` sits above both and is the only place that knows every feature. depguard enforces this
(`.golangci.yml`, rule `features-independent`); a new feature package adds itself to that rule's deny
list. When two features need the same code, it moves down into a shared package rather than one feature
importing the other.

`internal/host` sits beside `cmd/kei-kun`, above both layers: it imports `core` and no feature, and
only `cmd/kei-kun` and tests import it. Features depend on `core`, never on the host.

**Slice 0b in progress** ([ADR 0003](adr/0003-module-architecture.md)): `core` and `host` exist;
`antispam` and `modlog` become modules and `cmd/kei-kun` only wires modules together in `0b-modules`.
Until then the binary runs the event flow below; [the module host](#the-module-host) describes the
flow after.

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

### The module host

From `0b-modules`, disgo runs events synchronously and the host is its only listener:

```
Discord gateway ──> disgo (sync: listeners run on the gateway loop, in order)
                      └──> host.OnEvent    drops other guilds, never blocks
                             ├──> module shards     per subscriber: shard hash(key), bounded FIFO
                             ├──> chain shards      GuildMessageCreate, by author: steps in order
                             └──> router            interactions, one goroutine each
```

- *- **Shards.** Each module with subscriptions has `Shards` goroutines (default 8, per module with
  `core.Limited`), each with a FIFO of `MaxQueue / Shards` (default 10 000 per module, never more
  shards than that). Events with the same non-zero key go to the same shard, picked by a mixing hash so
  real snowflakes spread, and run in gateway order, one at a time; a zero or nil key goes round-robin
  to the next shard with room. A full queue drops the event for that module only, counts it, warns at
  most once a minute (drops in between are logged a minute later or at shutdown), and the module
  reports Degraded for a minute after the last drop.
- **Contexts.** `Start(ctx)` derives the module context from `ctx` without its cancellation; each call
  gets a timeout from it, starting when the shard picks the event up (`core.Limits.Timeout`, default
  30 s). Every handler, chain step, interaction and job runs under `recover`; an error or panic is
  logged once with the module and event and counted in the module's health. `Start` fails for a
  `Trigger` without a chain, a second `Start`, or after `Shutdown`.
- **The chain** (`h.Chain(antispam, tags, autoresp, levels)`) runs the `Trigger` steps in order per
  message: the first `Claim` wins and later steps see it in `Message.Claimed` (the host owns it and
  resets it before each step); `Drop` stops the chain; an error keeps the step's verdict, a panic or
  unknown verdict counts as `Pass`. Plain listeners on `GuildMessageCreate` are observers and see every
  message, dropped ones too, concurrently with the chain (a module that is both gets it on both paths).
  The chain's health row, `chain`, counts the messages it handled and its own queue drops. Order across
  modules isn't guaranteed, only within the chain.
- **Interactions.** Each `Command` is mounted in its own router group and each `Interactive` module
  under `/<name>`. Registration fails unless every path of a command's `Create` reaches the handler
  registered for exactly that path in its group (not a shorter one, which would take it by prefix) and
  no earlier route takes it or its autocomplete, and fails if a command route would take a module's
  components or modals. A middleware per mount sets the context (module context, the command's
  `Timeout` or the module's; 2 s for autocomplete), records the acknowledgement and recovers panics. On
  an error or panic it answers on a fresh 5 s context: an ephemeral message if nothing was sent, an edit
  of the original response after `DeferCreateMessage`, an ephemeral follow-up after
  `DeferUpdateMessage` or an answer; autocomplete gets no choices. Paths nobody handles (stale buttons)
  get "This no longer works", counted in the `router` health row.
- **Health** gives a row per module (its `Reporter`, bounded to 2 s, plus what the host measured and
  any call running for 10 s or more), then `chain` and `router`.
- **Shutdown(ctx)** stops intake and cancels the jobs, then waits for shards, interactions and jobs.
  If `ctx` ends first it cancels the module context, discards what is still queued (counted and logged
  per module) and returns an error naming the calls still running; with nothing running or queued it
  just finishes. Job owners (`logpost`, the scheduler) keep accepting work after their job's context
  ends, since the shards drain after it.

Database

Postgres 17, accessed with pgx v5. The schema lives in `internal/db/migrations/*.sql`, one sequence
embedded in the binary and applied with goose at start. A migration is never edited once it has been
deployed; a change is then a new numbered file. Until the first deployment the existing files are still
edited in place. Snowflakes are stored as `BIGINT` (`db.ID64`, `db.FromDB`).

Every migration starts with `-- owner: <package>` and creates only that package's tables; queries live
in the owning package, and a test in `db` (`TestTableOwners`) fails if a package's SQL names a table it
doesn't own. Other packages go through the owner (`cases` for cases). The tables for the whole plan are
created up front:

| Migration | Owner | Tables | Purpose |
|---|---|---|---|
| `00001_settings.sql` | `settings` (later) | `guild_config` | runtime settings overriding the environment |
| `00002_cases.sql` | `cases` | `cases`, `case_counters` | moderation cases numbered per guild (anti-spam now, mod commands in slice 2) |
| `00003_scheduler.sql` | `scheduler` (slice 3) | `scheduled_actions` | persistent scheduler (tempban expiry, …) |
| `00004_tags.sql` | `tags` (slices 5–6) | `tags`, `tag_aliases` | tags |
| `00005_autoresp.sql` | `autoresp` (slice 7) | `autoresponses` | auto responses |
| `00006_sticky.sql` | `sticky` (slice 8) | `stickies` | sticky messages |
| `00007_levels.sql` | `levels` (slices 10–11) | `xp`, `level_roles` | levels |
| `00008_modlog.sql` | `modlog` | `message_cache` | content for delete/edit logs, purged after the TTL |
| `00009_antispam.sql` | `antispam` | `honeypot_hits` | every honeypot message, live or shadow |

## Shadow mode

`SHADOW_MODE` (default on) is a process-wide switch read at start. A feature that acts on members or
messages (bans, timeouts, deletes, role changes) must check it and, in shadow mode, do everything except
the Discord write and the case: detect, record, log and post a grey `[shadow] would …` alert. Features
that only observe (logging) ignore it. Slice 1 behaviour: [antispam.md](antispam.md#shadow-mode).

## Adding a feature slice

1. **Architecture check first** ([development.md](development.md#architecture-check)): which package owns
   the feature, which seams and shared types it uses, whether it needs anything new from core. If a cleaner
   result needs an architecture change, propose it and get an ADR decided before writing the feature.
2. Put the feature in its own `internal/<feature>` package, written as a module
   ([development.md](development.md#writing-a-module)): pure decision code in its own file with
   table tests, the listener/command code next to it, its queries in its own `queries.go` with
   integration tests (`internal/testdb`), and the Discord calls it makes behind interfaces it declares.
3. Schema changes: a new migration file starting with `-- owner: <package>`.
4. Configuration: parse and validate in `cmd/kei-kun/config.go`, document in `.env.example` and
   [configuration.md](configuration.md).
5. Wire it in `cmd/kei-kun/main.go`: build it with its dependencies and register it with the host (until
   `0b-modules` lands, the slice-1 features are still wired by hand there).
6. Respect shadow mode if it acts on members or messages.
7. Write `docs/<feature>.md`: behaviour, commands, config, permissions, failure behaviour, shadow mode.
