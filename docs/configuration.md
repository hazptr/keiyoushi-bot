# Configuration

The bot reads its configuration from environment variables once, at start (`cmd/kei-kun/config.go`).
With compose, they come from `.env` (copy `.env.example`). A change takes effect on the next start
(`docker compose up -d`).

## Value formats

- Every value is trimmed of surrounding whitespace. An empty value is the same as an unset one and
  takes the default.
- **IDs** are Discord snowflakes (Developer Mode, right-click → Copy ID). A value that isn't a number is a
  start-up error.
- **ID lists** are separated by commas, spaces or both: `1, 2 3`.
- **Booleans** accept what Go's `strconv.ParseBool` accepts: `1 t T TRUE true True` and `0 f F FALSE false False`.
- **Durations** use Go's syntax: `30s`, `90m`, `1h30m`, `168h`. There is no `d` unit; a week is `168h`.

Every invalid value is reported at once and the bot exits with status 1 before connecting to anything.

`cmd/kei-kun/config.go` reads the variables. The bootstrap values (token, guild, database, process
logging, health file) are checked there; the rest are settings groups, each checked by its owner: the shared group
(staff roles and log channels, `core.Shared`), anti-spam's (`antispam.Settings`) and logging's
(`modlog.Settings`). Their messages still name the variables below.

## Required

| Variable | Description |
|---|---|
| `DISCORD_TOKEN` | Bot token (Developer Portal → Bot → Reset Token). |
| `GUILD_ID` | The server the bot serves. Slash commands are registered as guild commands here; events from any other guild are ignored. `0` is an error. |
| `DATABASE_URL` | Postgres connection URL, e.g. `postgres://keikun@postgres:5432/keikun?sslmode=disable`. Settings it leaves out come from libpq's variables: the password from `PGPASSWORD` (or a password in the URL, percent-encoded). `compose.yaml` sets both, so set them yourself only when running the binary outside compose. |
| `POSTGRES_PASSWORD` | Read by `compose.yaml` only: the Postgres container's password, passed to the bot as `PGPASSWORD`. Any characters (single-quote it in `.env` if it contains `$`). |

## Mode and process

| Variable | Default | Description |
|---|---|---|
| `SHADOW_MODE` | `true` | Anti-spam reports what it would do and does nothing. Unset means on, so a fresh deployment never starts banning by accident. Event logging is unaffected. See [antispam.md](antispam.md#shadow-mode). |
| `LOG_LEVEL` | `info` | Process log level: `debug`, `info`, `warn`, `error` (case-insensitive; slog offsets such as `info+2` also work). |
| `LOG_FORMAT` | `json` | Process log format on stdout: `json` or `text`. |
| `HEALTH_FILE` | `kei-kun-health.json` in the temporary directory (`/tmp` in the image) | Where the bot writes the report `kei-kun healthcheck` reads ([architecture.md](architecture.md#health-check)). An absolute path; anything else is an error. Both must see the same value; in compose they share the environment. A report that can't be written is logged, never fatal. |

## Staff

| Variable | Default | Description |
|---|---|---|
| `STAFF_ROLE_IDS` | none | Roles whose members count as staff. Members with Administrator, Manage Server, Ban Members, Kick Members, Moderate Members or Manage Messages server-wide count as staff without one; those permissions granted only in some channels (overwrites) don't, so list such helper roles here. Anti-spam never acts on staff. A zero or repeated ID is an error. |

## Log channels

Each category posts to its own variable, or to `LOG_CHANNEL_ID` when that is empty. A category with
neither is not logged. See [logging.md](logging.md).

| Variable | Default | Description |
|---|---|---|
| `LOG_CHANNEL_ID` | none | Fallback for every category below. |
| `LOG_CHANNEL_MESSAGES` | `LOG_CHANNEL_ID` | Message edits, deletes and bulk deletes. |
| `LOG_CHANNEL_MEMBERS` | `LOG_CHANNEL_ID` | Joins and leaves. |
| `LOG_CHANNEL_MEMBER_UPDATES` | `LOG_CHANNEL_ID` | Nickname, role and server avatar changes. |
| `LOG_CHANNEL_MOD` | `LOG_CHANNEL_ID` | Bans, unbans, kicks and timeouts from the audit log, and anti-spam alerts. |
| `LOG_IGNORED_CHANNEL_IDS` | none | Channels whose message edits and deletes are not logged, and whose messages aren't cached. The log channels themselves are always ignored. |
| `MESSAGE_CACHE_TTL` | `168h` | How long message content stays in the cache that delete and edit logs read from ([logging.md](logging.md#message-cache)). Must be above `0`. |

## Anti-spam: honeypot

| Variable | Default | Valid | Description |
|---|---|---|---|
| `HONEYPOT_CHANNEL_ID` | none (off) | ID | The channel nobody should post in; threads and forum posts under it count too. |
| `HONEYPOT_ACTION` | `ban` | `ban`, `softban` (any case) | `softban` bans and immediately unbans, which only deletes the author's recent messages. |
| `HONEYPOT_DELETE_MESSAGES` | `1h` | `0` to `168h`; above `0` with `softban` | Message history Discord deletes with the ban. `0` with `softban` is an error: that softban would delete nothing and amount to a kick. |

## Anti-spam: cross-channel duplicates

| Variable | Default | Valid | Description |
|---|---|---|---|
| `DUPLICATE_CHANNELS` | `3` | ≥ 2 | Distinct channels the same content must reach to trigger. |
| `DUPLICATE_WINDOW` | `30s` | above `0` | How far back copies count. |
| `DUPLICATE_MIN_TEXT_LENGTH` | `10` | ≥ 1 | Normalised texts shorter than this many characters are ignored. Attachments always count. |
| `DUPLICATE_TIMEOUT` | `1h` | `1s` to `671h59m` | Length of the timeout: up to a minute under Discord's 28-day maximum, so a clock slightly ahead of Discord's isn't refused. |
| `ANTISPAM_ALERT_ROLE_ID` | none | ID | Role pinged on duplicate-spam alerts, outside shadow mode only. The ping notifies only if the role is mentionable or the bot has Mention Everyone. |

## Tests only

Read by the test suite, never by the bot. `make test-db` sets them.

| Variable | Description |
|---|---|
| `KEIKUN_TEST_DATABASE_URL` | Postgres server for integration tests. Each test gets its own schema there (`internal/testdb`). Unset: database tests skip. |
| `KEIKUN_TEST_DB_REQUIRED` | Non-empty: database tests fail instead of skipping when `KEIKUN_TEST_DATABASE_URL` is unset. CI sets it. |
| `KEIKUN_TEST_PG_IMAGE` | Image `scripts/test-db.sh` runs (default: the version `compose.yaml` pins). |
