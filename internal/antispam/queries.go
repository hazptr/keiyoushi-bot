package antispam

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/antispam/internal/queries"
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
	err = queries.New().RecordHoneypotHit(ctx, q, queries.RecordHoneypotHitParams{
		GuildID: db.ID64(h.GuildID), UserID: db.ID64(h.UserID), UserTag: h.UserTag, ChannelID: db.ID64(h.ChannelID),
		MessageID: db.ID64(h.MessageID), Content: h.Content, Attachments: att,
		Action: h.Action, Shadow: h.Shadow, Error: errText, CaseID: caseID,
	})
	if err != nil {
		return fmt.Errorf("record honeypot hit: %w", err)
	}
	return nil
}
