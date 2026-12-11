package antispam

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/discordtest"
)

const (
	colorRed    = 0xE74C3C
	colorOrange = 0xE67E22
	colorGrey   = 0x95A5A6

	honeypotReason = "Honeypot: posted in the honeypot channel"
	spamText       = "free nitro at example.com"
)

func TestHoneypot(t *testing.T) {
	t.Parallel()
	errBan := errors.New("403 Forbidden: Missing Permissions")
	tests := []struct {
		name      string
		shadow    bool
		action    Action
		noAlert   bool
		fail      map[string]error // REST method → error
		reject    string           // table that rejects inserts
		wantCalls []string
		wantTitle string
		wantColor int
		wantError string // the hit's error and the alert's Error field
		wantCase  bool
		wantErrs  bool // error-level log records
	}{
		{
			name: "ban", action: ActionBan,
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: banned", wantColor: colorRed, wantCase: true,
		},
		{
			name: "softban", action: ActionSoftban,
			wantCalls: []string{"AddBan", "DeleteBan", "CreateMessage"},
			wantTitle: "Honeypot: softbanned", wantColor: colorRed, wantCase: true,
		},
		{
			name: "ban fails", action: ActionBan, fail: map[string]error{"AddBan": errBan},
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: ban FAILED", wantColor: colorRed, wantError: errBan.Error(), wantErrs: true,
		},
		{
			name: "softban: ban fails, no unban", action: ActionSoftban, fail: map[string]error{"AddBan": errBan},
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: softban FAILED", wantColor: colorRed, wantError: errBan.Error(), wantErrs: true,
		},
		{
			// Slice-1 behaviour: the member stays banned and no case is opened.
			name: "softban: unban fails", action: ActionSoftban, fail: map[string]error{"DeleteBan": errBan},
			wantCalls: []string{"AddBan", "DeleteBan", "CreateMessage"},
			wantTitle: "Honeypot: softban FAILED", wantColor: colorRed, wantError: errBan.Error(), wantErrs: true,
		},
		{
			name: "shadow ban", shadow: true, action: ActionBan,
			wantCalls: []string{"CreateMessage"},
			wantTitle: "[shadow] Honeypot: would ban", wantColor: colorGrey,
		},
		{
			name: "shadow softban", shadow: true, action: ActionSoftban,
			wantCalls: []string{"CreateMessage"},
			wantTitle: "[shadow] Honeypot: would softban", wantColor: colorGrey,
		},
		{
			name: "no alert channel", action: ActionBan, noAlert: true,
			wantCalls: []string{"AddBan"}, wantCase: true,
		},
		{
			name: "alert post fails", action: ActionBan, fail: map[string]error{"CreateMessage": errBan},
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: banned", wantColor: colorRed, wantCase: true, wantErrs: true,
		},
		{
			name: "case insert fails", action: ActionBan, reject: "cases",
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: banned", wantColor: colorRed, wantErrs: true,
		},
		{
			name: "hit insert fails", action: ActionBan, reject: "honeypot_hits",
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: banned", wantColor: colorRed, wantCase: true, wantErrs: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			cfg.Shadow, cfg.HoneypotAction = tt.shadow, tt.action
			if tt.noAlert {
				cfg.AlertChannel = 0
			}
			h := newHarness(t, cfg)
			for method, err := range tt.fail {
				h.rest.Fail(method, err)
			}
			if tt.reject != "" {
				h.rejectWrites(t, tt.reject)
			}
			m := message(1, honeypotCh, spamText)

			from := time.Now()
			h.send(m)
			to := time.Now()

			checkHoneypotCalls(t, h, tt.wantCalls, tt.action)
			if got := h.logs.errors() > 0; got != tt.wantErrs {
				t.Errorf("error logs = %d, want any: %v", h.logs.errors(), tt.wantErrs)
			}

			cases := h.cases(t)
			var caseID *int64
			if tt.wantCase {
				if len(cases) != 1 {
					t.Fatalf("cases = %+v, want one", cases)
				}
				want := caseRow{
					ID: cases[0].ID, Number: 1, Action: string(tt.action), TargetID: int64(userID),
					ModeratorID: int64(discordtest.SelfID), Reason: strPtr(honeypotReason), Source: "antispam",
					Active: true, Extra: fmt.Sprintf(`{"honeypot_message_id": "%d"}`, m.ID),
				}
				if !reflect.DeepEqual(cases[0], want) {
					t.Errorf("case:\n got %+v\nwant %+v", cases[0], want)
				}
				caseID = &cases[0].ID
			} else if len(cases) != 0 {
				t.Errorf("cases = %+v, want none", cases)
			}

			var wantHits []hitRow
			if tt.reject != "honeypot_hits" {
				var errText *string
				if tt.wantError != "" {
					errText = &tt.wantError
				}
				wantHits = append(wantHits, hitRow{
					GuildID: int64(guildID), UserID: int64(userID), UserTag: username, ChannelID: int64(honeypotCh),
					MessageID: int64(m.ID), Content: spamText, Attachments: "[]", Action: string(tt.action),
					Shadow: tt.shadow, Error: errText, CaseID: caseID,
				})
			}
			if hits := h.hits(t); len(hits)+len(wantHits) > 0 && !reflect.DeepEqual(hits, wantHits) {
				t.Errorf("hits:\n got %+v\nwant %+v", hits, wantHits)
			}

			if tt.wantTitle == "" {
				return
			}
			want := discord.NewEmbed().
				WithTitle(tt.wantTitle).
				WithColor(tt.wantColor).
				WithDescription(fmt.Sprintf("<@%d> spam_bot (`%d`) in <#%d>\n```\n%s\n```", userID, userID, honeypotCh, spamText))
			if tt.wantError != "" {
				want = want.AddField("Error", tt.wantError, false)
			}
			checkAlert(t, h, want, "", &discord.AllowedMentions{}, from, to)
		})
	}
}

