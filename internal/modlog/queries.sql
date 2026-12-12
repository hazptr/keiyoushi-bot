-- name: UpsertMessage :exec
INSERT INTO message_cache (message_id, guild_id, channel_id, author_id, author_tag, author_bot,
                           content, attachments, created_at, edited_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (message_id) DO UPDATE SET
    content = EXCLUDED.content,
    attachments = EXCLUDED.attachments,
    edited_at = EXCLUDED.edited_at,
    author_tag = EXCLUDED.author_tag;

-- name: CachedMessage :one
SELECT message_id, guild_id, channel_id, author_id, author_tag, author_bot, content, attachments, created_at, edited_at
FROM message_cache
WHERE message_id = $1;

-- name: TakeMessage :one
DELETE FROM message_cache
WHERE message_id = $1
RETURNING message_id, guild_id, channel_id, author_id, author_tag, author_bot, content, attachments, created_at, edited_at;

-- name: TakeMessages :many
WITH gone AS (
    DELETE FROM message_cache
    WHERE message_id = ANY(sqlc.arg(ids)::bigint[])
    RETURNING message_id, guild_id, channel_id, author_id, author_tag, author_bot, content, attachments, created_at, edited_at
)
SELECT message_id, guild_id, channel_id, author_id, author_tag, author_bot, content, attachments, created_at, edited_at
FROM gone
ORDER BY message_id;

-- name: PurgeMessages :execrows
DELETE FROM message_cache WHERE created_at < sqlc.arg(cutoff);

-- name: EstimateMessages :one
-- The planner's row estimate; -1 until the table was first analysed.
SELECT reltuples FROM pg_catalog.pg_class WHERE oid = to_regclass('message_cache');
