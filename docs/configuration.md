# Configuration

The bot reads two kinds of configuration ([ADR 0004](adr/0004-settings-in-database.md)):

- **Process configuration** (*Setting* `bootstrap` below, and the required variables): token, guild,
  database, process logging, health file. Read from environment variables at every start
  (`cmd/kei-kun/config.go`); a change takes effect on the next start (`docker compose up -d`).
- **Settings** (every variable with a group and key in the *Setting* column): staff roles, log
  channels, anti-spam's and logging's settings. They live in the database, one group per document,
  and the settings CLI edits them there. Their variables only **seed** a group on its
  first start (`cmd/kei-kun/seed.go`): a group with no stored row is written from them, an unset
  variable taking the default. From then on the stored value wins and the variable is ignored.

With compose, the variables come from `.env` (copy `.env.example`).

## Value formats

- Every value is trimmed of surrounding whitespace. An empty value is the same as an unset one and
  takes the default.
- **IDs** are Discord snowflakes (Developer Mode, right-click → Copy ID). A value that isn't a number is an
  error.
- **ID lists** are separated by commas, spaces or both: `1, 2 3`.
- **Booleans** accept what Go's `strconv.ParseBool` accepts: `1 t T TRUE true True` and `0 f F FALSE false False`.
- **Durations** use Go's syntax: `30s`, `90m`, `1h30m`, `168h`. There is no `d` unit; a week is `168h`.

