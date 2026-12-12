-- name: CreateCase :one
-- Numbering and insert are one statement, so a rejected case uses up no number.
WITH next AS (
    INSERT INTO case_counters (guild_id, last_number) VALUES (sqlc.arg(guild_id), 1)
    ON CONFLICT (guild_id) DO UPDATE SET last_number = case_counters.last_number + 1
    RETURNING last_number
)
INSERT INTO cases (guild_id, number, action, target_id, moderator_id, reason, source, expires_at, extra)
SELECT sqlc.arg(guild_id), next.last_number, sqlc.arg(action)::text, sqlc.arg(target_id)::bigint,
       sqlc.arg(moderator_id)::bigint, sqlc.narg(reason)::text, sqlc.arg(source)::text,
       sqlc.narg(expires_at)::timestamptz, sqlc.arg(extra)::jsonb
FROM next
RETURNING id, number;

-- name: SetLogMessage :exec
UPDATE cases SET log_channel_id = sqlc.arg(log_channel_id)::bigint, log_message_id = sqlc.arg(log_message_id)::bigint
WHERE id = sqlc.arg(id);
