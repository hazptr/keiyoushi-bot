-- owner: cases

-- +goose Up

-- Moderation cases, numbered per guild.
CREATE TABLE case_counters (
    guild_id    BIGINT PRIMARY KEY,
    last_number INTEGER NOT NULL
);

CREATE TABLE cases (
    id             BIGSERIAL PRIMARY KEY,
    guild_id       BIGINT      NOT NULL,
    number         INTEGER     NOT NULL,
    action         TEXT        NOT NULL CHECK (action IN (
                       'warn', 'note', 'timeout', 'untimeout', 'kick', 'ban', 'tempban',
                       'unban', 'softban')),
    target_id      BIGINT      NOT NULL,
    moderator_id   BIGINT      NOT NULL,
    reason         TEXT,
    -- bot: a slash command; audit: picked up from the audit log; antispam: honeypot/duplicates
    source         TEXT        NOT NULL DEFAULT 'bot' CHECK (source IN ('bot', 'audit', 'antispam')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at     TIMESTAMPTZ,
    log_channel_id BIGINT,
    log_message_id BIGINT,
    -- false once the action was undone (unban, untimeout) or expired
    active         BOOLEAN     NOT NULL DEFAULT true,
    -- The audit log entry an 'audit' case was opened from; only those cases carry one. An action
    -- the bot takes itself is opened by the module that took it, and its audit entry is skipped.
    audit_entry_id BIGINT,
    extra          JSONB       NOT NULL DEFAULT '{}'::jsonb,
    UNIQUE (guild_id, number),
    CHECK ((source = 'audit') = (audit_entry_id IS NOT NULL))
);
CREATE INDEX cases_target_idx ON cases (guild_id, target_id, created_at DESC);
-- A replayed audit entry opens no second case.
CREATE UNIQUE INDEX cases_audit_entry_idx ON cases (audit_entry_id) WHERE audit_entry_id IS NOT NULL;

-- +goose Down
DROP TABLE cases;
DROP TABLE case_counters;
