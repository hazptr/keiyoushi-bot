-- owner: antispam

-- +goose Up

-- Honeypot channel hits.
CREATE TABLE honeypot_hits (
    id          BIGSERIAL PRIMARY KEY,
    guild_id    BIGINT      NOT NULL,
    user_id     BIGINT      NOT NULL,
    user_tag    TEXT        NOT NULL DEFAULT '',
    channel_id  BIGINT      NOT NULL,
    message_id  BIGINT      NOT NULL,
    content     TEXT        NOT NULL DEFAULT '',
    attachments JSONB       NOT NULL DEFAULT '[]'::jsonb,
    action      TEXT        NOT NULL CHECK (action IN ('ban', 'softban')),
    shadow      BOOLEAN     NOT NULL DEFAULT false,
    error       TEXT,
    case_id     BIGINT      REFERENCES cases (id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX honeypot_hits_user_idx ON honeypot_hits (guild_id, user_id);

-- +goose Down
DROP TABLE honeypot_hits;
