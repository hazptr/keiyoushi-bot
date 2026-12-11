-- owner: sticky

-- +goose Up

-- Sticky messages, one per channel. The messages since the last repost are counted in memory,
-- not here: a row update per message would cost more than a recount after a restart.
CREATE TABLE stickies (
    guild_id        BIGINT      NOT NULL,
    channel_id      BIGINT      PRIMARY KEY,
    content         TEXT,
    embed           JSONB,
    quiet_seconds   INTEGER     NOT NULL DEFAULT 30,
    every_messages  INTEGER     NOT NULL DEFAULT 10,
    last_message_id BIGINT,
    enabled         BOOLEAN     NOT NULL DEFAULT true,
    created_by      BIGINT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (content IS NOT NULL OR embed IS NOT NULL)
);

-- +goose Down
DROP TABLE stickies;