Invalid process values are reported all at once, and the bot exits with status 1 before connecting
to anything. Settings variables are read once the database is reached, and each group
is checked by its owner (the shared group, `core.Shared`: staff roles and log channels; anti-spam's,
`antispam.Settings`; logging's, `modlog.Settings`): a value that doesn't parse is reported by its
variable, one that parses but breaks a group's rule by the setting's key. An ID must be from 1 to
9223372036854775807; leave the variable empty for none. On a group's first start an invalid
variable stops the bot before anything is stored (status 1, every invalid value of every group
listed); once the group is stored, its variables are ignored with a warning instead (`settings: invalid
env ignored, group already stored`). That warning replaces the group's differing-value warnings below: while
one of a group's variables is invalid, none of its variables are compared with the stored values.

## Settings in the database

- Each group (`shared`, `antispam`, `modlog`) is one JSON document per guild in `guild_settings`, with
  a version. A key that isn't stored takes its default.
- Every version is kept in `guild_settings_audit`: who changed it (a staff member; none for the
  seed, and for the CLI unless `--by` names one), how (`seed`, `cli`, `dashboard`), when, and the
  document written. The first start's seed is version 1. `kei-kun settings history` lists them.
- **A variable that differs from the stored value** is logged at every start as a warning and
  ignored: `settings: env differs from stored value, ignored`, with the `variable`,
  its `group` and `key`, and a `fix`: the [settings CLI](#settings-cli) command,
  `kei-kun settings set <group> <key> <value>`. Only variables that are set are compared; an unset
  one never warns, whatever is stored. To make the warning go away, change the setting where it lives
  and then remove the variable from `.env` (or set it to the stored value). `LOG_CHANNEL_ID` warns
  for each `log_*` key it seeds that now differs; once any does, replace it with the per-category
  variables (or remove it) to silence the warning.
- **A stored group that doesn't decode or validate** stops only the modules using it: its own module,
  or for `shared` both `modlog` and `antispam`. Such a module is shown as down in `/status` and the
  container's health check, with each problem named by group and key (`shared.staff_roles`), and
  logged as an error at start (`settings: stored group invalid, modules down`). The rest of the bot runs; the group can be fixed in place and the module starts on
  the next restart.
- Each start logs one `settings loaded` record per group: its `version`, whether it was `seeded` now,
  whether it is `valid`, and for anti-spam its `shadow` mode.
- The [settings CLI](#settings-cli) changes a stored group. A development database can also be recreated (`docker compose down
  -v`) to seed again from `.env`; that also recreates development databases made before the store
  (its migration was edited in place before the first deployment).

## Settings CLI

`kei-kun settings` shows and changes the stored settings. Run it in the bot's container, whose
environment gives it `GUILD_ID` and `DATABASE_URL` (the only variables it reads):

```sh
docker compose exec kei-kun /kei-kun settings show [<group>]
docker compose exec kei-kun /kei-kun settings set [--by <user ID>] <group> <key> <value> [<key> <value>...]
docker compose exec kei-kun /kei-kun settings reset [--by <user ID>] <group> <key>...
docker compose exec kei-kun /kei-kun settings history [--limit <n>] <group>
docker compose restart kei-kun   # after set or reset: the bot reads its settings at start
```

When the bot isn't running, `docker compose run --rm kei-kun settings …` works the same. Options
come before the group. The CLI makes one attempt to reach the database (5 s at most): a database
that is down or refuses the login is an error at once, with the reason.

**Values are printed as shell words**, so a value `show` prints can be pasted back into `set`
as it is: bare when it holds only letters, digits and `_-.,:/@%+=` (`1h0m0s`, `1,2`, `ban`), in
single quotes otherwise (`'two words'`, `''` for an unset ID, an empty list or an empty string),
and as `$'…'` with `\n`, `\t`, `\'` and `\\` escapes when it holds a newline or a tab, so the row
stays on one line (bash, zsh and current POSIX shells read it). `set` trims every value; a stored
string never starts or ends with whitespace (it would be a problem), so nothing is lost. A value
that doesn't decode is shown as its stored JSON (`"kick"`), as is a key no setting knows.

- **`show`** prints every group (or one): its version and the last change (how, by whom, when),
  then a row per setting: key, value, type (an enum's values, `ban|softban`) and a note, `default`
  when the group doesn't store the key (it takes the default and follows it), `invalid` when it has
  a problem. A seeded group stores every key, so `default` appears after a `reset` or for settings
  added later. Keys the group stores but no setting knows are listed as `unknown key`. An invalid
  group lists its problems by key; its modules stay down until it is fixed and the bot restarted.
- **`set`** takes a key and a value per setting, one argument each, in the formats above: `1,2`
  or `'1 2'` for a list, `''` to unset an ID or a list, `60m` for a duration. Every value is parsed,
  then the changed group is checked as a whole (the same rules as a start: `Validate`), and it is
  written only if all of it is valid; otherwise nothing is written and every problem is listed by
  key. Set several keys at once when one rule spans them (`honeypot_action softban
  honeypot_delete_messages 1h`), or to fix an invalid group in one go. Values are stored in their
  canonical form (`60m` becomes `1h0m0s`); setting the value a key already has writes nothing.
  After a write it lists the keys whose stored value changed (`key = value`, `reset to the
  default`, `removed`), which can include a key whose stored form was rewritten canonically.
- **`reset`** removes keys from the group, so they take their defaults (and follow them when a later
  version changes them). It also removes a stored key no setting knows.
- **`history`** lists the group's versions, newest first (20 by default; `--limit` up to 1000): how
  each was written, by whom, when, and the keys it changed (`old -> new`, `(default)` for a key not
  stored); the seed lists what it stored.
- **`--by <user ID>`** records a Discord user as the change's author (`actor_id`, shown by `show`
  and `history`); without it the change is recorded as the CLI's, author unknown. An empty `--by`
  is refused. It is a label for
  the audit trail, not a permission check: whoever can run the command can change any setting.
- **Applies on restart.** The CLI is another process; the bot reads its settings when it starts
  and doesn't watch the table. If the group changes between the CLI's read and its write, the CLI writes
  nothing and reports a conflict (`conflict: <group> is now version N; nothing written`).
- The CLI never stores a group the bot hasn't: before the bot's first start `show` prints the
  defaults marked `not stored` and `set`/`reset` refuse; before its migrations ran (no
  tables) every command reports `no settings tables (bot not started yet)`.
- Exit status: `0` done (also for a change that changed nothing); `1` failed or refused, with
  nothing written, except when only printing the result failed after a write (the message then
  says the change was possibly saved); `2` a command line that doesn't parse or names no group
  (unknown subcommand or group, missing arguments, a bad option), with the usage. Results go to
  stdout, failures to stderr.

## Required

| Variable | Description |
|---|---|
| `DISCORD_TOKEN` | Bot token (Developer Portal → Bot → Reset Token). |
| `GUILD_ID` | The server the bot serves. Slash commands are registered as guild commands here; events from any other guild are ignored. `0` is an error. |
| `DATABASE_URL` | Postgres connection URL, e.g. `postgres://keikun@postgres:5432/keikun?sslmode=disable`. Settings it leaves out come from libpq's variables: the password from `PGPASSWORD` (or a password in the URL, percent-encoded). `compose.yaml` sets both, so set them yourself only when running the binary outside compose. |
| `POSTGRES_PASSWORD` | Read by `compose.yaml` only: the Postgres container's password, passed to the bot as `PGPASSWORD`. Any characters (single-quote it in `.env` if it contains `$`). |

## Mode and process

| Variable | Setting | Default | Description |
|---|---|---|---|
| `SHADOW_MODE` | `antispam` `shadow` | `true` | Anti-spam reports what it would do and does nothing. Unset means on, so a fresh deployment never starts banning by accident. Event logging is unaffected. See [antispam.md](antispam.md#shadow-mode). |
| `LOG_LEVEL` | bootstrap | `info` | Process log level: `debug`, `info`, `warn`, `error` (case-insensitive; slog offsets such as `info+2` also work). |
| `LOG_FORMAT` | bootstrap | `json` | Process log format on stdout: `json` or `text`. |
| `HEALTH_FILE` | bootstrap | `kei-kun-health.json` in the temporary directory (`/tmp` in the image) | Where the bot writes the report `kei-kun healthcheck` reads ([architecture.md](architecture.md#health-check)). An absolute path; anything else is an error. Both must see the same value; in compose they share the environment. A report that can't be written is logged, never fatal. |

## Dashboard

Process configuration (bootstrap): the staff dashboard ([dashboard.md](dashboard.md)) runs only when
`DASHBOARD_BASE_URL` is set. A bad value is an error at start, like the other process variables.

| Variable | Default | Description |
|---|---|---|
| `DASHBOARD_BASE_URL` | unset: dashboard off | The dashboard's public origin: `https://host[:port]`, or `http://` only for `localhost`, `127.0.0.1` or `[::1]`. No path, query, fragment or user info. It decides cookie security and HSTS, and requests naming any other `Host` are refused (`421`), so a reverse proxy in front must pass the public host through. |
| `DASHBOARD_LISTEN` | `127.0.0.1:8080` | `host:port` the server listens on. In a container, the address the proxy reaches (`:8080` on the compose network); `compose.yaml` publishes no port. |
| `DASHBOARD_WEB_DIR` | `/web` | The built single-page app (the image puts it at `/web`). An absolute path. Without an `index.html` there, the API still runs, every page answers `503` and the `dashboard` health row is Degraded. |

The server never reads `X-Forwarded-*` headers: the public side comes from the base URL.

## Staff

| Variable | Setting | Default | Description |
|---|---|---|---|
| `STAFF_ROLE_IDS` | `shared` `staff_roles` | none | Roles whose members count as staff. A zero or repeated ID is an error. |

Staff are the server owner, members with Administrator, and members with a role in `staff_roles`;
nothing else makes a member staff. With no staff roles set, only the owner and Administrators are
staff. Moderator permissions (Manage Server, Ban, Kick or Moderate Members, Manage Messages) don't
count: give moderators a staff role. Every feature uses this one rule (`core.Shared.IsStaff`):
anti-spam never acts on staff, and only staff can use `/status`. While the stored `shared` group is
invalid, `/status` still answers the owner and Administrators.

Features that act on members also have their own `exempt_roles` setting: members with any of those
roles are skipped by that feature the way staff are, but they aren't staff anywhere else (anti-spam:
`ANTISPAM_EXEMPT_ROLE_IDS` below).

## Log channels

Each category posts to its own variable, or to `LOG_CHANNEL_ID` when that is empty. A category with
neither is not logged. See [logging.md](logging.md).

| Variable | Setting | Default | Description |
|---|---|---|---|
| `LOG_CHANNEL_ID` | seeds the four below | none | Fallback for every category below, when seeding. |
| `LOG_CHANNEL_MESSAGES` | `shared` `log_messages` | `LOG_CHANNEL_ID` | Message edits, deletes and bulk deletes. |
| `LOG_CHANNEL_MEMBERS` | `shared` `log_members` | `LOG_CHANNEL_ID` | Joins and leaves. |
| `LOG_CHANNEL_MEMBER_UPDATES` | `shared` `log_member_updates` | `LOG_CHANNEL_ID` | Nickname, role and server avatar changes. |
| `LOG_CHANNEL_MOD` | `shared` `log_mod` | `LOG_CHANNEL_ID` | Bans, unbans, kicks and timeouts from the audit log, and anti-spam alerts. |
| `LOG_IGNORED_CHANNEL_IDS` | `modlog` `ignored_channels` | none | Channels whose message edits and deletes are not logged, and whose messages aren't cached. The log channels themselves are always ignored. |
| `MESSAGE_CACHE_TTL` | `modlog` `message_cache_ttl` | `168h` | How long message content stays in the cache that delete and edit logs read from ([logging.md](logging.md#message-cache)). Must be above `0`. |

## Anti-spam

| Variable | Setting | Default | Valid | Description |
|---|---|---|---|---|
| `ANTISPAM_EXEMPT_ROLE_IDS` | `antispam` `exempt_roles` | none | ID list | Members with any of these roles are never checked by anti-spam, like staff, without being staff. A zero or repeated ID is an error. |

## Anti-spam: honeypot

| Variable | Setting | Default | Valid | Description |
|---|---|---|---|---|
| `HONEYPOT_CHANNEL_ID` | `antispam` `honeypot_channel` | none (off) | ID | The channel nobody should post in; threads and forum posts under it count too. |
| `HONEYPOT_ACTION` | `antispam` `honeypot_action` | `ban` | `ban`, `softban` (any case) | `softban` bans and immediately unbans, which only deletes the author's recent messages. |
| `HONEYPOT_DELETE_MESSAGES` | `antispam` `honeypot_delete_messages` | `1h` | `0` to `168h`; above `0` with `softban` | Message history Discord deletes with the ban. `0` with `softban` is an error: that softban would delete nothing and amount to a kick. |

## Anti-spam: cross-channel duplicates

| Variable | Setting | Default | Valid | Description |
|---|---|---|---|---|
| `DUPLICATE_CHANNELS` | `antispam` `duplicate_channels` | `3` | ≥ 2 | Distinct channels the same content must reach to trigger. |
| `DUPLICATE_WINDOW` | `antispam` `duplicate_window` | `30s` | above `0` | How far back copies count. |
| `DUPLICATE_MIN_TEXT_LENGTH` | `antispam` `duplicate_min_text_length` | `10` | ≥ 1 | Normalised texts shorter than this many characters are ignored. Attachments always count. |
| `DUPLICATE_TIMEOUT` | `antispam` `duplicate_timeout` | `1h` | `1s` to `671h59m` | Length of the timeout: up to a minute under Discord's 28-day maximum, so a clock slightly ahead of Discord's isn't refused. |
| `ANTISPAM_ALERT_ROLE_ID` | `antispam` `alert_role` | none | ID | Role pinged on duplicate-spam alerts, outside shadow mode only. The ping notifies only if the role is mentionable or the bot has Mention Everyone. |

## Tests only

Read by the test suite, never by the bot. `make test-db` sets them.

| Variable | Description |
|---|---|
| `KEIKUN_TEST_DATABASE_URL` | Postgres server for integration tests. Each test gets its own schema there (`internal/testdb`). Unset: database tests skip. |
| `KEIKUN_TEST_DB_REQUIRED` | Non-empty: database tests fail instead of skipping when `KEIKUN_TEST_DATABASE_URL` is unset. CI sets it. |
| `KEIKUN_TEST_PG_IMAGE` | Image `scripts/test-db.sh` runs (default: the version `compose.yaml` pins). |
