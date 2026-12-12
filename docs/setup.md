# Setup

Deploying kei-kun for one server: the Discord application, the configuration and the first start.
Running it afterwards (health, shutdown, backups, upgrades) is in [operations.md](operations.md).

## Discord application

1. In the [Discord Developer Portal](https://discord.com/developers/applications), create an
   application. Creating it under a developer team keeps it from depending on a single account.
2. **Bot** tab: reset the token and store it as `DISCORD_TOKEN` in `.env`. Turn off *Public Bot*.
3. Under *Privileged Gateway Intents*, enable:

   | Intent | Used for |
   |---|---|
   | Server Members Intent | join and leave logs; the member cache that nickname and role changes are compared against |
   | Message Content Intent | the message cache, honeypot content, duplicate detection |

   Presence Intent is not used.

## Permissions

Invite the bot from **Installation** or **OAuth2 → URL Generator** with the scopes `bot` and
`applications.commands` and these bot permissions:

| Permission | Used for |
|---|---|
| View Channels, Send Messages, Embed Links, Attach Files, Read Message History | log posts and bulk-delete transcripts |
| Manage Messages | deleting duplicate-spam copies and repeated honeypot messages |
| Ban Members | honeypot ban and softban |
| Moderate Members | duplicate-spam timeouts |
| View Audit Log | moderator and reason of bans, kicks and timeouts |

Permission integer: `1099511753860`.

The bot also needs to see the honeypot channel and every channel it watches, and to post in the log
channels; channel overrides that deny these take precedence.

## Role order

Discord doesn't let a bot ban or time out a member whose highest role is at or above the bot's own.
In *Server Settings → Roles*, place the bot's role above every role it may act on.

`ANTISPAM_ALERT_ROLE_ID` only notifies when the role is mentionable (*Allow anyone to @mention this
role*) or the bot has Mention Everyone; otherwise duplicate-spam alerts are posted without the ping.

## Configuration

Copy `.env.example` to `.env`. Required: `DISCORD_TOKEN`, `GUILD_ID` and `POSTGRES_PASSWORD`. The
features need their channels: the log channels (`LOG_CHANNEL_ID` or the per-category variables) and
`HONEYPOT_CHANNEL_ID`. IDs are copied in Discord with Developer Mode on (right-click → Copy ID).

Staff are the server owner, members with Administrator and the roles in `STAFF_ROLE_IDS`. Staff can
use `/status` and are never acted on by anti-spam.

Every variable, its default and its limits: [configuration.md](configuration.md).

## First start and seeding

```sh
docker compose up -d --build
docker compose logs -f kei-kun
```

On start the bot waits for Postgres, applies the embedded migrations, starts its modules, registers
the slash commands as guild commands for `GUILD_ID` and connects to the gateway.

The settings (staff roles, log channels, anti-spam and logging) live in the database. Their variables
in `.env` seed it on the first start only. After that, editing a seeded variable in `.env` has no
effect: the stored values apply, a variable that differs is ignored with a warning in the log, and settings are changed with the settings CLI ([configuration.md](configuration.md#settings-cli)):

```sh
docker compose exec kei-kun /kei-kun settings show
docker compose exec kei-kun /kei-kun settings set <group> <key> <value>
docker compose restart kei-kun
```

## Going live

Anti-spam starts in shadow mode (`SHADOW_MODE`, default `true`): it detects, records and posts
alerts titled `… skipped (shadow mode)`, and takes no action on Discord
([antispam.md](antispam.md#shadow-mode)). To have it act, turn shadow mode off:

```sh
docker compose exec kei-kun /kei-kun settings set antispam shadow false
docker compose restart kei-kun
```

`SHADOW_MODE=false` in `.env` only applies to a first start.
