-- name: CreateCase :one
-- Numbering and insert are one statement, so a rejected case uses up no number. The counter
-- row's lock serialises concurrent cases of one guild until their transactions end.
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
RETURNING *;

-- name: GetCase :one
SELECT * FROM cases WHERE guild_id = sqlc.arg(guild_id) AND number = sqlc.arg(number);

-- name: GetCaseByID :one
SELECT * FROM cases WHERE id = sqlc.arg(id);

-- name: ListTargetCases :many
-- A page of a member's cases, newest first.
SELECT * FROM cases
WHERE guild_id = sqlc.arg(guild_id) AND target_id = sqlc.arg(target_id)
ORDER BY number DESC
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: CountTargetCases :one
SELECT count(*)::bigint FROM cases WHERE guild_id = sqlc.arg(guild_id) AND target_id = sqlc.arg(target_id);

-- name: UpdateCaseReason :one
UPDATE cases
SET reason = sqlc.narg(reason)::text, reason_edited_by = sqlc.arg(edited_by)::bigint,
    reason_edited_at = sqlc.arg(edited_at)::timestamptz
WHERE guild_id = sqlc.arg(guild_id) AND number = sqlc.arg(number)
RETURNING *;

-- name: SetLogMessage :one
-- Returns the case as it is now, which a reason edit may have changed since the post was built.
UPDATE cases
SET log_channel_id = sqlc.arg(log_channel_id)::bigint, log_message_id = sqlc.arg(log_message_id)::bigint,
    log_extra = sqlc.arg(log_extra)::jsonb
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ClearLogMessage :execrows
-- Forgets a post that is gone from Discord, unless the case has since recorded another.
UPDATE cases SET log_channel_id = NULL, log_message_id = NULL, log_extra = '[]'::jsonb
WHERE id = sqlc.arg(id) AND log_message_id = sqlc.arg(log_message_id)::bigint;