// checkHoneypotCalls checks the methods called and the arguments of the ban and unban.
func checkHoneypotCalls(tb testing.TB, h *harness, want []string, act Action) {
	tb.Helper()
	if got := h.rest.Methods(); !slices.Equal(got, want) {
		tb.Fatalf("REST calls = %v, want %v", got, want)
	}
	for _, c := range h.rest.Calls() {
		if !c.HasDeadline {
			tb.Errorf("%s without a deadline", c.Method)
		}
		switch c.Method {
		case discordtest.MethodAddBan:
			if c.GuildID != guildID || c.UserID != userID || c.DeleteSpan != 24*time.Hour || c.Reason != honeypotReason {
				tb.Errorf("ban = %+v", c)
			}
		case discordtest.MethodDeleteBan:
			if act != ActionSoftban || c.GuildID != guildID || c.UserID != userID || c.Reason != "Honeypot softban: lift ban" {
				tb.Errorf("unban = %+v", c)
			}
		}
	}
}

// checkAlert checks the one message posted to the alert channel.
func checkAlert(tb testing.TB, h *harness, want discord.Embed, content string, mentions *discord.AllowedMentions,
	from, to time.Time,
) {
	tb.Helper()
	created := h.rest.Created()
	if len(created) != 1 {
		tb.Fatalf("posted %d messages, want 1", len(created))
	}
	c := created[0]
	if c.ChannelID != alertCh {
		tb.Errorf("alert channel = %d, want %d", c.ChannelID, alertCh)
	}
	if c.Message.Content != content {
		tb.Errorf("alert content = %q, want %q", c.Message.Content, content)
	}
	if !reflect.DeepEqual(c.Message.AllowedMentions, mentions) {
		tb.Errorf("allowed mentions = %+v, want %+v", c.Message.AllowedMentions, mentions)
	}
	if len(c.Message.Embeds) != 1 || len(c.Files) != 0 {
		tb.Fatalf("alert has %d embeds and %d files, want one embed", len(c.Message.Embeds), len(c.Files))
	}
	checkEmbed(tb, c.Message.Embeds[0], want, from, to)
}

func TestHoneypotAttachmentsAndEmptyText(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	m := message(1, honeypotCh, "")
	m.Attachments = []discord.Attachment{
		{ID: 501, Filename: "a.png", URL: "https://cdn.example/a.png", ProxyURL: "https://media.example/a.png", Size: 2048},
		{ID: 502, Filename: "b.exe", URL: "https://cdn.example/b.exe", Size: 7},
	}

	from := time.Now()
	h.send(m)
	to := time.Now()

	hits := h.hits(t)
	wantAtt := `[{"id": "501", "url": "https://cdn.example/a.png", "size": 2048, "filename": "a.png"}, ` +
		`{"id": "502", "url": "https://cdn.example/b.exe", "size": 7, "filename": "b.exe"}]`
	if len(hits) != 1 || hits[0].Attachments != wantAtt || hits[0].Content != "" {
		t.Errorf("hits = %+v, want attachments %s", hits, wantAtt)
	}
	want := discord.NewEmbed().
		WithTitle("Honeypot: banned").
		WithColor(colorRed).
		WithDescription(fmt.Sprintf("<@%d> spam_bot (`%d`) in <#%d>\n*(no text)*", userID, userID, honeypotCh)).
		AddField("Attachments", "a.png https://cdn.example/a.png\nb.exe https://cdn.example/b.exe\n", false)
	checkAlert(t, h, want, "", &discord.AllowedMentions{}, from, to)
}

