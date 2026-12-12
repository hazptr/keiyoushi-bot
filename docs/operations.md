# Operations

Running a deployed kei-kun with Docker Compose. Deploying it: [setup.md](setup.md).

## Running

```sh
docker compose up -d --build     # start, or apply a new version or .env
docker compose logs -f kei-kun   # follow the log
docker compose restart kei-kun   # apply a settings change
```

Process configuration (`.env`) is read at every start; settings are read from the database at start
([configuration.md](configuration.md)).

## Health

`docker compose ps` shows the container's health (compose's `start_interval` needs Docker Engine 25
or newer):

| State | Meaning |
|---|---|
| `starting` | waiting for Postgres, connecting to the gateway |
| `healthy` | gateway ready, no module down |
| `unhealthy` | gateway lost, a module down, or the process hung |

`docker inspect --format '{{json .State.Health}}' <container>` shows the probe's last results
([architecture.md](architecture.md#health-check)).

An auto-restarter (such as autoheal) on this health check is not recommended: a Discord outage makes
the bot unhealthy, a restart doesn't fix it, and every restart re-registers the slash commands.

## Status

`/status` in Discord, for staff only, as an ephemeral reply: the version, uptime, gateway latency and
one field per module with its state (`OK`, `Degraded`, `Down`), any detail, and `Label: value` lines
such as `Shadow mode: on`, `Cached messages: ~12`, `Handled: 40 · Errors: 2`. Members who aren't
staff get `Not staff.`

## Shutdown

`docker compose down` (or `stop`) stops the bot cleanly: it disconnects from the gateway, lets the
modules finish their current work (up to 10 s), sends the queued log posts and exits, within
compose's 25-second grace period.

## Backups

The data lives in the `pgdata` volume. Backups use `pg_dump`; a copy of a running database's files is
not consistent.

A nightly dump kept for 14 days, as a crontab entry on the host (with a `backups/` directory next to
`compose.yaml`). The dump is written to `keikun.tmp` first, so a failed dump never becomes a dated
file; the next night's dump overwrites `keikun.tmp`:

```sh
0 4 * * * cd /path/to/kei-kun && docker compose exec -T postgres pg_dump -U keikun -Fc keikun > backups/keikun.tmp && mv backups/keikun.tmp backups/keikun-$(date +\%F).dump && find backups -name 'keikun-*.dump' -mtime +14 -delete
```

Keep a copy of `backups/` off the machine.

## Restore

A restore replaces the whole database: `--create` with `--clean` drops `keikun` and recreates it from
the dump (connected to the `postgres` database meanwhile), so no table the dump doesn't know
survives. The dump includes goose's version table, so the bot migrates an older dump forward on start.

```sh
docker compose stop kei-kun
docker compose exec -T postgres pg_restore -U keikun -d postgres --clean --if-exists --create --exit-on-error < backups/keikun-YYYY-MM-DD.dump
docker compose start kei-kun
```

Restoring into the existing database with `--clean` alone doesn't work: tables newer than the dump
are in its way. The restore fails on them, or (without `--single-transaction`) leaves them behind
with goose's version table set back to the dump's, and the next start fails re-creating them.

To test a dump, restore it into a scratch database next to the live one:

```sh
docker compose exec -T postgres createdb -U keikun restore_check
docker compose exec -T postgres pg_restore -U keikun -d restore_check --exit-on-error < backups/keikun-YYYY-MM-DD.dump
docker compose exec -T postgres psql -U keikun -d restore_check -c 'SELECT count(*) FROM cases'
docker compose exec -T postgres dropdb -U keikun restore_check
```

## Postgres version

The Postgres image is pinned to an exact version in three places that change together:
`compose.yaml`, `.github/workflows/ci.yml` and `scripts/test-db.sh`.

| Change | Steps |
|---|---|
| Minor version (`17.x`) | new tag |
| Debian suite in the tag (`-trixie`) | new tag, then `REINDEX DATABASE keikun`: a new glibc can change collation rules, which text indexes depend on |
| Major version | dump, stop the stack, remove the `pgdata` volume, start the new version, restore the dump ([Restore](#restore)) |
