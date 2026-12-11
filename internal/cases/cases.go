// Package cases records moderation cases, numbered per guild. Features that act on members
// (anti-spam now, mod commands later) open cases through it.
package cases

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/db"
)

// New is a case to open.
type New struct {
	GuildID     snowflake.ID
	Action      string
	TargetID    snowflake.ID
	ModeratorID snowflake.ID
	Reason      string // "" stores no reason
	Source      string // "" means "bot"
	ExpiresAt   *time.Time
	Extra       map[string]any
}

// Case is an opened case.
type Case struct {
	ID     int64
	Number int
}

// Service opens and updates cases. It never begins a transaction itself: each call runs on the
// db.DBTX it is given, so a caller can commit a case together with its own rows.
type Service struct{}

// NewService returns a Service.
func NewService() *Service { return &Service{} }

// Create opens a case with the guild's next case number. Numbering and insert are one
// statement, so a rejected case uses up no number.
func (s *Service) Create(ctx context.Context, q db.DBTX, c New) (Case, error) {
	if c.Source == "" {
		c.Source = "bot"
	}
	if c.Extra == nil {
		c.Extra = map[string]any{}
	}
	extra, err := json.Marshal(c.Extra)
	if err != nil {
		return Case{}, fmt.Errorf("encode case extra: %w", err)
	}
	var reason *string
	if c.Reason != "" {
		reason = &c.Reason
	}
	var out Case
	err = q.QueryRow(ctx, `
		WITH next AS (
			INSERT INTO case_counters (guild_id, last_number) VALUES ($1, 1)
			ON CONFLICT (guild_id) DO UPDATE SET last_number = case_counters.last_number + 1
			RETURNING last_number
		)
		INSERT INTO cases (guild_id, number, action, target_id, moderator_id, reason, source, expires_at, extra)
		SELECT $1, next.last_number, $2::text, $3::bigint, $4::bigint, $5::text, $6::text, $7::timestamptz, $8::jsonb
		FROM next
		RETURNING id, number`,
		db.ID64(c.GuildID), c.Action, db.ID64(c.TargetID), db.ID64(c.ModeratorID), reason, c.Source, c.ExpiresAt, extra,
	).Scan(&out.ID, &out.Number)
	if err != nil {
		return Case{}, fmt.Errorf("create %s case: %w", c.Action, err)
	}
	return out, nil
}

// SetLogMessage records where a case was logged.
func (s *Service) SetLogMessage(ctx context.Context, q db.DBTX, caseID int64, channelID, messageID snowflake.ID) error {
	_, err := q.Exec(ctx, `UPDATE cases SET log_channel_id = $2, log_message_id = $3 WHERE id = $1`,
		caseID, db.ID64(channelID), db.ID64(messageID))
	if err != nil {
		return fmt.Errorf("set log message of case %d: %w", caseID, err)
	}
	return nil
}
