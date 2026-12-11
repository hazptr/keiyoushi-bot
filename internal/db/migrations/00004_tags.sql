-- owner: tags

-- +goose Up

-- Tags.
CREATE TABLE tags (
    id         BIGSERIAL PRIMARY KEY,
    guild_id   BIGINT      NOT NULL,
    name       TEXT        NOT NULL,
    content    TEXT        NOT NULL,
    embed      JSONB,
    owner_id   BIGINT      NOT NULL,
    uses       BIGINT      NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX tags_name_idx ON tags (guild_id, lower(name));

CREATE TABLE tag_aliases (
    guild_id   BIGINT      NOT NULL,
    alias      TEXT        NOT NULL,
    tag_id     BIGINT      NOT NULL REFERENCES tags (id) ON DELETE CASCADE,
    created_by BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX tag_aliases_alias_idx ON tag_aliases (guild_id, lower(alias));
CREATE INDEX tag_aliases_tag_idx ON tag_aliases (tag_id);

-- +goose Down
DROP TABLE tag_aliases;
DROP TABLE tags;
