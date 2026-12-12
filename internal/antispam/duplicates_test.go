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
	dupText       = "join my server at example.com now"
	dupReasonText = "Duplicate spam: same message in 3 channels within 1m0s"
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
		alertFails bool
		fail       func(r *discordtest.Rest)
		reject     string
		wantCalls  []string
		wantErrors string // the alert's Errors field
		wantCase   bool
		// timeoutFailed: the alert's title says so.
		timeoutFailed bool
		wantErrs      int // error-level log records (all of a message's failures are logged once)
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
			// The copies are still deleted; the title says the timeout failed.
			name:       "timeout fails",
			fail:       func(r *discordtest.Rest) { r.Fail(discordtest.MethodUpdateMember, errRest) },
			wantCalls:  []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantErrors: "timeout: " + errRest.Error(), timeoutFailed: true, wantErrs: 1,
		},
		{
			name: "one delete fails",
			fail: func(r *discordtest.Rest) {
				r.FailWhere(discordtest.MethodDeleteMessage, errRest, func(c discordtest.Call) bool { return c.MessageID == ids[1] })
			},
			wantCalls:  []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantErrors: fmt.Sprintf("delete %d: %v", ids[1], errRest),
			wantCase:   true, wantErrs: 1,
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
			timeoutFailed: true, wantErrs: 1,
		},
		{
			name: "alert post fails", alertFails: true,
			fail:      func(r *discordtest.Rest) { r.Fail(discordtest.MethodCreateMessage, errRest) },
			wantCalls: []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantCase:  true, wantErrs: 1,
		},
		{
			name: "case insert fails", reject: "cases",
			wantCalls: []string{"UpdateMember", "DeleteMessage", "DeleteMessage", "DeleteMessage", "CreateMessage"},
			wantErrs:  1,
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
			h.send(message(3, chanC, dupText))

			if got := h.rest.Methods(); !slices.Equal(got, tt.wantCalls) {
				t.Fatalf("REST calls = %v, want %v", got, tt.wantCalls)
			}
			if n := h.logs.errors(); n != tt.wantErrs {
				t.Errorf("error logs = %d, want %d", n, tt.wantErrs)
			}
			until := checkDuplicateActions(t, h, ids)

			// The alert is the case's post; once sent, the case records it.
			checkTimeoutCase(t, h, tt.wantCase, until, !tt.noAlert && !tt.alertFails)
			if hits := h.hits(t); len(hits) != 0 {
				t.Errorf("hits = %+v, want none", hits)
			}

			if tt.noAlert {
				return
			}
			title, color := "Duplicate spam: timed out", colorOrange
			content, mentions := fmt.Sprintf("<@&%d>", alertRole), &discord.AllowedMentions{Roles: []snowflake.ID{alertRole}}
			if tt.shadow {
				title, color = "Duplicate spam: timeout and deletes skipped (shadow mode)", colorGrey
			}
			if tt.timeoutFailed {
				title = "Duplicate spam: timeout failed"
			}
			if tt.shadow || tt.noRole {
				content, mentions = "", &discord.AllowedMentions{}
			}
			want := discord.NewEmbed().
				WithTitle(title).
				WithColor(color).
				WithDescription(fmt.Sprintf("<@%d> spam\\_bot (`%d`)\n```\n%s\n```", userID, userID, dupText)).
				AddField("Channels", fmt.Sprintf("<#%d> <#%d> <#%d> ", chanA, chanB, chanC), false).
				AddField("Copies", "3", true).
				AddField("Timeout", "10m0s", true)
			if tt.wantErrors != "" {
				want = want.AddField("Errors", tt.wantErrors, false)
			}
			caseTitle := ""
			if tt.wantCase {
				caseTitle = "Case 1: timeout"
			}
			checkAlert(t, h, want, caseTitle, content, mentions)
		})
	}
}

// checkTimeoutCase checks the timeout case, if one is wanted, against the timeout's end.
func checkTimeoutCase(tb testing.TB, h *harness, wantCase bool, until *time.Time, logged bool) {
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
		Reason: strPtr(dupReasonText), Source: "antispam", Active: true, Extra: "{}",
	}
	if logged {
		want.LogChannel, want.LogMessage = int64Ptr(int64(alertCh)), int64Ptr(1)
	}
	if !reflect.DeepEqual(got, want) {
		tb.Errorf("case:\n got %+v\nwant %+v", got, want)
	}
}

