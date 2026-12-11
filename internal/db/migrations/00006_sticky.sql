-- owner: sticky

-- +goose Up

-- Sticky messages, one per channel.
CREATE TABLE stickies (
    guild_id        BIGINT      NOT NULL,
    channel_id      BIGINT      PRIMARY KEY,
    content         TEXT,
    embed           JSONB,
    quiet_seconds   INTEGER     NOT NULL DEFAULT 30,
    every_messages  INTEGER     NOT NULL DEFAULT 10,
    last_message_id BIGINT,
    messages_since  INTEGER     NOT NULL DEFAULT 0,
    enabled         BOOLEAN     NOT NULL DEFAULT true,
    created_by      BIGINT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (content IS NOT NULL OR embed IS NOT NULL)
);

-- +goose Down
DROP TABLE stickies;
