-- owner: tags

-- +goose Up

-- Tags.
CREATE TABLE tags (
    id         BIGSERIAL PRIMARY KEY,
    guild_id   BIGINT      NOT NULL,
    content    TEXT        NOT NULL,
    embed      JSONB,
    owner_id   BIGINT      NOT NULL,
    uses       BIGINT      NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- the key tag_names refers to, so a name can't point at another guild's tag
    UNIQUE (id, guild_id)
);

-- Every name a tag answers to, its primary name and its aliases, in one name space per guild
-- (case-insensitive): an alias can't take another tag's name, nor a name another tag's alias.
-- A tag has one primary name, inserted in the transaction that creates the tag. Names are
-- trimmed and NFC-normalised by the tags package; the CHECK keeps out what it must never store.
CREATE TABLE tag_names (
    guild_id   BIGINT      NOT NULL,
    name       TEXT        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64
                                           AND name = btrim(name) AND name !~ '[[:cntrl:]]'),
    tag_id     BIGINT      NOT NULL,
    is_primary BOOLEAN     NOT NULL DEFAULT false,
    created_by BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (guild_id, name),
    FOREIGN KEY (tag_id, guild_id) REFERENCES tags (id, guild_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX tag_names_name_idx ON tag_names (guild_id, lower(name));
CREATE UNIQUE INDEX tag_names_primary_idx ON tag_names (tag_id) WHERE is_primary;
CREATE INDEX tag_names_tag_idx ON tag_names (tag_id);

-- +goose Down
DROP TABLE tag_names;
DROP TABLE tags;
