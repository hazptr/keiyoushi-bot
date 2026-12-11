-- owner: scheduler

-- +goose Up

-- Persistent scheduler (tempban expiry, timed channel lock). Rescanned on start. Timeouts are
-- not scheduled: Discord ends them itself.
--
-- A row is pending until it runs (done), gives up (failed) or is cancelled; finished_at is set
-- with the end state. A target has at most one pending row per action: a new tempban cancels the
-- pending unban and inserts its own in one transaction, and a permanent ban or a manual unban
-- cancels it. The runner claims due rows with FOR UPDATE SKIP LOCKED inside a transaction and
-- marks them done or failed in the same one, so a cancel either lands before the claim or finds
-- the row finished.
CREATE TABLE scheduled_actions (
    id          BIGSERIAL PRIMARY KEY,
    guild_id    BIGINT      NOT NULL,
    case_id     BIGINT      REFERENCES cases (id) ON DELETE SET NULL,
    action      TEXT        NOT NULL CHECK (action IN ('unban', 'unlock')),
    -- the member for unban, the channel for unlock
    target_id   BIGINT      NOT NULL,
    payload     JSONB       NOT NULL DEFAULT '{}'::jsonb,
    run_at      TIMESTAMPTZ NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    state       TEXT        NOT NULL DEFAULT 'pending'
                            CHECK (state IN ('pending', 'done', 'failed', 'cancelled')),
    finished_at TIMESTAMPTZ,
    attempts    INTEGER     NOT NULL DEFAULT 0,
    last_error  TEXT,
    CHECK ((state = 'pending') = (finished_at IS NULL))
);
CREATE UNIQUE INDEX scheduled_actions_pending_idx ON scheduled_actions (guild_id, target_id, action)
    WHERE state = 'pending';
CREATE INDEX scheduled_actions_due_idx ON scheduled_actions (run_at) WHERE state = 'pending';

-- +goose Down
DROP TABLE scheduled_actions;
