package antispam

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/db"
)

// hitAttachment is the part of an attachment kept with a honeypot hit.
type hitAttachment struct {
	ID       snowflake.ID `json:"id"`
	Filename string       `json:"filename"`
	URL      string       `json:"url"`
	Size     int          `json:"size"`
}

// honeypotHit is one message in the honeypot channel.
type honeypotHit struct {
	GuildID     snowflake.ID
	UserID      snowflake.ID
	UserTag     string
	ChannelID   snowflake.ID
	MessageID   snowflake.ID
	Content     string
	Attachments []hitAttachment
	Action      string
	Shadow      bool
	Error       string
	CaseID      int64
}

// recordHoneypotHit stores a honeypot hit.
func recordHoneypotHit(ctx context.Context, q db.DBTX, h honeypotHit) error {
	if h.Attachments == nil {
		h.Attachments = []hitAttachment{}
	}
	att, err := json.Marshal(h.Attachments)
	if err != nil {
		return fmt.Errorf("encode attachments: %w", err)
	}
	var errText *string
	if h.Error != "" {
		errText = &h.Error
	}
	var caseID *int64
	if h.CaseID != 0 {
		caseID = &h.CaseID
	}
	_, err = q.Exec(ctx, `
		INSERT INTO honeypot_hits (guild_id, user_id, user_tag, channel_id, message_id, content, attachments,
		                           action, shadow, error, case_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		db.ID64(h.GuildID), db.ID64(h.UserID), h.UserTag, db.ID64(h.ChannelID), db.ID64(h.MessageID), h.Content, att,
		h.Action, h.Shadow, errText, caseID)
	if err != nil {
		return fmt.Errorf("record honeypot hit: %w", err)
	}
	return nil
}