func TestHoneypotCasesAreNumbered(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	h.send(message(1, honeypotCh, spamText))
	h.send(message(2, honeypotCh, spamText))

	// Slice-1 behaviour: each message is handled on its own, so a second one bans again.
	if got := h.rest.Methods(); !slices.Equal(got, []string{"AddBan", "CreateMessage", "AddBan", "CreateMessage"}) {
		t.Errorf("REST calls = %v", got)
	}
	cases := h.cases(t)
	if len(cases) != 2 || cases[0].Number != 1 || cases[1].Number != 2 {
		t.Errorf("cases = %+v, want numbers 1 and 2", cases)
	}
	if hits := h.hits(t); len(hits) != 2 {
		t.Errorf("hits = %+v, want two", hits)
	}
}

func TestExemptAuthors(t *testing.T) {
	t.Parallel()
	webhook := snowflake.ID(1215000000000000099)
	tests := []struct {
		name   string
		modify func(m *discord.Message)
	}{
		{"bot", func(m *discord.Message) { m.Author.Bot = true }},
		{"system user", func(m *discord.Message) { m.Author.System = true }},
		{"webhook", func(m *discord.Message) { m.WebhookID = &webhook }},
		{"system message", func(m *discord.Message) { m.Type = discord.MessageTypeUserJoin }},
		{"owner", func(m *discord.Message) { m.Author.ID = ownerID }},
		{"staff role", func(m *discord.Message) { m.Member.RoleIDs = []snowflake.ID{plainRole, staffRole} }},
		{"staff permission", func(m *discord.Message) { m.Member.RoleIDs = []snowflake.ID{modPermRole} }},
		{"other guild", func(m *discord.Message) {
			g := otherGuildID
			m.GuildID = &g
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, baseConfig())
			// A honeypot message, then copies in three channels: neither check may act.
			msgs := []discord.Message{
				message(1, honeypotCh, spamText),
				message(2, chanA, spamText),
				message(3, chanB, spamText),
				message(4, chanC, spamText),
			}
			for i := range msgs {
				tt.modify(&msgs[i])
				h.send(msgs[i])
			}
			if calls := h.rest.Methods(); len(calls) != 0 {
				t.Errorf("REST calls = %v, want none", calls)
			}
			if hits := h.hits(t); len(hits) != 0 {
				t.Errorf("hits = %+v, want none", hits)
			}
			if n := h.logs.errors(); n != 0 {
				t.Errorf("%d error logs", n)
			}
		})
	}
}

func TestMemberWithoutMemberDataIsChecked(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	m := message(1, honeypotCh, spamText)
	m.Member = nil
	h.send(m)
	if got := h.rest.Methods(); !slices.Equal(got, []string{"AddBan", "CreateMessage"}) {
		t.Errorf("REST calls = %v", got)
	}
}

func TestHoneypotOff(t *testing.T) {
	t.Parallel()
	cfg := baseConfig()
	cfg.HoneypotChannel = 0
	h := newHarness(t, cfg)
	h.send(message(1, honeypotCh, spamText))
	if calls := h.rest.Methods(); len(calls) != 0 {
		t.Errorf("REST calls = %v, want none", calls)
	}
	if hits := h.hits(t); len(hits) != 0 {
		t.Errorf("hits = %+v, want none", hits)
	}
}

func TestHoneypotMessageSkipsDuplicateDetector(t *testing.T) {
	t.Parallel()
	cfg := baseConfig()
	cfg.Dup.Channels = 2
	h := newHarness(t, cfg)
	h.send(message(1, chanA, spamText))
	h.send(message(2, honeypotCh, spamText))
	h.send(message(3, chanB, spamText))

	// The honeypot copy bans but isn't counted: the copy in chanB is only the second channel.
	want := []string{"AddBan", "CreateMessage", "UpdateMember", "DeleteMessage", "DeleteMessage", "CreateMessage"}
	if got := h.rest.Methods(); !slices.Equal(got, want) {
		t.Errorf("REST calls = %v, want %v", got, want)
	}
	for _, c := range h.rest.Calls() {
		if c.Method == discordtest.MethodDeleteMessage && c.ChannelID == honeypotCh {
			t.Errorf("deleted the honeypot copy: %+v", c)
		}
	}
}
