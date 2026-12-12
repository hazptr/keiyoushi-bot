package cases_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hazptr/kei-kun/internal/cases"
)

func TestActionLabel(t *testing.T) {
	t.Parallel()
	for action, want := range map[string]string{
		"warn": "warning", "note": "note", "timeout": "timeout", "untimeout": "timeout removed", "kick": "kick",
		"ban": "ban", "tempban": "temporary ban", "unban": "unban", "softban": "softban", "future": "future",
	} {
		if got := cases.ActionLabel(action); got != want {
			t.Errorf("ActionLabel(%q) = %q, want %q", action, got, want)
		}
	}
}

// fields is an embed's fields as name=value, in order.
func fields(c cases.Case) []string {
	e := cases.Embed(c)
	out := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		out = append(out, f.Name+"="+f.Value)
	}
	return out
}

func TestEmbed(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	expires := created.Add(10 * time.Minute)
	edited := created.Add(time.Hour)
	tests := []struct {
		name   string
		c      cases.Case
		title  string
		color  int
		fields []string
	}{
		{
			name:  "warning from a command",
			c:     cases.Case{Number: 42, Action: "warn", TargetID: 5, ModeratorID: 6, Reason: "rude", Source: "bot", Active: true},
			title: "Case 42: warning", color: 0xF1C40F,
			fields: []string{"Member=<@5> (`5`)", "Moderator=<@6> (`6`)", "Reason=rude"},
		},
		{
			name: "anti-spam timeout, reason edited, no longer active",
			c: cases.Case{
				Number: 7, Action: "timeout", TargetID: 5, ModeratorID: 2, Reason: "spam", Source: "antispam",
				ExpiresAt: &expires, ReasonEditedBy: 8, ReasonEditedAt: &edited,
			},
			title: "Case 7: timeout", color: 0xE67E22,
			fields: []string{
				"Member=<@5> (`5`)", "Moderator=<@2> (`2`)", "Source=Anti-spam",
				fmt.Sprintf("Expires=<t:%d:f> (<t:%d:R>)", expires.Unix(), expires.Unix()), "Active=No", "Reason=spam",
				fmt.Sprintf("Reason edited=<@8> <t:%d:f>", edited.Unix()),
			},
		},
		{
			name:  "from the audit log, no reason",
			c:     cases.Case{Number: 1, Action: "unban", TargetID: 5, ModeratorID: 6, Source: "audit", Active: true},
			title: "Case 1: unban", color: 0x2ECC71,
			fields: []string{"Member=<@5> (`5`)", "Moderator=<@6> (`6`)", "Source=Audit log", "Reason=None"},
		},
		{
			name:  "reason escaped",
			c:     cases.Case{Number: 3, Action: "ban", TargetID: 5, ModeratorID: 6, Reason: "**raid** `x`", Active: true},
			title: "Case 3: ban", color: 0xE74C3C,
			fields: []string{"Member=<@5> (`5`)", "Moderator=<@6> (`6`)", "Reason=\\*\\*raid\\*\\* \\`x\\`"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.c.CreatedAt = created
			e := cases.Embed(tt.c)
			if e.Title != tt.title || e.Color != tt.color || e.Timestamp == nil || !e.Timestamp.Equal(created) {
				t.Errorf("title %q colour %#x time %v, want %q %#x %v", e.Title, e.Color, e.Timestamp, tt.title, tt.color, created)
			}
			if got := fields(tt.c); strings.Join(got, "\n") != strings.Join(tt.fields, "\n") {
				t.Errorf("fields:\n got %q\nwant %q", got, tt.fields)
			}
		})
	}
}

func TestEmbedLongReason(t *testing.T) {
	t.Parallel()
	c := cases.Case{Number: 1, Action: "ban", Reason: strings.Repeat("x", 3000)}
	for _, f := range cases.Embed(c).Fields {
		if f.Name == "Reason" && utf8.RuneCountInString(f.Value) != 1024 {
			t.Errorf("reason field has %d runes, want Discord's 1024", utf8.RuneCountInString(f.Value))
		}
	}
	if got := cases.ReasonText(c, 10); got != "xxxxxxxxx…" {
		t.Errorf("ReasonText(10) = %q", got)
	}
}
