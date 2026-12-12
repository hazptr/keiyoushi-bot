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
	"github.com/hazptr/kei-kun/internal/modlog/internal/queries"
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
	err = queries.New().UpsertMessage(ctx, q, queries.UpsertMessageParams{
		MessageID: db.ID64(m.MessageID), GuildID: db.ID64(m.GuildID), ChannelID: db.ID64(m.ChannelID),
		AuthorID: db.ID64(m.AuthorID), AuthorTag: m.AuthorTag, AuthorBot: m.AuthorBot,
		Content: m.Content, Attachments: att, CreatedAt: m.CreatedAt, EditedAt: m.EditedAt,
	})
	if err != nil {
		return fmt.Errorf("upsert message %d: %w", m.MessageID, err)
	}
	return nil
}

// fromRow converts a message_cache row; TakeMessagesRow converts to queries.MessageCache while both list the same columns.
func fromRow(r queries.MessageCache) (CachedMessage, error) {
	m := CachedMessage{
		MessageID: db.FromDB(r.MessageID), GuildID: db.FromDB(r.GuildID), ChannelID: db.FromDB(r.ChannelID),
		AuthorID: db.FromDB(r.AuthorID), AuthorTag: r.AuthorTag, AuthorBot: r.AuthorBot,
		Content: r.Content, CreatedAt: r.CreatedAt, EditedAt: r.EditedAt,
	}
	if err := json.Unmarshal(r.Attachments, &m.Attachments); err != nil {
		return CachedMessage{}, fmt.Errorf("decode attachments: %w", err)
	}
	return m, nil
}

// oneMessage converts the result of a single-row read: ok is false for no row.
func oneMessage(r queries.MessageCache, err error) (CachedMessage, bool, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return CachedMessage{}, false, nil
	}
	if err != nil {
		return CachedMessage{}, false, err
	}
	m, err := fromRow(r)
	if err != nil {
		return CachedMessage{}, false, err
	}
	return m, true, nil
}

// cachedMessage returns a cached message; ok is false when it isn't cached.
func cachedMessage(ctx context.Context, q db.DBTX, id snowflake.ID) (CachedMessage, bool, error) {
	m, ok, err := oneMessage(queries.New().CachedMessage(ctx, q, db.ID64(id)))
	if err != nil {
		return CachedMessage{}, false, fmt.Errorf("read cached message %d: %w", id, err)
	}
	return m, ok, nil
}

// takeMessage removes a message from the cache and returns it; ok is false when it wasn't
// cached.
func takeMessage(ctx context.Context, q db.DBTX, id snowflake.ID) (CachedMessage, bool, error) {
	m, ok, err := oneMessage(queries.New().TakeMessage(ctx, q, db.ID64(id)))
	if err != nil {
		return CachedMessage{}, false, fmt.Errorf("take cached message %d: %w", id, err)
	}
	return m, ok, nil
}

// takeMessages removes the cached messages among ids and returns them, oldest first. If decoding
// one fails, it returns the messages before it with the error; if the query fails, none.
func takeMessages(ctx context.Context, q db.DBTX, ids []snowflake.ID) ([]CachedMessage, error) {
	raw := make([]int64, len(ids))
	for i, id := range ids {
		raw[i] = db.ID64(id)
	}
	rows, err := queries.New().TakeMessages(ctx, q, raw)
	if err != nil {
		return nil, fmt.Errorf("take cached messages: %w", err)
	}
	var out []CachedMessage
	for i := range rows {
		m, err := fromRow(queries.MessageCache(rows[i]))
		if err != nil {
			return out, err
		}
		out = append(out, m)
	}
	return out, nil
}

// purgeMessages deletes cached messages created before cutoff and returns how many went.
func purgeMessages(ctx context.Context, q db.DBTX, cutoff time.Time) (int64, error) {
	n, err := queries.New().PurgeMessages(ctx, q, cutoff)
	if err != nil {
		return 0, fmt.Errorf("purge message cache: %w", err)
	}
	return n, nil
}

// estimateMessages returns the planner's estimate of the cached messages, which Postgres keeps
// up to date with autovacuum; counting the rows would scan the table. It reports false until
// the table was first analysed.
func estimateMessages(ctx context.Context, q db.DBTX) (int64, bool, error) {
	n, err := queries.New().EstimateMessages(ctx, q)
	if err != nil {
		return 0, false, fmt.Errorf("estimate cached messages: %w", err)
	}
	if n < 0 {
		return 0, false, nil
	}
	return int64(n), true, nil
}
