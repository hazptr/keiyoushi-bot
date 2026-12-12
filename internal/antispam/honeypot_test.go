package antispam

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
)

const (
	colorRed    = 0xE74C3C
	colorOrange = 0xE67E22
	colorGrey   = 0x95A5A6

	spamText = "free nitro at example.com"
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
		// wantCaseAction is the case's action when it isn't the configured one.
		wantCaseAction Action
		wantErrs       int // error-level log records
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
			wantTitle: "Honeypot: ban failed", wantColor: colorRed, wantError: errBan.Error(), wantErrs: 1,
		},
		{
			name: "softban: ban fails, no unban", action: ActionSoftban, fail: map[string]error{"AddBan": errBan},
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: softban failed", wantColor: colorRed, wantError: errBan.Error(), wantErrs: 1,
		},
		{
			// The member stays banned: the case records the ban, and the alert says the unban failed.
			name: "softban: unban fails", action: ActionSoftban, fail: map[string]error{"DeleteBan": errBan},
			wantCalls: []string{"AddBan", "DeleteBan", "CreateMessage"},
			wantTitle: "Honeypot: banned, unban failed", wantColor: colorRed, wantError: "lift ban: " + errBan.Error(),
			wantCase: true, wantCaseAction: ActionBan, wantErrs: 1,
		},
		{
			name: "shadow ban", shadow: true, action: ActionBan,
			wantCalls: []string{"CreateMessage"},
			wantTitle: "Honeypot: ban skipped (shadow mode)", wantColor: colorGrey,
		},
		{
			name: "shadow softban", shadow: true, action: ActionSoftban,
			wantCalls: []string{"CreateMessage"},
			wantTitle: "Honeypot: softban skipped (shadow mode)", wantColor: colorGrey,
		},
		{
			name: "no alert channel", action: ActionBan, noAlert: true,
			wantCalls: []string{"AddBan"}, wantCase: true,
		},
		{
			name: "alert post fails", action: ActionBan, fail: map[string]error{"CreateMessage": errBan},
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: banned", wantColor: colorRed, wantCase: true, wantErrs: 1,
		},
		{
			name: "case insert fails", action: ActionBan, reject: "cases",
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: banned", wantColor: colorRed, wantErrs: 1,
		},
		{
			name: "hit insert fails", action: ActionBan, reject: "honeypot_hits",
			wantCalls: []string{"AddBan", "CreateMessage"},
			wantTitle: "Honeypot: banned", wantColor: colorRed, wantCase: true, wantErrs: 1,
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

			h.send(m)

			checkHoneypotCalls(t, h, tt.wantCalls, tt.action)
			if n := h.logs.errors(); n != tt.wantErrs {
				t.Errorf("error logs = %d, want %d", n, tt.wantErrs)
			}

			action := tt.action
			if tt.wantCaseAction != ActionNone {
				action = tt.wantCaseAction
			}
			// The alert is the case's post; once sent, the case records it.
			caseID := checkHoneypotCase(t, h, tt.wantCase, action, m.ID, !tt.noAlert && tt.fail["CreateMessage"] == nil)

			var wantHits []hitRow
			if tt.reject != "honeypot_hits" {
				var errText *string
				if tt.wantError != "" {
					errText = &tt.wantError
				}
				wantHits = append(wantHits, hitRow{
					GuildID: int64(guildID), UserID: int64(userID), UserTag: username, ChannelID: int64(honeypotCh),
					MessageID: int64(m.ID), Content: spamText, Attachments: "[]", Action: string(action),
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
				WithDescription(fmt.Sprintf("<@%d> spam\\_bot (`%d`) in <#%d>\n```\n%s\n```", userID, userID, honeypotCh, spamText))
			if tt.wantError != "" {
				want = want.AddField("Error", tt.wantError, false)
			}
			caseTitle := ""
			if tt.wantCase {
				caseTitle = "Case 1: " + string(action)
			}
			checkAlert(t, h, want, caseTitle, "", &discord.AllowedMentions{})
		})
	}
}

