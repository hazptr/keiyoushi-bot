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
	dupText   = "join my server at example.com now"
	dupReason = "Anti-spam: same message in 3 channels within 1m0s"
)

func TestDuplicates(t *testing.T) {
	t.Parallel()
	errRest := errors.New("500 Internal Server Error")
	ids := []snowflake.ID{messageID(1), messageID(2), messageID(3)}
	tests := []struct {
		name       string
		shadow     bool
		noRole     bool
		noAlert    bool
		fail       func(r *discordtest.Rest)
		reject     string
		wantCalls  []string
		wantErrors string // the alert's Errors field
		wantCase   bool
		wantErrs   bool // error-level log records
	}{
		{
			name:      "live",
			wantCalls: []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantCase:  true,
		},
		{
			name: "shadow", shadow: true,
			wantCalls: []string{"CreateMessage"},
		},
		{
			name: "no alert role", noRole: true,
			wantCalls: []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantCase:  true,
		},
		{
			name: "no alert channel", noAlert: true,
			wantCalls: []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage"},
			wantCase:  true,
		},
		{
			// The copies are still deleted; the title still says timed out (slice-1 behaviour).
			name:       "timeout fails",
			fail:       func(r *discordtest.Rest) { r.Fail(discordtest.MethodUpdateMember, errRest) },
			wantCalls:  []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantErrors: "timeout: " + errRest.Error(),
		},
		{
			name: "one delete fails",
			fail: func(r *discordtest.Rest) {
				r.FailWhere(discordtest.MethodDeleteMessage, errRest, func(c discordtest.Call) bool { return c.MessageID == ids[1] })
			},
			wantCalls:  []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantErrors: fmt.Sprintf("delete %d: %v", ids[1], errRest),
			wantCase:   true,
		},
		{
			name: "everything fails",
			fail: func(r *discordtest.Rest) {
				r.Fail(discordtest.MethodUpdateMember, errRest)
				r.Fail(discordtest.MethodDeleteMessage, errRest)
			},
			wantCalls: []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantErrors: fmt.Sprintf("timeout: %v\ndelete %d: %v\ndelete %d: %v\ndelete %d: %v",
				errRest, ids[0], errRest, ids[1], errRest, ids[2], errRest),
		},
		{
			name:      "alert post fails",
			fail:      func(r *discordtest.Rest) { r.Fail(discordtest.MethodCreateMessage, errRest) },
			wantCalls: []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantCase:  true, wantErrs: true,
		},
		{
			name: "case insert fails", reject: "cases",
			wantCalls: []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantErrs:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			cfg.Shadow = tt.shadow
			if tt.noRole {
				cfg.AlertRoleID = 0
			}
			if tt.noAlert {
				cfg.AlertChannel = 0
			}
			h := newHarness(t, cfg)
			if tt.fail != nil {
				tt.fail(h.rest)
			}
			if tt.reject != "" {
				h.rejectWrites(t, tt.reject)
			}

			h.send(message(1, chanA, dupText))
			h.send(message(2, chanB, dupText))
			if calls := h.rest.Methods(); len(calls) != 0 {
				t.Fatalf("REST calls before the third channel: %v", calls)
			}
			from := time.Now()
			h.send(message(3, chanC, dupText))
			to := time.Now()

			if got := h.rest.Methods(); !slices.Equal(got, tt.wantCalls) {
				t.Fatalf("REST calls = %v, want %v", got, tt.wantCalls)
			}
			if got := h.logs.errors() > 0; got != tt.wantErrs {
				t.Errorf("error logs = %d, want any: %v", h.logs.errors(), tt.wantErrs)
			}
			until := checkDuplicateActions(t, h, ids, from, to)

			checkTimeoutCase(t, h, tt.wantCase, until)
			if hits := h.hits(t); len(hits) != 0 {
				t.Errorf("hits = %+v, want none", hits)
			}

			if tt.noAlert {
				return
			}
			title, color := "Anti-spam: cross-channel duplicates, timed out", colorOrange
			content, mentions := fmt.Sprintf("<@&%d>", alertRole), &discord.AllowedMentions{Roles: []snowflake.ID{alertRole}}
			if tt.shadow {
				title, color = "[shadow] Anti-spam: would time out and delete copies", colorGrey
			}
			if tt.shadow || tt.noRole {
				content, mentions = "", &discord.AllowedMentions{}
			}
			want := discord.NewEmbed().
				WithTitle(title).
				WithColor(color).
				WithDescription(fmt.Sprintf("<@%d> spam_bot (`%d`)\n```\n%s\n```", userID, userID, dupText)).
				AddField("Channels", fmt.Sprintf("<#%d> <#%d> <#%d> ", chanA, chanB, chanC), false).
				AddField("Copies", "3", true).
				AddField("Timeout", "10m0s", true)
			if tt.wantErrors != "" {
				want = want.AddField("Errors", tt.wantErrors, false)
			}
			checkAlert(t, h, want, content, mentions, from, to)
		})
	}
}

