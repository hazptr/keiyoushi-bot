# Architecture

kei-kun is one Go binary (`cmd/kei-kun`) talking to the Discord gateway and REST API through
[disgo](https://github.com/disgoorg/disgo), with its state in Postgres. It serves one guild (`GUILD_ID`).
Decisions behind this shape are recorded in [adr/](adr/README.md).

## Process

On start, `cmd/kei-kun/main.go`:

1. reads and validates the process configuration from the environment ([configuration.md](configuration.md));
   any error exits with status 1;
2. sets up the slog logger (JSON or text on stdout) as the process default, and removes a
   [health report](#health-check) left by the previous run;
3. connects to Postgres, retrying once a second for up to a minute, and applies the embedded goose
   migrations (`internal/db/migrations`) under the schema's migration lock, logging each one applied;
   then registers the [settings](#settings) groups (`shared`, `antispam`, `modlog`) with the
   registry, seeding a group stored for the first time from its environment variables (an invalid
   one exits with status 1) and warning about variables that differ from what is stored;
4. builds the disgo client: intents Guilds, Guild Members, Guild Messages, Message Content, Guild
   Moderation; caches for guilds, channels, roles and members (members of `GUILD_ID` are chunked on
   connect); disgo's message cache is off, `modlog` keeps its own in Postgres; events run synchronously,
   with the `gwext` bulk-delete handler and no listeners yet;
5. builds the services (`logpost`, `cases`) and the modules (`modlog`, `antispam`, `status`,
   `healthcheck`, and `dashboard` when `DASHBOARD_BASE_URL` is set), handing each its live settings and the client's REST API, caches, gateway and
   identity it uses; a module whose settings group (or `shared`) is invalid in the database is
   replaced by `settings.Unavailable` (Down, with the problems) and left out of the chain;
6. creates the [host](#the-module-host), registers the modules (`logpost` is one too), declares the
   message chain (`antispam`) and adds the host as the client's only listener;
7. starts the host (shards and jobs; this fails for a misdeclared chain), registers the host's slash
   commands as guild commands for `GUILD_ID` (overwriting the set there), and opens the gateway;
8. runs until SIGINT or SIGTERM (a signal while connecting is a clean stop too), then closes the gateway
   (5 s), shuts the host down (10 s to drain the modules), closes `logpost` (5 s to send what the modules
   left), closes the REST client and the pool. Compose allows 25 s (`stop_grace_period`).

`main` holds no commands or handlers and starts no goroutines of its own. `kei-kun healthcheck`
runs none of this: it reads the health report and exits ([Health check](#health-check)). Nor does
`kei-kun settings`: `main` reads `GUILD_ID` and `DATABASE_URL`, connects once (`db.Connect`),
describes the groups and hands them to `settingscli.Run`, the settings CLI
([Settings](#settings)), which never migrates or seeds.

## Packages

| Package | Responsibility | Depends on |
|---|---|---|
| `cmd/kei-kun` | Process config from the environment (`config.go`), the settings groups' env seeds and variable map (`seed.go`), registering the groups and handing out their live values (`settings.go`), building the services and modules, wiring the host, process lifecycle; dispatching the `healthcheck` and `settings` subcommands (`settingscli.go` opens the database and describes the groups for `settingscli`). The only place that knows every feature. | everything below |
| `internal/antispam` | Honeypot channel and cross-channel duplicate detection ([antispam.md](antispam.md)): the chain's first step (`Trigger`), with its mode as health. `decide.go` is pure logic; `recent.go` remembers whom it acted on, so one burst gets one action; `antispam.go` is the module and its side effects; `settings.go` its settings, defaults and spec; `queries.sql` and its wrapper `queries.go` own `honeypot_hits`. | `core`, `settings`, `db`, `cases`, `logpost`, `discordfmt` |
| `internal/modlog` | Message cache and event logging ([logging.md](logging.md)): a `Listener` (message events keyed by channel, member events by user, audit entries unordered), a `Worker` (the hourly purge) and a `Reporter` (estimated cached rows). `embeds.go` builds embeds (pure); `modlog.go` is the module; `settings.go` its settings, defaults and spec; `queries.sql` and its wrapper `queries.go` own `message_cache`. | `core`, `settings`, `db`, `logpost`, `discordfmt`, `gwext` |
| `internal/status` | `/status`, for staff only (`core.Shared.IsStaff`): version, uptime, gateway latency and a line per row of the host's health report. It takes `shared`, or the empty group (owner and Administrators) while `shared` is invalid. | `core`, `discordfmt` |
| `internal/healthcheck` | The container's health probe ([Health check](#health-check)): a `Worker` writing the gateway state and the modules that are down to a file, and `Check`, which `kei-kun healthcheck` runs on it. | `core`, disgo |
| `internal/core` | The contract between modules and the host ([ADR 0003](adr/0003-module-architecture.md)): `Module` and its optional capabilities (`Commander`, `Interactive`, `Listener`, `Trigger`, `Worker`, `Reporter`), `Command`, `Subscriptions` and `On`, the chain's `Message` and `Verdict`, `Job` and `Every`, health types, settings sources (`Source`, `Fixed` for tests), `FieldError` (a `Validate` error by setting key) and the shared settings group `Shared` with the bot's one staff rule (`Shared.IsStaff` over a `Member`: the guild's owner, Administrators, staff roles; `MemberFromCache` builds the `Member` from the gateway caches through `MemberCache`, failing when the guild or a role isn't cached), `HasAnyRole` and `CheckRoles` for role-list settings. No other logic. | disgo |
| `internal/settings` | Guild settings groups ([ADR 0004](adr/0004-settings-in-database.md), [Settings](#settings)): the field DSL a group's `Spec` is written in, the codec between a group and its JSON document, `ParseText` and `FormatText` for text input and output, `CheckSpec`, `Live` (a `core.Source` whose value is swapped atomically), the spec of `core.Shared`, and the registry and store: `Register`/`Describe`, `Load`, `Write`, `Set`, `History`, `Unavailable`. Owns `guild_settings` and `guild_settings_audit` (`queries.sql`, wrapped in `queries.go`). Imports no feature. | `core`, `db`, disgo, pgx |
| `internal/host` | Runs modules: registration with its checks, the one disgo listener, per-module shards, the message chain, the interaction router and its error policy, jobs, health, shutdown. Only `cmd/kei-kun` and tests import it (depguard `host-from-main`). | `core`, `gwext`, disgo |
| `internal/cases` | Moderation cases, numbered per guild: open a case, record its log message. Each call runs on the `db.DBTX` it is given, so a caller can commit a case with its own rows. Queries in `queries.sql`. | `db` |
| `internal/logpost` | Posting to log channels ([logging.md](logging.md#posting)): a queue of up to 1000 posts and a sender per channel, consecutive embed-only posts coalesced (10 embeds, 6000 characters per message), pings nobody unless the post says so, a zero channel is off, failures logged and counted here. A module (`Worker` for its senders' context, `Reporter`); keeps accepting posts after its job ends and drains at `Close`, after the host. `Flush` sends synchronously for tests. | `core`, disgo |
| `internal/discordfmt` | Text for Discord: escaping, code-block quoting, truncation, user lines, timestamps, colours. | — |
| `internal/settingscli` | `kei-kun settings` ([configuration.md](configuration.md#settings-cli)): parses the command line and runs `show`, `set`, `reset`, `history` on the groups `cmd/kei-kun` hands it (an `Editor` interface over `*settings.Group`), printing values as shell words. An editor, like `dashboard`: imports shared packages only, imported only by `cmd/kei-kun` (depguard `editors-from-main`). | `settings`, `core`, pgx |
| `internal/dashboard` | The staff dashboard's server ([dashboard.md](dashboard.md), [ADR 0006](adr/0006-dashboard-web-foundation.md)): its configuration, the `dashboard` module (job `serve`, health: OK or Degraded, never Down), the `http.Server`, the mux of [Dashboard routes](#dashboard), the middleware every response of its handler goes through (recover, security headers and CSP, host check, request log, timeout, body limit), the built SPA from `DASHBOARD_WEB_DIR` with its fallback, and the `/api` dispatcher mounting each `webapi.Provider` behind the access gate. An editor: imported only by `cmd/kei-kun` (depguard `editors-from-main`). | `core`, `webapi` |
| `internal/webapi` | The contract between the dashboard and the sections that contribute to it: `Provider`, `Router` (`Admin` for routes only the guild owner and Administrators may use), the typed registrations `Get`, `Query`, `Post`, `Patch`, `Delete` and the plain `Raw`, `Collect`, `Error` and `FieldError` (the JSON error envelope), `Viewer` (`ViewerOf`, `WithViewer`), and the JSON rules (`encoding/json/v2`: nil slices and maps as `[]` and `{}`, unknown request members refused). No server, auth or SQL; any feature may implement a `Provider`. | `core`, disgo's snowflake |
| `internal/db` | The pgx pool (`Open`, which waits for Postgres; `Connect`, one attempt for the CLI), embedded migrations (`Migrate`), `DBTX` (pool or transaction), `InTx`, snowflake conversion (`ID64`, `FromDB`). | pgx, goose |
| `internal/gwext` | Gateway handler override: one bulk-delete event instead of disgo's per-message deletes. | disgo |
| `internal/testdb` | Test helper: an isolated, migrated schema per test (`Pool`, `URL`). Imported by tests only. | `db` |
| `internal/discordtest` | Test helper: a recording fake of disgo's `rest.Rest`, a real `bot.Client` around it with seeded caches (self user `SelfID`), and builders for gateway events and interactions. Imported by tests only. | disgo, `gwext` |

Each feature reaches Discord through small interfaces it declares itself (the REST calls, cache reads and
bot identity it uses), satisfied by the disgo client's `Rest`, `Caches` and the client; handlers never
take the client from the event (forbidigo). Handlers have the shape `func(ctx, *events.X) error`: a
failed step doesn't stop the later ones, the failures are joined and returned, and the host logs them
once. Handlers take the time from an injected clock (`now func() time.Time`), so tests pin timestamps.

Pure decision logic lives apart from code that calls Discord or the database, so it can be
table-tested: `decide.go` and `embeds.go` take no clock (time is a parameter) and do no I/O.

## Layers

Packages under `internal/` are in one of two layers:

- **Feature packages** (`antispam`, `modlog`, `status`, `healthcheck`; later `mod`, `tags`, …) each own one feature: its
  listeners, commands, jobs and decision logic.
- **Shared packages** (`core`, `settings`, `db`, `cases`, `logpost`, `discordfmt`, `gwext`, `testdb`, `discordtest`) hold
  what more than one feature needs. Each is named for what it
  provides; grab-bag names (`util`, `common`, `helpers`, …) are rejected by the linter.

- **Editors** (`settingscli`, `dashboard`; later `settingsapi`) change the settings through `settings`
  for an administrator. They import shared packages only and are imported only by `cmd/kei-kun`
  (depguard `editors-from-main`).

A feature may import shared packages, never another feature. A shared package never imports a feature.
`cmd/kei-kun` sits above both and is the only place that knows every feature. depguard enforces this
(`.golangci.yml`, rule `features-independent`); a new feature package adds itself to that rule's deny
list. When two features need the same code, it moves down into a shared package rather than one feature
importing the other.

`internal/host` sits beside `cmd/kei-kun`, above both layers: it imports `core` and no feature, and
only `cmd/kei-kun` and tests import it. Features depend on `core`, never on the host.

## The module host

disgo runs events synchronously and the host ([ADR 0003](adr/0003-module-architecture.md)) is its only
listener:

```
Discord gateway ──> disgo (sync: listeners run on the gateway loop, in order)
                      └──> host.OnEvent    drops other guilds, never blocks
                             ├──> module shards     per subscriber: shard hash(key), bounded FIFO
                             ├──> chain shards      GuildMessageCreate, by author: steps in order
                             └──> router            interactions, one goroutine each
```

- **Shards.** Each module with subscriptions has `Shards` goroutines (default 8, per module with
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
  get "Expired.", counted in the `router` health row.
- **Health** gives a row per module (its `Reporter`, bounded to 2 s, plus what the host measured and
  any call running for 10 s or more), then `chain` and `router`.
- **Shutdown(ctx)** stops intake and cancels the jobs, then waits for shards, interactions and jobs.
  If `ctx` ends first it cancels the module context, discards what is still queued (counted and logged
  per module) and returns an error naming the calls still running; with nothing running or queued it
  just finishes. Job owners (`logpost`, the scheduler) keep accepting work after their job's context
  ends, since the shards drain after it.

Registered today, in this order (the order of `/status`): `logpost` (job `send`, health), `modlog`
(listener, job `purge`, health), `antispam` (chain step, health, a one-minute timeout), `status`
(`/status`), `healthcheck` (job `report`) and, when `DASHBOARD_BASE_URL` is set, `dashboard` (job
`serve`, health). The chain is `antispam` alone. `modlog` observes `GuildMessageCreate` beside the chain, so
it caches messages anti-spam drops; anti-spam deleting a copy and `modlog` logging that delete are
ordered only by Discord.

## Dashboard

With `DASHBOARD_BASE_URL` set, the `dashboard` module serves the staff dashboard from the bot's
process ([dashboard.md](dashboard.md), [ADR 0006](adr/0006-dashboard-web-foundation.md)). Its job
`serve` listens on `DASHBOARD_LISTEN` from `Start`, independent of the gateway; when the host shuts
down it gives requests in flight 5 s, then closes. A listen or serve failure is returned, and the
host restarts the job with its backoff. Its health row is Degraded, never Down, while it isn't
serving or the web directory has no `index.html`, so the dashboard never takes the bot's health down.

Every response the handler writes goes through, outermost first (`http.Server`'s own answers to
malformed requests, such as an oversized header, don't): recover (a panic is a logged `500` with a
request ID, or a dropped connection once part of the response is out), security headers (CSP
without inline script, `nosniff`, frame and referrer policies, HSTS with an `https` base URL,
`no-store` on `/api`, `/auth` and every error page), the host check (`421` for a `Host` other than
the base URL's), a debug log record (method, route pattern, status, duration, request ID), a 15 s
request timeout and a 64 KB body limit. Under `/api` the last two are per route, defaults unless a
`Raw` route sets `RawOpts.Timeout` (which also moves the connection's read and write deadlines) or
`RawOpts.BodyLimit`; a path the mux would redirect is a `404` envelope there instead. The mux holds
exactly four patterns:

| Pattern | Handler |
|---|---|
| `/api/` | The API dispatcher: an inner mux with one method-less pattern per registered path; a path nobody registered is `404` `not_found`, a method it doesn't serve `405` `method_not_allowed` with `Allow`, both in the JSON envelope. `HEAD` is served wherever `GET` is. |
| `GET /auth/login`, `GET /auth/callback` | Sign-in (not available yet: `503`). |
| `/` | The built SPA from `DASHBOARD_WEB_DIR` (opened per request through `os.Root`): files as built, `/assets/` cached for a year with `Last-Modified`, everything else `no-cache` with an `ETag` of size and modification time (no `Last-Modified`, so a rolled-back `index.html` is never a `304`); `index.html` for every other GET path that isn't a file, never for `/api`, `/auth` or a missing asset (`404`), judged on the path with empty and `.` segments removed; dotfiles `404`, `..` `400`, other methods `405`. Without `index.html` every path here is `503` "Dashboard not built." (the health row names the directory). |

A section is a `webapi.Provider` that `main` lists, in navigation order: its endpoints mount under
`/api/m/<name>/`, each behind the access gate, the admin-only check (`403` `admin_only`) and the
error envelope (`{"error": {"code", "message", "fields": [{"field", "code", "message"}]}}`: a
stable code and the text rendered by the server, which the app shows as it is; an error that isn't
a `webapi.Error` is `500` `internal` with the request ID, logged with its cause; a deadline `503`
`timeout`, logged at warn; a client that went away gets nothing, logged at debug). `dashboard.New` fails, never panics,
for a bad or repeated section name, a malformed or repeated path, two handlers for one method and
path, a registration outside `API`, or a pattern the mux refuses or finds in conflict. Until sign-in
exists the access gate answers `401` `unauthenticated` on every `/api` route.

## Health check

`kei-kun healthcheck` is the container's probe (compose `healthcheck`; the distroless image has no shell
or HTTP client, and the probe must not depend on the dashboard's optional port). The `healthcheck` module's job writes a small JSON report
every 15 s to `HEALTH_FILE` (written to a temporary file and renamed, so it is never read half-written):
the time, the gateway's state and the health rows in state Down. The subcommand reads it and exits 0
(healthy) or 1, printing why:

- no report: still starting (waiting for Postgres, migrating), or stopped; `main` removes the previous
  run's report at start and the job removes its own when it stops;
- a report older than a minute (the process is hung, or the report can't be written) or dated in the
  future (a clock step, or a stray file);
- the gateway not `Ready` (connecting, resuming, disconnected);
- a module down (for example `modlog` when the message cache can't be read). Degraded rows count as
  healthy.

The report never stops the bot: a failure to remove or write it is logged as a warning and the bot
runs on, its report going stale. Compose runs the container read-only with a tmpfs on `/tmp`, where
the report lives.

Docker only marks the container unhealthy; it doesn't restart it for that. An auto-restarter
(autoheal and the like) doesn't help: a Discord outage reads as unhealthy, a restart doesn't cure it,
and each restart re-registers the slash commands.

## Database

Postgres 17 (compose and the tests pin one exact version), accessed with pgx v5. The schema lives in
`internal/db/migrations/*.sql`, one sequence embedded in the binary and applied with goose at start.
Migrators of one schema take turns: `db.Migrate` holds a session-level advisory lock keyed by the
schema while it runs, so two processes starting together apply each migration once. A migrator that
finds the lock taken logs `waiting for another migrator` and gives up after `db.LockTimeout` (5 min). A migration is
never edited once it has been deployed; a change is then a new numbered file. Until the first
deployment the existing files are still edited in place. Snowflakes are stored as `BIGINT` (`db.ID64`,
`db.FromDB`).

Every migration starts with `-- owner: <package>` and creates only that package's tables; queries live
in the owning package, and a test in `db` (`TestTableOwners`) fails if a package's SQL names a table it
doesn't own.

Queries are generated with sqlc ([ADR 0005](adr/0005-generated-queries-with-sqlc.md)): the owner's
`internal/<package>/queries.sql`, checked against the migrations, becomes typed Go in
`internal/<package>/internal/queries`, which only the owner can import. Its `queries.go` wraps each
generated method in the package's own types (snowflakes, JSON, "none" as a zero value) and passes the
`db.DBTX` it was given, so transactions stay the caller's. Generated code is committed;
`make generate-check` (CI) fails when it is stale. Other packages go through the owner (`cases` for cases). The tables for the whole plan are
created up front:

| Migration | Owner | Tables | Purpose |
|---|---|---|---|
| `00001_settings.sql` | `settings` | `guild_settings`, `guild_settings_audit` | settings groups, one versioned JSON document per guild and group, and every version written |
| `00002_cases.sql` | `cases` | `cases`, `case_counters` | moderation cases numbered per guild (anti-spam now, mod commands in slice 2) |
| `00003_scheduler.sql` | `scheduler` (slice 3) | `scheduled_actions` | persistent scheduler (tempban expiry, …) |
| `00004_tags.sql` | `tags` (slices 5–6) | `tags`, `tag_names` | tags and every name they answer to |
| `00005_autoresp.sql` | `autoresp` (slice 7) | `autoresponses` | auto responses |
| `00006_sticky.sql` | `sticky` (slice 8) | `stickies` | sticky messages |
| `00007_levels.sql` | `levels` (slices 10–11) | `xp`, `level_roles` | levels |
| `00008_modlog.sql` | `modlog` | `message_cache` | content for delete/edit logs, purged after the TTL |
| `00009_antispam.sql` | `antispam` | `honeypot_hits` | every honeypot message acted on (one per burst), live or shadow |

The tables of packages still to come carry rules those packages build on (the migrations' tests in
`internal/db` pin them):

- **Scheduled actions** (`scheduled_actions`): `unban` (a tempban's end) and `unlock` (a timed channel
  lock); timeouts aren't scheduled, Discord ends them. A row is `pending` until it ends as `done`,
  `failed` or `cancelled`, with `finished_at` set. A target has at most one pending row per action
  (a partial unique index), so a stale unban never lifts a later ban:
  - A tempban schedules its end in the transaction that opens its case, with one upsert that replaces
    a pending unban, so two tempbans racing each other leave the later one's (`TestScheduledActionsUpsert`):

    ```sql
    INSERT INTO scheduled_actions (guild_id, action, target_id, run_at, case_id, payload)
    VALUES ($1, 'unban', $2, $3, $4, $5)
    ON CONFLICT (guild_id, target_id, action) WHERE state = 'pending'
    DO UPDATE SET run_at = EXCLUDED.run_at, case_id = EXCLUDED.case_id, payload = EXCLUDED.payload,
        attempts = 0, last_error = NULL
    ```

  - A permanent ban or an unban (command or audit entry) cancels the pending unban (`state =
    'cancelled'`, `finished_at`), and a permanent ban commits that cancel before it calls Discord, so
    the runner can't lift the ban after it lands.
  - The runner claims due rows with `FOR UPDATE SKIP LOCKED` and finishes them in the same
    transaction, holding the row lock across its Discord call. Runners never take the same row, and a
    cancel either lands before the claim or waits for the run and then finds the row finished. Since
    that wait can last a Discord call, the commands that cancel defer their interaction first.
- **Tag names** (`tag_names`, key `(guild_id, name)`): a tag's primary name and its aliases share one
  case-insensitive name space per guild (one unique index on `lower(name)`), so an alias can't take
  another tag's name or the reverse; a name can only point at a tag of its own guild (a composite
  foreign key). The `tags` package keeps the rest:
  - it trims and NFC-normalises every name before storing or comparing it, and compares through
    SQL's `lower()` only (`lower(name) = lower($1)`), never Go's case folding. The schema refuses
    what must never be stored: 1 to 64 characters, no leading or trailing spaces, no control
    characters;
  - a tag gets its primary name in the transaction that creates it, and has exactly one;
  - removing an alias deletes with `AND NOT is_primary`, so it can never take the primary name; a
    tag and all its names go only by deleting the tag, through the `tags` package (the foreign key
    cascades);
  - promoting an alias to primary is two statements in one transaction, demote the old primary then
    promote the alias (the one-primary index is checked per row, so a single swapping `UPDATE` can
    fail); `TestTagNameRules` runs both;
  - `lower()` follows the database's locale (the image's `en_US.utf8`, so `É` and `é` collide).
- **Derived values aren't stored**: a member's level comes from their XP, and a sticky message's count
  of messages since its last repost is kept in memory (a restart starts it again).

### Cases and the audit log

Discord writes an audit log entry for every ban, kick and timeout, including the bot's own. The rule
that keeps one case per action:

- The module that takes an action opens its case (anti-spam now, the mod commands in slice 2), with
  `source` `antispam` or `bot` and no `audit_entry_id`.
- Cases from the audit log (slice 2, `source = 'audit'`) are opened only for entries whose actor
  isn't the bot (`ID()`), and always carry the entry's ID; the unique index on `audit_entry_id` makes
  a replayed entry a no-op. A check constraint holds `source = 'audit'` exactly when
  `audit_entry_id` is set.
- The mod log skips the bot's own entries as well, since the acting module posts its own alert or case
  ([logging.md](logging.md#mod-actions)).

## Settings

A setting is one fixed-shape value per guild (a channel, a role list, a toggle, a limit); records staff
add and remove are feature data with their own tables. Settings come in groups: `shared`
(`core.Shared`: staff roles and log channels, spec in `settings`), and one per module that has
settings (`antispam`, `modlog`), each declared next to its `Settings` struct
([ADR 0004](adr/0004-settings-in-database.md)).

- **Spec.** A group's `settings.Spec` lists one field per leaf of its struct, built with the
  constructors `Bool`, `Int`, `Duration`, `String`, `Enum`, `Channel`, `Channels`, `Role`, `Roles`,
  `Shadow` and `ExemptRoles` (both with fixed keys), each with a key (`[a-z0-9_]`), an accessor (`func(*T) *V`) and form options (label, help,
  section, optional, maximum length, channel types). One list drives encoding, decoding, text input
  and, later, the dashboard form. `settings.CheckSpec` checks a spec; each group's tests call it.
- **Document.** A group is stored as a JSON object: IDs as decimal strings, durations as Go strings
  (`"30s"`), enums and strings as strings, lists as arrays, an unset ID as `null`. Decoding starts from
  the defaults, so an absent key takes its default; a value that doesn't decode is a
  `core.FieldError` for its key, as is a blank string that isn't optional or one with whitespace at
  either end (text input is trimmed, so every stored string reads back from its text) (IDs and lists may always
  be unset; requiring one is `Validate`'s rule). Keys no
  field knows are reported and kept: writes patch the stored document.
- **Validation.** `Validate` returns `core.FieldError`s (values) by key, joined; a cross-field rule names the
  field to change. Any other error is about the group as a whole. Bounds live only in `Validate`. A
  stored document's problems are reported in one list: the values that don't decode, then
  `Validate`'s on the rest (fields that didn't decode keep their defaults for it, and its problems
  about them are dropped), so one edit can repair everything.
- **Store.** `guild_settings` holds one row per guild and group: the document and a version.
  `guild_settings_audit` keeps every version written, with who (`actor_id`: the staff member, or
  the user a CLI write names with `--by`) and how (`via`: `seed`, `cli`, `dashboard`); a change's old value is the previous version's row (`Group.History` pairs
  them). A write is one transaction: lock the row, check the base version (`ErrConflict` if it
  moved), patch, decode and validate the whole document (`ValidationError`), write version + 1 and
  its audit row. A patch sets keys (`null` clears an ID or list) and resets keys, which removes
  them so they take their defaults; keys it doesn't touch are kept, unknown ones included. Known
  keys are stored in canonical form (`"1h0m0s"`), and a patch that changes nothing writes nothing.
  A migration that reshapes a group's document rewrites its latest audit row the same way.
- **Registry.** `settings.Register` (the bot) seeds a missing row once, as version 1 from the seed
  function or the defaults, then loads the row: the database wins, and the result lists the keys
  where the seed differs from it. An invalid row gives no `Live` and its problems, for that group
  only; `settings.Unavailable` stands in for the module (Down, with the problems). `Describe` (the
  CLI) adds a group without touching the database; `Load` and `Write` never seed; `Stored` says
  whether a group has a row. `Group.Set` (the
  dashboard) is `Write` plus the install: the snapshot and, if the module runs, its `Live` take what
  the locked row holds, the new value or, on a conflict, the current one. A mutex per group around
  the transaction and the install keeps installs in commit order. One process writes live values;
  a CLI write applies on the next start.
- **Live values.** A module takes `core.Source[Settings]` and reads `Current()` once per use, so a
  `settings.Live` (an atomically swapped, immutable snapshot) can replace `core.Fixed` without the
  module changing. Derived state (anti-spam's duplicate `Detector`) is rebuilt by comparing what it
  came from.

- **Wiring.** `cmd/kei-kun` registers every group of its `settingsList` (spec, seed, field) at
  start and passes each module its `Live` values. A group's first start seeds it from its
  environment variables (`seed.go`: a seed function per group and the variable → key map); every
  seed is checked before any group is registered, so a start that fails on one stores nothing
  (`Registry.Stored` tells which groups have a row). After that the stored value wins, and a
  variable that is set and differs from it is logged as a warning naming the CLI command (`Registered.Differs`, kept to the keys the environment set). A group whose
  stored document is invalid leaves its modules (for `shared`: every module that takes it) down as
  `settings.Unavailable`, its problems named `group.key`; the rest of the bot starts. Groups added
  later have no seed: `Register` with a nil seed stores their defaults.
- **CLI.** `kei-kun settings`: `cmd/kei-kun` describes every group of the same `settingsList` with
  `Describe` (so a new group needs no CLI code) and `internal/settingscli` uses `Load`, `Write` and
  `History`: `show` formats values with `FormatText` (quoted as shell words), `set` parses them with
  `ParseText` and writes over the version it just loaded (a stale one is a conflict, nothing
  written) and reports the keys whose stored value changed, `reset` writes a `Patch.Reset`. Writes are `via = 'cli'`, with `--by`'s user as the actor if given. It never seeds
  and installs nothing: the bot picks the change up at its next start
  ([configuration.md](configuration.md#settings-cli)).

## Shadow mode

Each acting module has its own shadow-mode setting, the `settings.Shadow` field of its spec (key
`shadow`, default on; today only anti-spam's). `SHADOW_MODE` (default on) only seeds anti-spam's on
its first start; after that it is changed where the settings live. A feature that acts on members or
messages (bans, timeouts, deletes, role changes) must check it and, in shadow mode, do everything except
the Discord write and the case: detect, record, log and post a grey `… skipped (shadow mode)` alert. Features
that only observe (logging) ignore it. Slice 1 behaviour: [antispam.md](antispam.md#shadow-mode).

## Adding a feature slice

1. **Architecture check first** ([development.md](development.md#architecture-check)): which package owns
   the feature, which seams and shared types it uses, whether it needs anything new from core. If a cleaner
   result needs an architecture change, propose it and get an ADR decided before writing the feature.
2. Put the feature in its own `internal/<feature>` package, written as a module
   ([development.md](development.md#writing-a-module)): pure decision code in its own file with
   table tests, the listener/command code next to it, its queries in its own `queries.sql` (an entry in
   `sqlc.yaml`, `make generate`) wrapped in `queries.go` with integration tests (`internal/testdb`),
   and the Discord calls it makes behind interfaces it declares
   ([development.md](development.md#writing-a-query)).
3. Schema changes: a new migration file starting with `-- owner: <package>`.
4. Settings: a `Settings` struct with its own `Validate`, its defaults and its spec
   ([development.md](development.md#writing-settings)).
5. Wire it in `cmd/kei-kun`: register its settings group (`settings.Register` with a nil seed, in
   `loadSettings`), build it with its dependencies (the group's live value, the clock) or
   `settings.Unavailable` when the group is invalid, and register it with the host (a chain step also
   goes into `h.Chain`).
6. Respect shadow mode if it acts on members or messages.
7. Write `docs/<feature>.md`: behaviour, commands, config, permissions, failure behaviour, shadow mode.
