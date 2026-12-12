// Package cases records moderation cases, numbered per guild. Features that act on members
// (anti-spam now, mod commands later) open cases through it.
package cases

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/cases/internal/queries"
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
// statement (CreateCase in queries.sql), so a rejected case uses up no number.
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
	row, err := queries.New().CreateCase(ctx, q, queries.CreateCaseParams{
		GuildID: db.ID64(c.GuildID), Action: c.Action, TargetID: db.ID64(c.TargetID), ModeratorID: db.ID64(c.ModeratorID),
		Reason: reason, Source: c.Source, ExpiresAt: c.ExpiresAt, Extra: extra,
	})
	if err != nil {
		return Case{}, fmt.Errorf("create %s case: %w", c.Action, err)
	}
	return Case{ID: row.ID, Number: int(row.Number)}, nil
}

// SetLogMessage records where a case was logged.
func (s *Service) SetLogMessage(ctx context.Context, q db.DBTX, caseID int64, channelID, messageID snowflake.ID) error {
	err := queries.New().SetLogMessage(ctx, q, queries.SetLogMessageParams{
		ID: caseID, LogChannelID: db.ID64(channelID), LogMessageID: db.ID64(messageID),
	})
	if err != nil {
		return fmt.Errorf("set log message of case %d: %w", caseID, err)
	}
	return nil
}
