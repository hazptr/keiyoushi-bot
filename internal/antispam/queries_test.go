package antispam

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/testdb"
)

func TestQueryRecordHoneypotHit(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	svc := cases.NewService(pool, core.Fixed(core.Shared{}), nil, slog.New(slog.DiscardHandler))
	c, err := svc.Create(ctx, pool, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6, Source: "antispam"})
	if err != nil {
		t.Fatal(err)
	}
	caseID := c.ID
	atts := []hitAttachment{{ID: 4, Filename: "x.png", URL: "https://cdn/x.png", Size: 3}}
	if err = recordHoneypotHit(ctx, pool, honeypotHit{
		GuildID: 1, UserID: 5, UserTag: "spammer", ChannelID: 2, MessageID: 3,
		Content: "buy now", Attachments: atts, Action: "ban", CaseID: caseID,
	}); err != nil {
		t.Fatal(err)
	}
	if err = recordHoneypotHit(ctx, pool, honeypotHit{
		GuildID: 1, UserID: 5, ChannelID: 2, MessageID: 4,
		Action: "softban", Shadow: true, Error: "403 Missing Permissions",
	}); err != nil {
		t.Fatal(err)
	}

	type hit struct {
		tag, content, action string
		atts                 []hitAttachment
		shadow               bool
		errText              *string
		caseID               *int64
	}
	rows, err := pool.Query(ctx, `SELECT user_tag, content, action, attachments, shadow, error, case_id
		FROM honeypot_hits WHERE guild_id = 1 AND user_id = 5 ORDER BY message_id`)
	if err != nil {
		t.Fatal(err)
	}
	// CollectRows closes rows on every path, including a failed scan.
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (hit, error) {
		var h hit
		scanErr := row.Scan(&h.tag, &h.content, &h.action, &h.atts, &h.shadow, &h.errText, &h.caseID)
		return h, scanErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("got %d hits, want 2", len(hits))
	}
	if h := hits[0]; h.tag != "spammer" || h.content != "buy now" || h.action != "ban" || h.shadow || h.errText != nil ||
		h.caseID == nil || *h.caseID != caseID || !slices.Equal(h.atts, atts) {
		t.Errorf("live hit: %+v", h)
	}
	if h := hits[1]; h.action != "softban" || !h.shadow || h.errText == nil || *h.errText != "403 Missing Permissions" ||
		h.caseID != nil || h.atts == nil || len(h.atts) != 0 {
		t.Errorf("shadow hit (no case, nil attachments -> []): %+v", h)
	}

	if err := recordHoneypotHit(ctx, pool, honeypotHit{
		GuildID: 1, UserID: 5, ChannelID: 2, MessageID: 5,
		Action: "timeout",
	}); err == nil {
		t.Error("action outside ban/softban: want a check constraint error")
	}
}
