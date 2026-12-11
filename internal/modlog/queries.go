package modlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"

	"github.com/hazptr/kei-kun/internal/db"
)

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

// upsertMessage stores or refreshes a message in the cache.
func upsertMessage(ctx context.Context, q db.DBTX, m CachedMessage) error {
	if m.Attachments == nil {
		m.Attachments = []Attachment{}
	}
	att, err := json.Marshal(m.Attachments)
	if err != nil {
		return fmt.Errorf("encode attachments: %w", err)
	}
	_, err = q.Exec(ctx, `
		INSERT INTO message_cache (message_id, guild_id, channel_id, author_id, author_tag, author_bot,
		                           content, attachments, created_at, edited_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (message_id) DO UPDATE SET
			content = EXCLUDED.content,
			attachments = EXCLUDED.attachments,
			edited_at = EXCLUDED.edited_at,
			author_tag = EXCLUDED.author_tag`,
		db.ID64(m.MessageID), db.ID64(m.GuildID), db.ID64(m.ChannelID), db.ID64(m.AuthorID), m.AuthorTag, m.AuthorBot,
		m.Content, att, m.CreatedAt, m.EditedAt)
	if err != nil {
		return fmt.Errorf("upsert message %d: %w", m.MessageID, err)
	}
	return nil
}

const messageCols = `message_id, guild_id, channel_id, author_id, author_tag, author_bot, content, attachments, created_at, edited_at`

func scanMessage(row pgx.Row) (CachedMessage, error) {
	var (
		m                  CachedMessage
		mid, gid, cid, aid int64
		att                []byte
	)
	if err := row.Scan(&mid, &gid, &cid, &aid, &m.AuthorTag, &m.AuthorBot, &m.Content, &att, &m.CreatedAt, &m.EditedAt); err != nil {
		return CachedMessage{}, fmt.Errorf("scan cached message: %w", err)
	}
	m.MessageID, m.GuildID, m.ChannelID, m.AuthorID = db.FromDB(mid), db.FromDB(gid), db.FromDB(cid), db.FromDB(aid)
	if err := json.Unmarshal(att, &m.Attachments); err != nil {
		return CachedMessage{}, fmt.Errorf("decode attachments: %w", err)
	}
	return m, nil
}

// cachedMessage returns a cached message; ok is false when it isn't cached.
func cachedMessage(ctx context.Context, q db.DBTX, id snowflake.ID) (CachedMessage, bool, error) {
	m, err := scanMessage(q.QueryRow(ctx, `SELECT `+messageCols+` FROM message_cache WHERE message_id = $1`, db.ID64(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return CachedMessage{}, false, nil
	}
	if err != nil {
		return CachedMessage{}, false, fmt.Errorf("read cached message %d: %w", id, err)
	}
	return m, true, nil
}

// takeMessage removes a message from the cache and returns it; ok is false when it wasn't
// cached.
func takeMessage(ctx context.Context, q db.DBTX, id snowflake.ID) (CachedMessage, bool, error) {
	m, err := scanMessage(q.QueryRow(ctx, `DELETE FROM message_cache WHERE message_id = $1 RETURNING `+messageCols, db.ID64(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return CachedMessage{}, false, nil
	}
	if err != nil {
		return CachedMessage{}, false, fmt.Errorf("take cached message %d: %w", id, err)
	}
	return m, true, nil
}

// takeMessages removes the cached messages among ids and returns them, oldest first. If reading
// them back fails part way, it returns the messages read so far with the error.
func takeMessages(ctx context.Context, q db.DBTX, ids []snowflake.ID) ([]CachedMessage, error) {
	raw := make([]int64, len(ids))
	for i, id := range ids {
		raw[i] = db.ID64(id)
	}
	rows, err := q.Query(ctx, `
		WITH gone AS (DELETE FROM message_cache WHERE message_id = ANY($1) RETURNING `+messageCols+`)
		SELECT `+messageCols+` FROM gone ORDER BY message_id`, raw)
	if err != nil {
		return nil, fmt.Errorf("take cached messages: %w", err)
	}
	return collectMessages(rows)
}

// collectMessages reads rows of messageCols, returning those read before a failure with it.
func collectMessages(rows pgx.Rows) ([]CachedMessage, error) {
	defer rows.Close()
	var out []CachedMessage
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return out, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("read cached messages: %w", err)
	}
	return out, nil
}

// purgeMessages deletes cached messages created before cutoff and returns how many went.
func purgeMessages(ctx context.Context, q db.DBTX, cutoff time.Time) (int64, error) {
	tag, err := q.Exec(ctx, `DELETE FROM message_cache WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("purge message cache: %w", err)
	}
	return tag.RowsAffected(), nil
}

// estimateMessages returns the planner's estimate of the cached messages, which Postgres keeps
// up to date with autovacuum; counting the rows would scan the table. It reports false until
// the table was first analysed.
func estimateMessages(ctx context.Context, q db.DBTX) (int64, bool, error) {
	var n float64
	if err := q.QueryRow(ctx, `SELECT reltuples FROM pg_class WHERE oid = to_regclass('message_cache')`).Scan(&n); err != nil {
		return 0, false, fmt.Errorf("estimate cached messages: %w", err)
	}
	if n < 0 {
		return 0, false, nil
	}
	return int64(n), true, nil
}
