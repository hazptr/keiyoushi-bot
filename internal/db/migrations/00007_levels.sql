-- owner: levels

-- +goose Up

-- Levels. A member's level is derived from xp by the levels package, never stored.
CREATE TABLE xp (
    guild_id      BIGINT      NOT NULL,
    user_id       BIGINT      NOT NULL,
    xp            BIGINT      NOT NULL DEFAULT 0,
    messages      BIGINT      NOT NULL DEFAULT 0,
    last_award_at TIMESTAMPTZ,
    PRIMARY KEY (guild_id, user_id)
);
CREATE INDEX xp_leaderboard_idx ON xp (guild_id, xp DESC);

CREATE TABLE level_roles (
    guild_id BIGINT  NOT NULL,
    role_id  BIGINT  NOT NULL,
    level    INTEGER NOT NULL CHECK (level > 0),
    PRIMARY KEY (guild_id, role_id)
);
CREATE INDEX level_roles_level_idx ON level_roles (guild_id, level);

-- +goose Down
DROP TABLE level_roles;
DROP TABLE xp;
