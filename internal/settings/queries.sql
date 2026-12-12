-- name: GetSettings :one
SELECT value, version, updated_at, updated_by FROM guild_settings
WHERE guild_id = sqlc.arg(guild_id) AND grp = sqlc.arg(grp);

-- name: LockSettings :one
-- The row a write patches, locked until the transaction ends.
SELECT value, version, updated_at, updated_by FROM guild_settings
WHERE guild_id = sqlc.arg(guild_id) AND grp = sqlc.arg(grp)
FOR UPDATE;

-- name: SeedSettings :one
-- Version 1 of a group, unless another process seeded it first (no row).
INSERT INTO guild_settings (guild_id, grp, value, version)
VALUES (sqlc.arg(guild_id), sqlc.arg(grp), sqlc.arg(value)::jsonb, 1)
ON CONFLICT (guild_id, grp) DO NOTHING
RETURNING value, version, updated_at, updated_by;

-- name: UpdateSettings :one
-- The next version, only on top of base_version (no row otherwise).
UPDATE guild_settings
SET value = sqlc.arg(value)::jsonb, version = version + 1, updated_at = now(), updated_by = sqlc.narg(updated_by)::bigint
WHERE guild_id = sqlc.arg(guild_id) AND grp = sqlc.arg(grp) AND version = sqlc.arg(base_version)
RETURNING value, version, updated_at, updated_by;

-- name: InsertAudit :exec
INSERT INTO guild_settings_audit (guild_id, grp, version, value, actor_id, via, at)
VALUES (sqlc.arg(guild_id), sqlc.arg(grp), sqlc.arg(version), sqlc.arg(value)::jsonb, sqlc.narg(actor_id)::bigint,
        sqlc.arg(via)::text, sqlc.arg(at)::timestamptz);

-- name: ListAudit :many
-- A group's versions, newest first, each with the document it replaced (NULL for the seed);
-- only those below before_version when that is set.
SELECT version, value, before, actor_id, via, at FROM (
    SELECT version, value, (lag(value) OVER (ORDER BY version))::jsonb AS before, actor_id, via, at
    FROM guild_settings_audit
    WHERE guild_id = sqlc.arg(guild_id) AND grp = sqlc.arg(grp)
) history
WHERE sqlc.narg(before_version)::bigint IS NULL OR version < sqlc.narg(before_version)::bigint
ORDER BY version DESC
LIMIT sqlc.arg(max_rows);