// checkTimeoutCase checks the timeout case, if one is wanted, against the timeout's end.
func checkTimeoutCase(tb testing.TB, h *harness, wantCase bool, until *time.Time) {
	tb.Helper()
	cases := h.cases(tb)
	if !wantCase {
		if len(cases) != 0 {
			tb.Errorf("cases = %+v, want none", cases)
		}
		return
	}
	if len(cases) != 1 {
		tb.Fatalf("cases = %+v, want one", cases)
	}
	got := cases[0]
	if got.ExpiresAt == nil || until == nil || !got.ExpiresAt.Equal(until.Truncate(time.Microsecond)) {
		tb.Errorf("case expires at %v, want the timeout's end %v", got.ExpiresAt, until)
	}
	got.ExpiresAt = nil
	want := caseRow{
		ID: got.ID, Number: 1, Action: "timeout", TargetID: int64(userID), ModeratorID: int64(discordtest.SelfID),
		Reason: strPtr(dupReason), Source: "antispam", Active: true, Extra: "{}",
	}
	if !reflect.DeepEqual(got, want) {
		tb.Errorf("case:\n got %+v\nwant %+v", got, want)
	}
}

// checkDuplicateActions checks the timeout and deletes made, and returns the timeout's end
// (nil without a timeout call).
func checkDuplicateActions(tb testing.TB, h *harness, ids []snowflake.ID, from, to time.Time) *time.Time {
	tb.Helper()
	var (
		until   *time.Time
		deleted []snowflake.ID
	)
	for _, c := range h.rest.Calls() {
		if !c.HasDeadline {
			tb.Errorf("%s without a deadline", c.Method)
		}
		switch c.Method {
		case discordtest.MethodUpdateMember:
			if c.GuildID != guildID || c.UserID != userID || c.Reason != dupReason {
				tb.Errorf("timeout = %+v", c)
			}
			want := discord.MemberUpdate{CommunicationDisabledUntil: c.Member.CommunicationDisabledUntil}
			if !reflect.DeepEqual(*c.Member, want) {
				tb.Errorf("member update sets more than the timeout: %+v", *c.Member)
			}
			until = c.Member.CommunicationDisabledUntil.Value
			if !c.Member.CommunicationDisabledUntil.OK || until == nil ||
				until.Before(from.Add(10*time.Minute)) || until.After(to.Add(10*time.Minute)) {
				tb.Errorf("timeout until %v, want 10 minutes from the trigger", until)
			}
		case discordtest.MethodDeleteMessage:
			if c.Reason != dupReason {
				tb.Errorf("delete reason = %q", c.Reason)
			}
			deleted = append(deleted, c.MessageID)
			if want := []snowflake.ID{chanA, chanB, chanC}[len(deleted)-1]; c.ChannelID != want {
				tb.Errorf("deleted %d in channel %d, want %d", c.MessageID, c.ChannelID, want)
			}
		}
	}
	if len(deleted) > 0 && !slices.Equal(deleted, ids) {
		tb.Errorf("deleted %v, want %v", deleted, ids)
	}
	return until
}

