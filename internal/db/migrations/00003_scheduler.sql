-- owner: scheduler

-- +goose Up

-- Persistent scheduler (tempban expiry, ...). Rescanned on start.
CREATE TABLE scheduled_actions (
    id         BIGSERIAL PRIMARY KEY,
    guild_id   BIGINT      NOT NULL,
    case_id    BIGINT      REFERENCES cases (id) ON DELETE SET NULL,
    action     TEXT        NOT NULL CHECK (action IN ('unban', 'untimeout', 'remove_role', 'unlock')),
    target_id  BIGINT      NOT NULL,
    payload    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    run_at     TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at    TIMESTAMPTZ,
    cancelled  BOOLEAN     NOT NULL DEFAULT false,
    attempts   INTEGER     NOT NULL DEFAULT 0,
    last_error TEXT
);
CREATE INDEX scheduled_actions_pending_idx ON scheduled_actions (run_at)
    WHERE done_at IS NULL AND NOT cancelled;

-- +goose Down
DROP TABLE scheduled_actions;
