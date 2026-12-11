-- owner: autoresp

-- +goose Up

-- Auto responses (Carl trigger parity).
CREATE TABLE autoresponses (
    id                 BIGSERIAL PRIMARY KEY,
    guild_id           BIGINT      NOT NULL,
    name               TEXT        NOT NULL,
    match_type         TEXT        NOT NULL CHECK (match_type IN ('exact', 'contains', 'word', 'starts_with', 'regex')),
    pattern            TEXT        NOT NULL,
    case_insensitive   BOOLEAN     NOT NULL DEFAULT true,
    allow_channel_ids  BIGINT[]    NOT NULL DEFAULT '{}',
    deny_channel_ids   BIGINT[]    NOT NULL DEFAULT '{}',
    ignored_role_ids   BIGINT[]    NOT NULL DEFAULT '{}',
    response_text      TEXT,
    response_embed     JSONB,
    reply              BOOLEAN     NOT NULL DEFAULT true,
    delete_trigger     BOOLEAN     NOT NULL DEFAULT false,
    cooldown_seconds   INTEGER     NOT NULL DEFAULT 0,
    enabled            BOOLEAN     NOT NULL DEFAULT true,
    uses               BIGINT      NOT NULL DEFAULT 0,
    created_by         BIGINT,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (response_text IS NOT NULL OR response_embed IS NOT NULL)
);
CREATE UNIQUE INDEX autoresponses_name_idx ON autoresponses (guild_id, lower(name));

-- +goose Down
DROP TABLE autoresponses;
