-- name: RecordHoneypotHit :exec
INSERT INTO honeypot_hits (guild_id, user_id, user_tag, channel_id, message_id, content, attachments,
                           action, shadow, error, case_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);
