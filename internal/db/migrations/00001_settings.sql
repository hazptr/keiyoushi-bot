-- owner: settings

-- +goose Up

-- Guild settings (ADR 0004): one JSON document per settings group and guild, versioned for
-- optimistic concurrency. The settings package decodes and validates it; keys it doesn't know
-- are kept.
CREATE TABLE guild_settings (
    guild_id   BIGINT      NOT NULL,
    grp        TEXT        NOT NULL CHECK (grp ~ '^[a-z0-9-]+$'),
    value      JSONB       NOT NULL CHECK (jsonb_typeof(value) = 'object'),
    version    BIGINT      NOT NULL CHECK (version >= 1),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- The staff member who wrote it; NULL for the seed and a CLI write naming nobody.
    updated_by BIGINT,
    PRIMARY KEY (guild_id, grp)
);

-- Every version of a group's document as written. A change's old value is the previous
-- version's row.
CREATE TABLE guild_settings_audit (
    guild_id BIGINT      NOT NULL,
    grp      TEXT        NOT NULL,
    -- version 1 is the seed
    version  BIGINT      NOT NULL,
    value    JSONB       NOT NULL,
    -- staff member; NULL: seed, CLI naming nobody
    actor_id BIGINT,
    via      TEXT        NOT NULL CHECK (via IN ('seed', 'cli', 'dashboard')),
    at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (guild_id, grp, version),
    FOREIGN KEY (guild_id, grp) REFERENCES guild_settings (guild_id, grp)
);

-- +goose Down
DROP TABLE guild_settings_audit;
DROP TABLE guild_settings;
