# kei-kun

Discord bot for the keiyoushi server. It replaces Honeypot, Carl-bot (a slim set) and Amari, slice by slice.

This slice has:

- **Anti-spam** ([docs/antispam.md](docs/antispam.md)). Honeypot channel: a non-staff message there gets the author banned with 1 h of their
  messages deleted (or softbanned). Each hit is recorded and posted to the mod log with its content.
  Cross-channel duplicates: the same normalised text or the same attachment posted in 3 or more channels
  within 30 s gets the author timed out, every copy deleted and the mods alerted.
- **Logging** ([docs/logging.md](docs/logging.md)). Message edits, deletes and bulk deletes (from its own Postgres message cache, kept 7 days),
  joins and leaves, nickname, role and server avatar changes, and bans, unbans, kicks and timeouts read
  from the audit log, which shows the moderator and reason.
- **Shadow mode** (`SHADOW_MODE=true`, the default). Anti-spam posts `[shadow] would ...` alerts and takes
  no action. Run it this way next to the old bots first.
- `/status` shows the uptime, gateway latency and a line per module (anti-spam's mode, the cached
  message count, queued log posts and failed messages, events handled and failed), only to the member who runs
  it. By default only members with Manage Messages can use it; *Server Settings → Integrations* can
  change who may.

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
`POSTGRES_PASSWORD` (letters and digits only), plus the log channels, `STAFF_ROLE_IDS` and
`HONEYPOT_CHANNEL_ID` for the features to do anything. To get IDs, turn on Developer Mode in Discord and
right-click → Copy ID. Every variable, its default and its limits: [docs/configuration.md](docs/configuration.md).

## Running

```sh
docker compose up -d --build
docker compose logs -f kei-kun
```

On start the bot waits for Postgres, applies the embedded migrations (goose), starts its modules,
registers the slash commands as guild commands for `GUILD_ID` and connects to the gateway. `docker
compose down` stops it cleanly: it disconnects, lets the modules finish what they are doing (up to 10 s),
sends the queued log posts and exits, within compose's 25-second grace period.

Going live: set `SHADOW_MODE=false` in `.env`, then run `docker compose up -d`.

## Backups

The data lives in the `pgdata` volume. For a nightly dump, add this to the host's crontab (run from the
repo directory):

```sh
0 4 * * * cd /path/to/kei-kun && docker compose exec -T postgres pg_dump -U keikun -Fc keikun > backups/keikun-$(date +\%F).dump
```

To restore: `docker compose exec -T postgres pg_restore -U keikun -d keikun --clean < backups/keikun-YYYY-MM-DD.dump`.

## Documentation

- [docs/architecture.md](docs/architecture.md): process, packages, event flow, database, adding a feature
- [docs/configuration.md](docs/configuration.md): every environment variable
- [docs/antispam.md](docs/antispam.md) and [docs/logging.md](docs/logging.md): what slice 1 does, exactly
- [docs/development.md](docs/development.md): setup, make targets, testing, hooks, commits
- [docs/code-standard.md](docs/code-standard.md): the code standard every change meets
- [docs/adr/](docs/adr/README.md): architecture decisions

## Development

```sh
make hooks     # once: pre-commit format and lint
make lint      # format check, go vet, golangci-lint
make test-db   # all tests, with a throwaway Postgres container
make docker
```

Details in [docs/development.md](docs/development.md).
