package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"
)

func id64(id snowflake.ID) int64 { return int64(id) }

// Attachment is the part of a Discord attachment kept in the message cache.
type Attachment struct {
	ID          snowflake.ID `json:"id"`
	Filename    string       `json:"filename"`
	URL         string       `json:"url"`
	ProxyURL    string       `json:"proxy_url,omitempty"`
	Size        int          `json:"size"`
	ContentType string       `json:"content_type,omitempty"`
}

// CachedMessage is one row of message_cache.
type CachedMessage struct {
	MessageID   snowflake.ID
	GuildID     snowflake.ID
	ChannelID   snowflake.ID
	AuthorID    snowflake.ID
	AuthorTag   string
	AuthorBot   bool
	Content     string
	Attachments []Attachment
	CreatedAt   time.Time
	EditedAt    *time.Time
}

// UpsertMessage stores or refreshes a message in the cache.
func (s *Store) UpsertMessage(ctx context.Context, m CachedMessage) error {
	if m.Attachments == nil {
		m.Attachments = []Attachment{}
	}
	att, err := json.Marshal(m.Attachments)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `
		INSERT INTO message_cache (message_id, guild_id, channel_id, author_id, author_tag, author_bot,
		                           content, attachments, created_at, edited_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (message_id) DO UPDATE SET
			content = EXCLUDED.content,
			attachments = EXCLUDED.attachments,
			edited_at = EXCLUDED.edited_at,
			author_tag = EXCLUDED.author_tag`,
		id64(m.MessageID), id64(m.GuildID), id64(m.ChannelID), id64(m.AuthorID), m.AuthorTag, m.AuthorBot,
		m.Content, att, m.CreatedAt, m.EditedAt)
	return err
}

const messageCols = `message_id, guild_id, channel_id, author_id, author_tag, author_bot, content, attachments, created_at, edited_at`

func scanMessage(row pgx.Row) (CachedMessage, error) {
	var (
		m                  CachedMessage
		mid, gid, cid, aid int64
		att                []byte
	)
	if err := row.Scan(&mid, &gid, &cid, &aid, &m.AuthorTag, &m.AuthorBot, &m.Content, &att, &m.CreatedAt, &m.EditedAt); err != nil {
		return m, err
	}
	m.MessageID, m.GuildID, m.ChannelID, m.AuthorID = snowflake.ID(mid), snowflake.ID(gid), snowflake.ID(cid), snowflake.ID(aid)
	if err := json.Unmarshal(att, &m.Attachments); err != nil {
		return m, fmt.Errorf("decode attachments: %w", err)
	}
	return m, nil
}

// GetMessage returns a cached message; ok is false when it isn't cached.
func (s *Store) GetMessage(ctx context.Context, id snowflake.ID) (CachedMessage, bool, error) {
	m, err := scanMessage(s.Pool.QueryRow(ctx, `SELECT `+messageCols+` FROM message_cache WHERE message_id = $1`, id64(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, err
}

// GetMessages returns the cached messages among ids, oldest first.
func (s *Store) GetMessages(ctx context.Context, ids []snowflake.ID) ([]CachedMessage, error) {
	raw := make([]int64, len(ids))
	for i, id := range ids {
		raw[i] = id64(id)
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+messageCols+` FROM message_cache WHERE message_id = ANY($1) ORDER BY message_id`, raw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CachedMessage
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// PurgeMessages deletes cached messages created before cutoff and returns how many went.
func (s *Store) PurgeMessages(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM message_cache WHERE created_at < $1`, cutoff)
	return tag.RowsAffected(), err
}

// Case is a new moderation case.
type Case struct {
	GuildID     snowflake.ID
	Action      string
	TargetID    snowflake.ID
	ModeratorID snowflake.ID
	Reason      string
	Source      string
	ExpiresAt   *time.Time
	Extra       map[string]any
}

// CreateCase inserts a case with the guild's next case number and returns (id, number).
func (s *Store) CreateCase(ctx context.Context, c Case) (int64, int, error) {
	if c.Source == "" {
		c.Source = "bot"
	}
	if c.Extra == nil {
		c.Extra = map[string]any{}
	}
	extra, err := json.Marshal(c.Extra)
	if err != nil {
		return 0, 0, err
	}
	var reason *string
	if c.Reason != "" {
		reason = &c.Reason
	}
	var (
		id     int64
		number int
	)
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO case_counters (guild_id, last_number) VALUES ($1, 1)
			ON CONFLICT (guild_id) DO UPDATE SET last_number = case_counters.last_number + 1
			RETURNING last_number`, id64(c.GuildID)).Scan(&number); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			INSERT INTO cases (guild_id, number, action, target_id, moderator_id, reason, source, expires_at, extra)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
			id64(c.GuildID), number, c.Action, id64(c.TargetID), id64(c.ModeratorID), reason, c.Source, c.ExpiresAt, extra,
		).Scan(&id)
	})
	return id, number, err
}

// SetCaseLogMessage records where a case was logged.
func (s *Store) SetCaseLogMessage(ctx context.Context, caseID int64, channelID, messageID snowflake.ID) error {
	_, err := s.Pool.Exec(ctx, `UPDATE cases SET log_channel_id = $2, log_message_id = $3 WHERE id = $1`,
		caseID, id64(channelID), id64(messageID))
	return err
}

// HoneypotHit is one message in the honeypot channel.
type HoneypotHit struct {
	GuildID     snowflake.ID
	UserID      snowflake.ID
	UserTag     string
	ChannelID   snowflake.ID
	MessageID   snowflake.ID
	Content     string
	Attachments []Attachment
	Action      string
	Shadow      bool
	Error       string
	CaseID      int64
}

// RecordHoneypotHit stores a honeypot hit.
func (s *Store) RecordHoneypotHit(ctx context.Context, h HoneypotHit) error {
	if h.Attachments == nil {
		h.Attachments = []Attachment{}
	}
	att, err := json.Marshal(h.Attachments)
	if err != nil {
		return err
	}
	var errText *string
	if h.Error != "" {
		errText = &h.Error
	}
	var caseID *int64
	if h.CaseID != 0 {
		caseID = &h.CaseID
	}
	_, err = s.Pool.Exec(ctx, `
		INSERT INTO honeypot_hits (guild_id, user_id, user_tag, channel_id, message_id, content, attachments,
		                           action, shadow, error, case_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		id64(h.GuildID), id64(h.UserID), h.UserTag, id64(h.ChannelID), id64(h.MessageID), h.Content, att,
		h.Action, h.Shadow, errText, caseID)
	return err
}