// checkDuplicateActions checks the timeout and deletes made, and returns the timeout's end
// (nil without a timeout call).
func checkDuplicateActions(tb testing.TB, h *harness, ids []snowflake.ID) *time.Time {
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
			if c.GuildID != guildID || c.UserID != userID || c.Reason != dupReasonText {
				tb.Errorf("timeout = %+v", c)
			}
			want := discord.MemberUpdate{CommunicationDisabledUntil: c.Member.CommunicationDisabledUntil}
			if !reflect.DeepEqual(*c.Member, want) {
				tb.Errorf("member update sets more than the timeout: %+v", *c.Member)
			}
			until = c.Member.CommunicationDisabledUntil.Value
			if !c.Member.CommunicationDisabledUntil.OK || until == nil || !until.Equal(clock().Add(10*time.Minute)) {
				tb.Errorf("timeout until %v, want 10 minutes from the trigger", until)
			}
		case discordtest.MethodDeleteMessage:
			if c.Reason != dupReasonText {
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
	if len(created) != 1 || alertOf(created[0]).Fields[1].Value != "4" ||
		alertOf(created[0]).Fields[0].Value != fmt.Sprintf("<#%d> <#%d> <#%d> ", chanA, chanB, chanC) {
		t.Fatalf("alert = %+v", created)
	}

	// Copies that arrive after the trigger, while the user is recent, are deleted on their own:
	// no new timeout, case or alert.
	before := len(h.rest.Calls())
	h.send(message(5, chanA, dupText))
	h.send(message(6, chanB, "something else entirely, long enough"))
	if got := h.rest.Calls()[before:]; len(got) != 1 || got[0].Method != discordtest.MethodDeleteMessage ||
		got[0].ChannelID != chanA || got[0].MessageID != messageID(5) || got[0].Reason != dupReasonText {
		t.Errorf("calls after the trigger = %+v, want only the delete of the late copy", got)
	}
	if cases := h.cases(t); len(cases) != 1 {
		t.Errorf("cases = %+v, want one", cases)
	}

	// Once the user is no longer recent, copies start a new run.
	h.clock.advance(recentFor + time.Second)
	before = len(h.rest.Calls())
	h.send(message(7, chanA, dupText))
	h.send(message(8, chanB, dupText))
	if got := h.rest.Methods()[before:]; len(got) != 0 {
		t.Errorf("calls in the new run's first two channels = %v, want none", got)
	}
	h.send(message(9, chanC, dupText))
	if got := h.rest.Methods()[before:]; !slices.Contains(got, discordtest.MethodUpdateMember) {
		t.Errorf("a new run of three channels didn't trigger: %v", got)
	}
	if cases := h.cases(t); len(cases) != 2 || cases[1].Number != 2 {
		t.Errorf("cases = %+v, want two", cases)
	}
}

// TestLateCopies: a late copy is deleted in live mode, with a failure logged at error level,
// and only logged in shadow mode.
func TestLateCopies(t *testing.T) {
	t.Parallel()
	errRest := errors.New("500 Internal Server Error")
	tests := []struct {
		name       string
		shadow     bool
		failLate   bool
		wantDelete bool
		wantErrs   int
	}{
		{name: "live", wantDelete: true},
		{name: "live, delete fails", failLate: true, wantDelete: true, wantErrs: 1},
		{name: "shadow", shadow: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			cfg.Shadow = tt.shadow
			h := newHarness(t, cfg)
			if tt.failLate {
				h.rest.FailWhere(discordtest.MethodDeleteMessage, errRest,
					func(c discordtest.Call) bool { return c.MessageID == messageID(4) })
			}
			h.send(message(1, chanA, dupText))
			h.send(message(2, chanB, dupText))
			h.send(message(3, chanC, dupText))
			before := len(h.rest.Calls())

			h.send(message(4, chanA, dupText))

			got := h.rest.Methods()[before:]
			if want := tt.wantDelete; want != slices.Equal(got, []string{discordtest.MethodDeleteMessage}) || (!want && len(got) != 0) {
				t.Errorf("calls for the late copy = %v, want delete %v", got, want)
			}
			if n := h.logs.errors(); n != tt.wantErrs {
				t.Errorf("error logs = %d, want %d", n, tt.wantErrs)
			}
			if n := len(h.rest.Created()); n != 1 {
				t.Errorf("alerts = %d, want only the run's", n)
			}
		})
	}
}
