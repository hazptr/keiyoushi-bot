-- owner: modlog

-- +goose Up

-- Own message cache: Discord sends no content on delete. Purged after the TTL.
CREATE TABLE message_cache (
    message_id  BIGINT PRIMARY KEY,
    guild_id    BIGINT      NOT NULL,
    channel_id  BIGINT      NOT NULL,
    author_id   BIGINT      NOT NULL,
    author_tag  TEXT        NOT NULL DEFAULT '',
    author_bot  BOOLEAN     NOT NULL DEFAULT false,
    content     TEXT        NOT NULL DEFAULT '',
    -- [{"id","filename","url","proxy_url","size","content_type"}]
    attachments JSONB       NOT NULL DEFAULT '[]'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL,
    edited_at   TIMESTAMPTZ
);
CREATE INDEX message_cache_created_idx ON message_cache (created_at);
CREATE INDEX message_cache_channel_idx ON message_cache (channel_id, message_id);

-- +goose Down
DROP TABLE message_cache;