// checkHoneypotCase checks the case, if one is wanted, and returns its ID (nil without one).
func checkHoneypotCase(tb testing.TB, h *harness, wantCase bool, action Action, msgID snowflake.ID, logged bool) *int64 {
	tb.Helper()
	cases := h.cases(tb)
	if !wantCase {
		if len(cases) != 0 {
			tb.Errorf("cases = %+v, want none", cases)
		}
		return nil
	}
	if len(cases) != 1 {
		tb.Fatalf("cases = %+v, want one", cases)
	}
	want := caseRow{
		ID: cases[0].ID, Number: 1, Action: string(action), TargetID: int64(userID),
		ModeratorID: int64(discordtest.SelfID), Reason: strPtr(honeypotReason), Source: "antispam",
		Active: true, Extra: fmt.Sprintf(`{"honeypot_message_id": "%d"}`, msgID),
	}
	if logged {
		want.LogChannel, want.LogMessage = int64Ptr(int64(alertCh)), int64Ptr(1)
	}
	if !reflect.DeepEqual(cases[0], want) {
		tb.Errorf("case:\n got %+v\nwant %+v", cases[0], want)
	}
	return &cases[0].ID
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
			if act != ActionSoftban || c.GuildID != guildID || c.UserID != userID || c.Reason != "Honeypot: softban, ban lifted" {
				tb.Errorf("unban = %+v", c)
			}
		}
	}
}

// checkAlert checks the one message posted to the alert channel: the alert, after the case's
// embed titled caseTitle when the action opened a case ("" for none).
func checkAlert(tb testing.TB, h *harness, want discord.Embed, caseTitle, content string, mentions *discord.AllowedMentions) {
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
	wantEmbeds := 1
	if caseTitle != "" {
		wantEmbeds = 2
	}
	if len(c.Message.Embeds) != wantEmbeds || len(c.Files) != 0 {
		tb.Fatalf("alert has %d embeds and %d files, want %d embeds", len(c.Message.Embeds), len(c.Files), wantEmbeds)
	}
	if caseTitle != "" && c.Message.Embeds[0].Title != caseTitle {
		tb.Errorf("case embed title = %q, want %q", c.Message.Embeds[0].Title, caseTitle)
	}
	checkEmbed(tb, alertOf(c), want)
}

// alertOf is the alert embed of a posted message: its last, after the case's embed if any.
func alertOf(c discordtest.Call) discord.Embed {
	return c.Message.Embeds[len(c.Message.Embeds)-1]
}

func TestHoneypotAttachmentsAndEmptyText(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	m := message(1, honeypotCh, "")
	m.Attachments = []discord.Attachment{
		{ID: 501, Filename: "a.png", URL: "https://cdn.example/a.png", ProxyURL: "https://media.example/a.png", Size: 2048},
		{ID: 502, Filename: "b.exe", URL: "https://cdn.example/b.exe", Size: 7},
	}

	h.send(m)

	hits := h.hits(t)
	wantAtt := `[{"id": "501", "url": "https://cdn.example/a.png", "size": 2048, "filename": "a.png"}, ` +
		`{"id": "502", "url": "https://cdn.example/b.exe", "size": 7, "filename": "b.exe"}]`
	if len(hits) != 1 || hits[0].Attachments != wantAtt || hits[0].Content != "" {
		t.Errorf("hits = %+v, want attachments %s", hits, wantAtt)
	}
	want := discord.NewEmbed().
		WithTitle("Honeypot: banned").
		WithColor(colorRed).
		WithDescription(fmt.Sprintf("<@%d> spam\\_bot (`%d`) in <#%d>\n*(no text)*", userID, userID, honeypotCh)).
		AddField("Attachments", "a.png https://cdn.example/a.png\nb.exe https://cdn.example/b.exe\n", false)
	checkAlert(t, h, want, "Case 1: ban", "", &discord.AllowedMentions{})
}