func TestDuplicateKeys(t *testing.T) {
	t.Parallel()
	w, ht := 64, 64
	img := func(id snowflake.ID, name string) discord.Attachment {
		ct := "image/png"
		return discord.Attachment{
			ID: id, Filename: name, URL: "https://cdn.example/" + name, Size: 4096,
			ContentType: &ct, Width: &w, Height: &ht, Placeholder: "abcd",
		}
	}
	tests := []struct {
		name    string
		minText int
		msgs    func() []discord.Message
		want    bool
	}{
		{
			name: "same text, varied case and spacing",
			msgs: func() []discord.Message {
				return []discord.Message{
					message(1, chanA, dupText), message(2, chanB, "JOIN my  server at example.com now"),
					message(3, chanC, "join my server at example.com now\u200b"),
				}
			},
			want: true,
		},
		{
			name: "text below the minimum length",
			msgs: func() []discord.Message {
				return []discord.Message{message(1, chanA, "hi all"), message(2, chanB, "hi all"), message(3, chanC, "hi all")}
			},
		},
		{
			name: "same image under other names, no text",
			msgs: func() []discord.Message {
				out := []discord.Message{message(1, chanA, ""), message(2, chanB, ""), message(3, chanC, "")}
				for i := range out {
					out[i].Attachments = []discord.Attachment{img(snowflake.ID(600+i), fmt.Sprintf("x%d.png", i))}
				}
				return out
			},
			want: true,
		},
		{
			name: "two channels only",
			msgs: func() []discord.Message {
				return []discord.Message{message(1, chanA, dupText), message(2, chanB, dupText), message(3, chanA, dupText)}
			},
		},
		{
			name: "outside the window",
			msgs: func() []discord.Message {
				return []discord.Message{message(1, chanA, dupText), message(2, chanB, dupText), message(62, chanC, dupText)}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, baseConfig())
			for _, m := range tt.msgs() {
				h.send(m)
			}
			triggered := slices.Contains(h.rest.Methods(), discordtest.MethodUpdateMember)
			if triggered != tt.want {
				t.Errorf("triggered = %v, want %v (calls %v)", triggered, tt.want, h.rest.Methods())
			}
		})
	}
}

func TestDuplicateRepeatsAndReset(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	h.send(message(1, chanA, dupText))
	h.send(message(2, chanA, dupText))
	h.send(message(3, chanB, dupText))
	h.send(message(4, chanC, dupText))

	// Every copy is deleted, the repeat in chanA too, and the alert counts four.
	var deleted []snowflake.ID
	for _, c := range h.rest.Calls() {
		if c.Method == discordtest.MethodDeleteMessage {
			deleted = append(deleted, c.MessageID)
		}
	}
	if want := []snowflake.ID{messageID(1), messageID(2), messageID(3), messageID(4)}; !slices.Equal(deleted, want) {
		t.Errorf("deleted %v, want %v", deleted, want)
	}
	created := h.rest.Created()
	if len(created) != 1 || created[0].Message.Embeds[0].Fields[1].Value != "4" ||
		created[0].Message.Embeds[0].Fields[0].Value != fmt.Sprintf("<#%d> <#%d> <#%d> ", chanA, chanB, chanC) {
		t.Fatalf("alert = %+v", created)
	}

	// The history is cleared on a trigger: later copies start a new run.
	before := len(h.rest.Calls())
	h.send(message(5, chanA, dupText))
	h.send(message(6, chanB, dupText))
	if got := h.rest.Methods()[before:]; len(got) != 0 {
		t.Errorf("calls after the trigger = %v, want none", got)
	}
	h.send(message(7, chanC, dupText))
	if got := h.rest.Methods()[before:]; !slices.Contains(got, discordtest.MethodUpdateMember) {
		t.Errorf("a new run of three channels didn't trigger: %v", got)
	}
	if cases := h.cases(t); len(cases) != 2 || cases[1].Number != 2 {
		t.Errorf("cases = %+v, want two", cases)
	}
}
