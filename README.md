# kei-kun

A self-hosted Discord bot for moderation, logging and anti-spam, built feature by feature. Each
deployment serves one server (`GUILD_ID`); everything about that server is configuration.

This slice has:

- **Anti-spam** ([docs/antispam.md](docs/antispam.md)). Honeypot channel: a message there from anyone but staff and exempt roles gets the author banned with 1 h of their
  messages deleted (or softbanned). Each hit is recorded and posted to the mod log with its content.
  Cross-channel duplicates: the same normalised text or the same attachment posted in 3 or more channels
  within 30 s gets the author timed out, every copy deleted and the mods alerted.
- **Logging** ([docs/logging.md](docs/logging.md)). Message edits, deletes and bulk deletes (from its own Postgres message cache, kept 7 days),
  joins and leaves, nickname, role and server avatar changes, and bans, unbans, kicks and timeouts read
  from the audit log, which shows the moderator and reason.
- **Shadow mode** (anti-spam's `shadow` setting, on by default). Anti-spam posts `[shadow] would ...` alerts and takes
  no action. Run it this way first to see what it would do.
- `/status` shows the uptime, gateway latency and a line per module (anti-spam's mode, the cached
  message count, queued log posts and failed messages, events handled and failed), only to the member who runs
  it. Only staff can use it (the server owner, Administrators and `STAFF_ROLE_IDS`); others get a
  refusal.

Mod commands, tags, auto responses, sticky messages and levels come in later slices. Their tables are
already in the schema.

## Discord application

1. At <https://discord.com/developers/applications>, create the application under the developer
   team, so that it doesn't belong to one person.
2. **Bot** tab: reset the token and copy it into `.env` as `DISCORD_TOKEN`. Turn off *Public Bot*.
   Under *Privileged Gateway Intents*, enable:
   - **Server Members Intent**: join/leave logs, and the member cache used to diff nicknames and roles
   - **Message Content Intent**: message cache, honeypot content, duplicate detection
   - Presence Intent is not needed.
3. **Installation** or **OAuth2 → URL Generator**: scopes `bot` and `applications.commands`, with these bot
   permissions:
   - View Channels, Send Messages, Embed Links, Attach Files, Read Message History: log posts and bulk-delete transcripts
   - Manage Messages: delete duplicate-spam copies and repeated honeypot messages
   - Ban Members: honeypot ban and softban
   - Moderate Members: duplicate-spam timeouts
   - View Audit Log: moderator and reason for bans, kicks and timeouts

   Permission integer: `1099511753860`. Open the URL and add the bot to the server.
4. In *Server Settings → Roles*, put the bot's role above every role it may need to act on. Discord won't
   let it ban or time out anyone whose highest role is at or above its own.
5. Make sure the bot can see the honeypot channel and the channels it should watch, and can post in the
   log channels.
6. If you set `ANTISPAM_ALERT_ROLE_ID`, make that role mentionable (*Allow anyone to @mention this role*)
   or give the bot Mention Everyone; otherwise duplicate-spam alerts arrive without the ping.

## Configuration

Copy `.env.example` to `.env` and fill it in. You need at least `DISCORD_TOKEN`, `GUILD_ID` and
`POSTGRES_PASSWORD`, plus the log channels and `HONEYPOT_CHANNEL_ID` for the features to do anything.
The server owner and members with Administrator are staff; add your moderator roles to
`STAFF_ROLE_IDS`. To get IDs, turn on Developer Mode in Discord and right-click → Copy ID. Every variable, its default and its limits: [docs/configuration.md](docs/configuration.md).

The settings (staff roles, log channels, anti-spam and logging) live in the database. Their variables
in `.env` only seed it on the first start; after that the stored values win, a variable that differs is
ignored with a warning in the log, and settings are changed on the dashboard or with
`docker compose exec kei-kun /kei-kun settings set <group> <key> <value>` (then restart; `settings show`
lists them, [docs/configuration.md](docs/configuration.md#settings-cli)). Get them right in `.env` before
the first start.

## Running

```sh
docker compose up -d --build
docker compose logs -f kei-kun
```

On start the bot waits for Postgres, applies the embedded migrations (goose), starts its modules,
registers the slash commands as guild commands for `GUILD_ID` and connects to the gateway. `docker
compose down` stops it cleanly: it disconnects, lets the modules finish what they are doing (up to 10 s),
sends the queued log posts and exits, within compose's 25-second grace period.

`docker compose ps` shows the bot's health (compose's `start_interval` needs Docker Engine 25 or newer): `starting` while it waits for Postgres and connects,
`healthy` once the gateway is ready, `unhealthy` if it loses the gateway, a module is down or the
process hangs. `docker inspect --format '{{json .State.Health}}' <container>` shows the probe's last
answers ([docs/architecture.md](docs/architecture.md#health-check)). Don't hang an auto-restarter
(such as autoheal) on it: a Discord outage makes the bot unhealthy, a restart doesn't fix it, and every
restart re-registers the slash commands.

Going live: turn anti-spam's shadow mode off on the dashboard's Anti-spam page, or with
`docker compose exec kei-kun /kei-kun settings set antispam shadow false` and `docker compose restart kei-kun`.
(`SHADOW_MODE=false` in `.env` only applies to a first start.)

## Backups

The data lives in the `pgdata` volume. Back it up with `pg_dump`, not by copying the volume: a copy of
a running database's files isn't consistent. A nightly dump kept for 14 days, from the host's crontab
(make a `backups/` directory next to `compose.yaml`; the dump goes to `keikun.tmp` first, so a failed
one never becomes a dated file, and the next night overwrites it):

```sh
0 4 * * * cd /path/to/kei-kun && docker compose exec -T postgres pg_dump -U keikun -Fc keikun > backups/keikun.tmp && mv backups/keikun.tmp backups/keikun-$(date +\%F).dump && find backups -name 'keikun-*.dump' -mtime +14 -delete
```

Copy `backups/` somewhere off the machine too.

To restore a dump, replace the whole database: `--create` with `--clean` drops `keikun` and recreates
it from the dump (connecting to the `postgres` database meanwhile), so no table the dump doesn't know
survives. The dump includes goose's version table, so the bot migrates an older dump forward on start.

```sh
docker compose stop kei-kun
docker compose exec -T postgres pg_restore -U keikun -d postgres --clean --if-exists --create --exit-on-error < backups/keikun-YYYY-MM-DD.dump
docker compose start kei-kun
```

Don't restore into the existing database with `--clean` alone: tables newer than the dump are in its
way. The restore fails on them, or (without `--single-transaction`) leaves them behind with goose's
version table set back to the dump's, and the next start fails re-creating them.

Try a restore before relying on the dumps, into a scratch database next to the live one:

```sh
docker compose exec -T postgres createdb -U keikun restore_check
docker compose exec -T postgres pg_restore -U keikun -d restore_check --exit-on-error < backups/keikun-YYYY-MM-DD.dump
docker compose exec -T postgres psql -U keikun -d restore_check -c 'SELECT count(*) FROM cases'
docker compose exec -T postgres dropdb -U keikun restore_check
```

The Postgres image is pinned to an exact version in three places that move together: `compose.yaml`,
`.github/workflows/ci.yml` and `scripts/test-db.sh`. A newer minor version (17.x) is just a new tag. A
new Debian suite in the tag (`-trixie`) can bring a new glibc with changed collation rules: run
`REINDEX DATABASE keikun` after switching (text indexes such as the tag names' depend on them). A new
major version can't read the old data directory: dump, stop the stack, remove the `pgdata` volume,
start the new version and restore the dump into it as above.

## Documentation

- [docs/architecture.md](docs/architecture.md): process, packages, event flow, database, adding a feature
- [docs/configuration.md](docs/configuration.md): every environment variable, which only seed the settings, and the settings CLI
- [docs/antispam.md](docs/antispam.md) and [docs/logging.md](docs/logging.md): what slice 1 does, exactly
- [docs/development.md](docs/development.md): setup, make targets, testing, hooks, commits
- [docs/code-standard.md](docs/code-standard.md): the code standard every change meets
- [docs/adr/](docs/adr/README.md): architecture decisions

## Development

```sh
make hooks     # once: pre-commit format and lint
make generate  # after editing a queries.sql or a migration
make lint      # format check, go vet, golangci-lint
make test-db   # all tests, with a throwaway Postgres container
make docker
```

Details in [docs/development.md](docs/development.md).