// TestHoneypotBurstActsOnce: a burst of honeypot messages from one user gets one ban, case,
// hit and alert; later messages are only deleted until the user is no longer recent.
func TestHoneypotBurstActsOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	h.send(message(1, honeypotCh, spamText))
	h.send(message(2, honeypotCh, spamText))
	h.send(message(3, honeypotCh, spamText))

	want := []string{"AddBan", "CreateMessage", "DeleteMessage", "DeleteMessage"}
	if got := h.rest.Methods(); !slices.Equal(got, want) {
		t.Errorf("REST calls = %v, want %v", got, want)
	}
	if got := deletedIDs(h); !slices.Equal(got, []snowflake.ID{messageID(2), messageID(3)}) {
		t.Errorf("deleted %v, want the repeats", got)
	}
	if cases := h.cases(t); len(cases) != 1 {
		t.Errorf("cases = %+v, want one", cases)
	}
	if hits := h.hits(t); len(hits) != 1 {
		t.Errorf("hits = %+v, want one", hits)
	}

	// Once the user is no longer recent, a new honeypot message acts again, numbered on.
	h.clock.advance(recentFor + time.Second)
	before := len(h.rest.Calls())
	h.send(message(4, honeypotCh, spamText))
	if got := h.rest.Methods()[before:]; !slices.Equal(got, []string{"AddBan", "CreateMessage"}) {
		t.Errorf("REST calls after the window = %v, want a new ban and alert", got)
	}
	cases := h.cases(t)
	if len(cases) != 2 || cases[0].Number != 1 || cases[1].Number != 2 {
		t.Errorf("cases = %+v, want numbers 1 and 2", cases)
	}
}

// deletedIDs returns the messages deleted, in order.
func deletedIDs(h *harness) []snowflake.ID {
	var out []snowflake.ID
	for _, c := range h.rest.Calls() {
		if c.Method == discordtest.MethodDeleteMessage {
			out = append(out, c.MessageID)
		}
	}
	return out
}

// TestHoneypotRepeats: what happens to a recent user's further honeypot messages, which stay
// up after a softban or a failed ban: deleted in live mode, without a new action, case or
// alert; only logged in shadow mode.
func TestHoneypotRepeats(t *testing.T) {
	t.Parallel()
	errRest := errors.New("500 Internal Server Error")
	tests := []struct {
		name      string
		shadow    bool
		action    Action
		fail      func(r *discordtest.Rest)
		wantCalls []string
		wantErrs  int
	}{
		{
			name: "after a softban", action: ActionSoftban,
			wantCalls: []string{"AddBan", "DeleteBan", "CreateMessage", "DeleteMessage"},
		},
		{
			name: "after a failed ban", action: ActionBan,
			fail:      func(r *discordtest.Rest) { r.Fail(discordtest.MethodAddBan, errRest) },
			wantCalls: []string{"AddBan", "CreateMessage", "DeleteMessage"}, wantErrs: 1,
		},
		{
			name: "already removed by the ban", action: ActionBan,
			fail: func(r *discordtest.Rest) {
				r.Fail(discordtest.MethodDeleteMessage, &rest.Error{Code: rest.JSONErrorCodeUnknownMessage})
			},
			wantCalls: []string{"AddBan", "CreateMessage", "DeleteMessage"},
		},
		{
			name: "delete fails", action: ActionBan,
			fail:      func(r *discordtest.Rest) { r.Fail(discordtest.MethodDeleteMessage, errRest) },
			wantCalls: []string{"AddBan", "CreateMessage", "DeleteMessage"}, wantErrs: 1,
		},
		{
			name: "shadow", shadow: true, action: ActionBan,
			wantCalls: []string{"CreateMessage"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			cfg.Shadow, cfg.HoneypotAction = tt.shadow, tt.action
			h := newHarness(t, cfg)
			if tt.fail != nil {
				tt.fail(h.rest)
			}
			h.send(message(1, honeypotCh, spamText))
			h.send(message(2, honeypotCh, spamText))

			if got := h.rest.Methods(); !slices.Equal(got, tt.wantCalls) {
				t.Errorf("REST calls = %v, want %v", got, tt.wantCalls)
			}
			if got := deletedIDs(h); len(got) > 0 && !slices.Equal(got, []snowflake.ID{messageID(2)}) {
				t.Errorf("deleted %v, want the repeat", got)
			}
			if n := h.logs.errors(); n != tt.wantErrs {
				t.Errorf("error logs = %d, want %d", n, tt.wantErrs)
			}
			if hits := h.hits(t); len(hits) != 1 {
				t.Errorf("hits = %+v, want one", hits)
			}
		})
	}
}

