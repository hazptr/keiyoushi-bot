-- owner: settings

-- +goose Up

-- Runtime-adjustable settings per guild (log channels, no-XP lists, prefixes, ...).
-- Env config supplies the defaults; rows here override them once commands exist to set them.
CREATE TABLE guild_config (
    guild_id   BIGINT      NOT NULL,
    key        TEXT        NOT NULL,
    value      JSONB       NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by BIGINT,
    PRIMARY KEY (guild_id, key)
);

-- +goose Down
DROP TABLE guild_config;
