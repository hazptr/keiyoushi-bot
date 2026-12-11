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

-- Moderation cases, numbered per guild.
CREATE TABLE case_counters (
    guild_id    BIGINT PRIMARY KEY,
    last_number INTEGER NOT NULL
);

CREATE TABLE cases (
    id             BIGSERIAL PRIMARY KEY,
    guild_id       BIGINT      NOT NULL,
    number         INTEGER     NOT NULL,
    action         TEXT        NOT NULL CHECK (action IN (
                       'warn', 'note', 'timeout', 'untimeout', 'kick', 'ban', 'tempban',
                       'unban', 'softban')),
    target_id      BIGINT      NOT NULL,
    moderator_id   BIGINT      NOT NULL,
    reason         TEXT,
    -- bot: a slash command; audit: picked up from the audit log; antispam: honeypot/duplicates
    source         TEXT        NOT NULL DEFAULT 'bot' CHECK (source IN ('bot', 'audit', 'antispam')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at     TIMESTAMPTZ,
    log_channel_id BIGINT,
    log_message_id BIGINT,
    -- false once the action was undone (unban, untimeout) or expired
    active         BOOLEAN     NOT NULL DEFAULT true,
    audit_entry_id BIGINT,
    extra          JSONB       NOT NULL DEFAULT '{}'::jsonb,
    UNIQUE (guild_id, number)
);
CREATE INDEX cases_target_idx ON cases (guild_id, target_id, created_at DESC);
CREATE UNIQUE INDEX cases_audit_entry_idx ON cases (audit_entry_id) WHERE audit_entry_id IS NOT NULL;

-- Persistent scheduler (tempban expiry, ...). Rescanned on start.
CREATE TABLE scheduled_actions (
    id         BIGSERIAL PRIMARY KEY,
    guild_id   BIGINT      NOT NULL,
    case_id    BIGINT      REFERENCES cases (id) ON DELETE SET NULL,
    action     TEXT        NOT NULL CHECK (action IN ('unban', 'untimeout', 'remove_role', 'unlock')),
    target_id  BIGINT      NOT NULL,
    payload    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    run_at     TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at    TIMESTAMPTZ,
    cancelled  BOOLEAN     NOT NULL DEFAULT false,
    attempts   INTEGER     NOT NULL DEFAULT 0,
    last_error TEXT
);
CREATE INDEX scheduled_actions_pending_idx ON scheduled_actions (run_at)
    WHERE done_at IS NULL AND NOT cancelled;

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

-- Levels.
CREATE TABLE xp (
    guild_id      BIGINT      NOT NULL,
    user_id       BIGINT      NOT NULL,
    xp            BIGINT      NOT NULL DEFAULT 0,
    level         INTEGER     NOT NULL DEFAULT 0,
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
DROP TABLE message_cache;
DROP TABLE level_roles;
DROP TABLE xp;
DROP TABLE stickies;
DROP TABLE autoresponses;
DROP TABLE tag_aliases;
DROP TABLE tags;
DROP TABLE scheduled_actions;
DROP TABLE cases;
DROP TABLE case_counters;
DROP TABLE guild_config;