// TestHoneypotConcurrentBurstActsOnce: messages of one user can run at once (an app's message
// is keyed by the app, not by the user it is attributed to); still only one of them acts.
func TestHoneypotConcurrentBurstActsOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	const n = 8
	verdicts := make(chan core.Verdict, n)
	var wg sync.WaitGroup
	for i := range n {
		ev := discordtest.GuildMessage(h.client, message(i+1, honeypotCh, spamText))
		wg.Go(func() {
			v, _ := h.svc.m.OnMessage(t.Context(), &core.Message{Event: ev})
			verdicts <- v
		})
	}
	wg.Wait()
	close(verdicts)
	h.svc.flush()

	for v := range verdicts {
		if v != core.Drop {
			t.Errorf("verdict = %v, want Drop for every message of the burst", v)
		}
	}
	count := map[string]int{}
	for _, m := range h.rest.Methods() {
		count[m]++
	}
	if count["AddBan"] != 1 || count["CreateMessage"] != 1 || count["DeleteMessage"] != n-1 {
		t.Errorf("REST calls = %v, want one ban, one alert and %d deletes", h.rest.Methods(), n-1)
	}
	if cases := h.cases(t); len(cases) != 1 {
		t.Errorf("cases = %+v, want one", cases)
	}
}

// TestHoneypotThreads: a message in a thread or forum post under the honeypot channel is in
// the honeypot; one under another channel isn't.
func TestHoneypotThreads(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		parent  snowflake.ID
		kind    discord.ChannelType
		wantBan bool
	}{
		{"thread in the honeypot", honeypotCh, discord.ChannelTypeGuildPublicThread, true},
		{"private thread in the honeypot", honeypotCh, discord.ChannelTypeGuildPrivateThread, true},
		{"thread elsewhere", chanA, discord.ChannelTypeGuildPublicThread, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, baseConfig())
			const threadID = snowflake.ID(1215000000000000044)
			addThread(t, h, threadID, tt.parent, tt.kind)
			h.send(message(1, threadID, spamText))
			banned := slices.Contains(h.rest.Methods(), discordtest.MethodAddBan)
			if banned != tt.wantBan {
				t.Errorf("banned = %v, want %v (calls %v)", banned, tt.wantBan, h.rest.Methods())
			}
		})
	}
}

