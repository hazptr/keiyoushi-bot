package antispam

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/discordtest"
)

// embedChars counts what Discord's 6000-character limit per message covers.
func embedChars(embeds []discord.Embed) int {
	n := 0
	for i := range embeds {
		e := &embeds[i]
		n += utf8.RuneCountInString(e.Title) + utf8.RuneCountInString(e.Description)
		for _, f := range e.Fields {
			n += utf8.RuneCountInString(f.Name) + utf8.RuneCountInString(f.Value)
		}
		if e.Footer != nil {
			n += utf8.RuneCountInString(e.Footer.Text)
		}
		if e.Author != nil {
			n += utf8.RuneCountInString(e.Author.Name)
		}
	}
	return n
}

// biggestCase is the largest case embed an anti-spam alert can travel with: every optional
// field, the largest number and a 1024-character reason set by a later edit.
func biggestCase() discord.Embed {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return cases.Embed(cases.Case{
		Number: 1<<31 - 1, Action: "untimeout", TargetID: snowflake.ID(1<<63 - 1), ModeratorID: snowflake.ID(1<<63 - 1),
		Reason: strings.Repeat("*", 2000), Source: "antispam", CreatedAt: at, ExpiresAt: &at,
		ReasonEditedBy: snowflake.ID(1<<63 - 1), ReasonEditedAt: &at,
	})
}

// checkFits checks the posted message, and the message a later reason edit would make of it
// (the biggest case embed with the same alert), stay within Discord's limit.
func checkFits(tb testing.TB, h *harness) {
	tb.Helper()
	created := h.rest.Created()
	if len(created) != 1 || len(created[0].Message.Embeds) != 2 {
		tb.Fatalf("posts = %+v, want one with the case and the alert", created)
	}
	if n := embedChars(created[0].Message.Embeds); n > 6000 {
		tb.Errorf("posted message has %d embed characters, over 6000", n)
	}
	edited := []discord.Embed{biggestCase(), alertOf(created[0])}
	if n := embedChars(edited); n > 6000 {
		tb.Errorf("after a reason edit: %d embed characters, over 6000", n)
	}
}

// worstApp is a user-installed app's message for an installing member with the longest
// all-Markdown name, with enough long attachments to fill the Attachments field.
func worstApp(h *harness, n int, channelID snowflake.ID, content string) discord.Message {
	name := strings.Repeat("_", 32)
	h.client.Caches.AddMember(discord.Member{GuildID: guildID, User: discord.User{ID: userID, Username: name}})
	m := appMessage(n, channelID, content, userID, userInstalled())
	m.InteractionMetadata.User.Username = name
	for i := range 40 {
		m.Attachments = append(m.Attachments, discord.Attachment{
			ID: snowflake.ID(i + 1), Filename: strings.Repeat("f", 60), URL: "https://cdn.example/" + strings.Repeat("u", 80),
		})
	}
	return m
}

// TestAlertWithCaseFits: the largest honeypot alert (longest text, name, attachments and errors,
// through an app) and duplicate alert fit one message with the largest case embed.
func TestAlertWithCaseFits(t *testing.T) {
	t.Parallel()
	longErr := errors.New(strings.Repeat("e", 900))
	text := strings.Repeat("`", 5000)

	t.Run("honeypot", func(t *testing.T) {
		t.Parallel()
		cfg := baseConfig()
		cfg.HoneypotAction = ActionSoftban
		h := newHarness(t, cfg)
		h.rest.Fail(discordtest.MethodDeleteBan, longErr)
		h.rest.Fail(discordtest.MethodDeleteMessage, longErr)
		h.send(worstApp(h, 1, honeypotCh, text))
		checkFits(t, h)
	})
	t.Run("duplicates", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, baseConfig())
		h.rest.Fail(discordtest.MethodDeleteMessage, longErr)
		for i, ch := range []snowflake.ID{chanA, chanB, chanC} {
			h.send(worstApp(h, i+1, ch, text+fmt.Sprint(0)))
		}
		checkFits(t, h)
	})
}