// addThread caches a thread as THREAD_CREATE would.
func addThread(tb testing.TB, h *harness, id, parent snowflake.ID, kind discord.ChannelType) {
	tb.Helper()
	var th discord.GuildThread
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"id":"%d","type":%d,"guild_id":"%d","parent_id":"%d","name":"t"}`,
		id, kind, guildID, parent)), &th); err != nil {
		tb.Fatal(err)
	}
	h.client.Caches.AddChannel(th)
}

// forwarded is a forward of a message with content and attachments: its own content is empty.
func forwarded(n int, channelID snowflake.ID, content string, att ...discord.Attachment) discord.Message {
	m := message(n, channelID, "")
	m.MessageReference = &discord.MessageReference{Type: discord.MessageReferenceTypeForward}
	m.MessageSnapshots = []discord.MessageSnapshot{{Message: discord.PartialMessage{Content: content, Attachments: att}}}
	return m
}

// TestForwardedMessages: a forward is checked by the content and files it carries.
func TestForwardedMessages(t *testing.T) {
	t.Parallel()
	t.Run("duplicates", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, baseConfig())
		h.send(forwarded(1, chanA, dupText))
		h.send(message(2, chanB, dupText))
		h.send(forwarded(3, chanC, dupText))
		if !slices.Contains(h.rest.Methods(), discordtest.MethodUpdateMember) {
			t.Errorf("forwarded copies didn't trigger: %v", h.rest.Methods())
		}
	})
	t.Run("duplicate files", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, baseConfig())
		file := discord.Attachment{ID: 700, Filename: "x.zip", URL: "https://cdn.example/x.zip", Size: 99}
		for i, ch := range []snowflake.ID{chanA, chanB, chanC} {
			h.send(forwarded(i+1, ch, "", file))
		}
		if !slices.Contains(h.rest.Methods(), discordtest.MethodUpdateMember) {
			t.Errorf("forwarded files didn't trigger: %v", h.rest.Methods())
		}
	})
	t.Run("honeypot", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, baseConfig())
		h.send(forwarded(1, honeypotCh, spamText))
		hits := h.hits(t)
		if len(hits) != 1 || hits[0].Content != spamText {
			t.Fatalf("hits = %+v, want one with the forwarded text", hits)
		}
		created := h.rest.Created()
		if len(created) != 1 || !strings.Contains(alertOf(created[0]).Description, spamText) {
			t.Errorf("alert = %+v, want the forwarded text", created)
		}
	})
}

// TestAlertEscapesNames: a username can't format the alert.
func TestAlertEscapesNames(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	m := message(1, honeypotCh, spamText)
	m.Author.Username = "**big**_name"
	h.send(m)
	created := h.rest.Created()
	if len(created) != 1 {
		t.Fatalf("posted %d messages, want 1", len(created))
	}
	want := fmt.Sprintf("<@%d> \\*\\*big\\*\\*\\_name (`%d`)", userID, userID)
	if d := alertOf(created[0]).Description; !strings.HasPrefix(d, want) {
		t.Errorf("description = %q, want it to start with %q", d, want)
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
		{"owner, no member data", func(m *discord.Message) { m.Author.ID, m.Member = ownerID, nil }},
		{"staff role", func(m *discord.Message) { m.Member.RoleIDs = []snowflake.ID{plainRole, staffRole} }},
		{"administrator", func(m *discord.Message) { m.Member.RoleIDs = []snowflake.ID{plainRole, adminRole} }},
		{"exempt role", func(m *discord.Message) { m.Member.RoleIDs = []snowflake.ID{plainRole, exemptRole} }},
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

// TestCheckedMembers: moderator permissions without a staff role don't make a member staff, and
// a staff or exempt role that isn't configured exempts nobody.
func TestCheckedMembers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		modify func(c *Config)
		roles  []snowflake.ID
	}{
		{"moderator permissions", func(*Config) {}, []snowflake.ID{plainRole, modRole}},
		{"staff role not configured", func(c *Config) { c.StaffRoles = nil }, []snowflake.ID{staffRole}},
		{"exempt role not configured", func(c *Config) { c.ExemptRoles = nil }, []snowflake.ID{exemptRole}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			tt.modify(&cfg)
			h := newHarness(t, cfg)
			m := message(1, honeypotCh, spamText)
			m.Member.RoleIDs = tt.roles
			h.send(m)
			if got := h.rest.Methods(); !slices.Equal(got, []string{"AddBan", "CreateMessage"}) {
				t.Errorf("REST calls = %v, want a ban and its alert", got)
			}
		})
	}
}

// TestCacheMissNotChecked: when the cache lacks the guild or one of the sender's roles, the staff
// rule can't be applied, so the message isn't checked and a warning is logged.
func TestCacheMissNotChecked(t *testing.T) {
	t.Parallel()
	unknownRole := snowflake.ID(1215000000000000098)
	tests := []struct {
		name  string
		setup func(h *harness, m *discord.Message)
	}{
		{"guild not cached", func(h *harness, _ *discord.Message) { h.client.Caches.RemoveGuild(guildID) }},
		{"role not cached", func(_ *harness, m *discord.Message) { m.Member.RoleIDs = []snowflake.ID{plainRole, unknownRole} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, baseConfig())
			m := message(1, honeypotCh, spamText)
			tt.setup(h, &m)
			h.send(m)
			if calls := h.rest.Methods(); len(calls) != 0 {
				t.Errorf("REST calls = %v, want none", calls)
			}
			if hits := h.hits(t); len(hits) != 0 {
				t.Errorf("hits = %+v, want none", hits)
			}
			if n := h.logs.count(slog.LevelWarn); n != 1 {
				t.Errorf("warnings = %d, want 1", n)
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
