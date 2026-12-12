package logpost_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/logpost"
)

// fixedClock is the tests' clock: a fixed time.
func fixedClock() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

func embeds(n int) []discord.Embed {
	out := make([]discord.Embed, n)
	for i := range out {
		out[i] = discord.Embed{Title: string(rune('a' + i))}
	}
	return out
}

func TestEnqueue(t *testing.T) {
	t.Parallel()
	role := snowflake.ID(9)
	tests := []struct {
		name    string
		channel snowflake.ID
		post    logpost.Post
		want    []discord.MessageCreate // files are checked by count
	}{
		{name: "log off", channel: 0, post: logpost.Post{Embeds: embeds(1)}},
		{name: "empty post", channel: 5, post: logpost.Post{}},
		{
			name: "embeds, no pings", channel: 5, post: logpost.Post{Embeds: embeds(3)},
			want: []discord.MessageCreate{{Embeds: embeds(3), AllowedMentions: &discord.AllowedMentions{}}},
		},
		{
			name: "split at ten embeds", channel: 5, post: logpost.Post{Content: "c", Embeds: embeds(12)},
			want: []discord.MessageCreate{
				{Content: "c", Embeds: embeds(12)[:10], AllowedMentions: &discord.AllowedMentions{}},
				{Embeds: embeds(12)[10:], AllowedMentions: &discord.AllowedMentions{}},
			},
		},
		{
			name: "content and mentions kept", channel: 5,
			post: logpost.Post{
				Content: "<@&9>", Embeds: embeds(1),
				AllowedMentions: &discord.AllowedMentions{Roles: []snowflake.ID{role}},
			},
			want: []discord.MessageCreate{{
				Content: "<@&9>", Embeds: embeds(1), AllowedMentions: &discord.AllowedMentions{Roles: []snowflake.ID{role}},
			}},
		},
		{
			name: "file only", channel: 5,
			post: logpost.Post{Files: []*discord.File{discord.NewFile("a.txt", "", strings.NewReader("x"))}},
			want: []discord.MessageCreate{{AllowedMentions: &discord.AllowedMentions{}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &discordtest.Rest{}
			p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
			p.Enqueue(t.Context(), tt.channel, tt.post)
			p.Flush(t.Context())
			created := r.Created()
			if len(created) != len(tt.want) {
				t.Fatalf("sent %d messages, want %d", len(created), len(tt.want))
			}
			for i, c := range created {
				if c.ChannelID != tt.channel {
					t.Errorf("message %d in channel %d, want %d", i, c.ChannelID, tt.channel)
				}
				got := *c.Message
				wantFiles := 0
				if i == 0 {
					wantFiles = len(tt.post.Files)
				}
				if len(got.Files) != wantFiles {
					t.Errorf("message %d has %d files, want %d", i, len(got.Files), wantFiles)
				}
				got.Files = nil
				if !reflect.DeepEqual(got, tt.want[i]) {
					t.Errorf("message %d:\n got %+v\nwant %+v", i, got, tt.want[i])
				}
			}
		})
	}
}

func TestEnqueueFailures(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	r.FailWhere(discordtest.MethodCreateMessage, errors.New("boom"), func(c discordtest.Call) bool {
		return c.Message.Embeds[0].Title == "a"
	})
	var logs strings.Builder
	var posted []snowflake.ID
	p := logpost.New(r, fixedClock, slog.New(slog.NewTextHandler(&logs, nil)))
	p.Enqueue(t.Context(), 5, logpost.Post{
		Embeds:   embeds(11),
		OnPosted: func(_ context.Context, id snowflake.ID) { posted = append(posted, id) },
	})
	p.Flush(t.Context())

	// The first message fails and is logged; the second still goes out. OnPosted is only for
	// the first message, so it isn't called.
	if n := len(r.Created()); n != 2 {
		t.Errorf("sent %d messages, want 2", n)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "channel=5") {
		t.Errorf("logs = %q, want an error naming the channel", logs.String())
	}
	if len(posted) != 0 {
		t.Errorf("OnPosted called with %v", posted)
	}
}

func TestOnPosted(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	var posted []snowflake.ID
	p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
	p.Enqueue(t.Context(), 5, logpost.Post{
		Embeds:   embeds(1),
		OnPosted: func(_ context.Context, id snowflake.ID) { posted = append(posted, id) },
	})
	p.Flush(t.Context())
	if len(posted) != 1 || posted[0] == 0 {
		t.Errorf("OnPosted got %v, want the message ID", posted)
	}
}

func embedOf(desc string) discord.Embed { return discord.Embed{Description: desc} }

// counted is an embed of 3100 characters, each part needed to pass 3000: two don't fit one
// message unless a part goes uncounted.
func counted() discord.Embed {
	return discord.Embed{
		Title:  strings.Repeat("t", 100),
		Fields: []discord.EmbedField{{Name: strings.Repeat("n", 500), Value: strings.Repeat("v", 1000)}},
		Footer: &discord.EmbedFooter{Text: strings.Repeat("f", 750)},
		Author: &discord.EmbedAuthor{Name: strings.Repeat("a", 750)},
	}
}

func TestCoalesce(t *testing.T) {
	t.Parallel()
	one := func(title string) logpost.Post { return logpost.Post{Embeds: []discord.Embed{{Title: title}}} }
	long := strings.Repeat("x", 3500)
	tests := []struct {
		name  string
		posts []logpost.Post
		want  []int // embeds per message, in order
	}{
		{name: "single posts merge", posts: []logpost.Post{one("a"), one("b"), one("c")}, want: []int{3}},
		{
			name:  "ten per message",
			posts: []logpost.Post{one("1"), one("2"), one("3"), one("4"), one("5"), one("6"), one("7"), one("8"), one("9"), one("10"), one("11"), one("12")},
			want:  []int{10, 2},
		},
		{
			name:  "a post isn't split to fill a message",
			posts: []logpost.Post{{Embeds: embeds(4)}, {Embeds: embeds(7)}},
			want:  []int{4, 7},
		},
		{
			name:  "a post over ten embeds stays on its own",
			posts: []logpost.Post{{Embeds: embeds(12)}, one("a")},
			want:  []int{10, 2, 1},
		},
		{
			name:  "content breaks the run",
			posts: []logpost.Post{one("a"), {Content: "c", Embeds: embeds(1)}, one("b"), one("c")},
			want:  []int{1, 1, 2},
		},
		{
			name: "mentions, files and OnPosted get their own message",
			posts: []logpost.Post{
				one("a"),
				{Embeds: embeds(1), AllowedMentions: &discord.AllowedMentions{}},
				{Embeds: embeds(1), Files: []*discord.File{discord.NewFile("f.txt", "", strings.NewReader("x"))}},
				{Embeds: embeds(1), OnPosted: func(context.Context, snowflake.ID) {}},
				one("b"),
			},
			want: []int{1, 1, 1, 1, 1},
		},
		{
			name:  "fields, footer and author count towards 6000",
			posts: []logpost.Post{{Embeds: []discord.Embed{counted()}}, {Embeds: []discord.Embed{counted()}}},
			want:  []int{1, 1},
		},
		{
			name:  "6000 characters per message",
			posts: []logpost.Post{{Embeds: []discord.Embed{embedOf(long)}}, {Embeds: []discord.Embed{embedOf(long)}}, one("a")},
			want:  []int{1, 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &discordtest.Rest{}
			p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
			var all []discord.Embed
			for _, post := range tt.posts {
				all = append(all, post.Embeds...)
				p.Enqueue(t.Context(), 5, post)
			}
			p.Flush(t.Context())

			created := r.Created()
			got := make([]int, 0, len(created))
			var sent []discord.Embed
			for _, c := range created {
				got = append(got, len(c.Message.Embeds))
				sent = append(sent, c.Message.Embeds...)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("embeds per message = %v, want %v", got, tt.want)
			}
			if !reflect.DeepEqual(sent, all) {
				t.Error("embeds sent out of order or changed")
			}
		})
	}
}

func TestChannelsAreSeparate(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
	p.Enqueue(t.Context(), 7, logpost.Post{Embeds: embeds(1)})
	p.Enqueue(t.Context(), 5, logpost.Post{Embeds: embeds(1)})
	p.Enqueue(t.Context(), 7, logpost.Post{Embeds: embeds(1)})
	p.Flush(t.Context())
	created := r.Created()
	if len(created) != 2 || created[0].ChannelID != 7 || len(created[0].Message.Embeds) != 2 || created[1].ChannelID != 5 {
		t.Errorf("created = %+v, want two embeds in 7, then one in 5", created)
	}
}

func TestQueueLimit(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	var logs strings.Builder
	p := logpost.New(r, fixedClock, slog.New(slog.NewTextHandler(&logs, nil)))
	for range 1005 {
		p.Enqueue(t.Context(), 5, logpost.Post{Embeds: embeds(1)})
	}
	if h := p.Health(t.Context()); field(h, "Dropped posts") != "5" || h.Detail != "dropping posts: queue full" {
		t.Errorf("health = %+v, want 5 dropped, queue full", h)
	}
	// One warning for the first drop; the other four wait for the minute to pass.
	if n := strings.Count(logs.String(), "log posts dropped"); n != 1 {
		t.Errorf("%d drop warnings, want 1: %s", n, logs.String())
	}
	p.Flush(t.Context())
	n := 0
	for _, c := range r.Created() {
		n += len(c.Message.Embeds)
	}
	if n != 1000 {
		t.Errorf("sent %d posts, want the 1000 queued", n)
	}
}

// TestEnqueueAfterCtxEnded: a cancelled context (shutdown) refuses the post; an expired
// deadline (a handler whose ban waited out its timeout) still sends its alert.
func TestEnqueueAfterCtxEnded(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	p.Enqueue(cancelled, 5, logpost.Post{Content: "cancelled"})
	expired, cancel2 := context.WithDeadline(t.Context(), fixedClock().Add(-time.Hour))
	defer cancel2()
	p.Enqueue(expired, 5, logpost.Post{Content: "ban failed"})
	p.Flush(t.Context())
	if c := r.Created(); len(c) != 1 || c[0].Message.Content != "ban failed" {
		t.Errorf("sent %+v, want only the post whose deadline expired", c)
	}
	h := p.Health(t.Context())
	if got := field(h, "Dropped posts"); got != "1" || h.Detail != "dropping posts: context cancelled" {
		t.Errorf("health = %+v, want one drop for the cancelled context", h)
	}
}

// TestOnPostedPanics: a panic in OnPosted is counted as a failed message and logged with its
// stack; the sender carries on with the next post.
func TestOnPostedPanics(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	var logs strings.Builder
	p := logpost.New(r, fixedClock, slog.New(slog.NewTextHandler(&logs, nil)))
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "a", OnPosted: func(context.Context, snowflake.ID) { panic("boom") }}) //nolint:forbidigo // the panic under test
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "b"})
	p.Flush(t.Context())
	if n := len(r.Created()); n != 2 {
		t.Errorf("sent %d messages, want both", n)
	}
	h := p.Health(t.Context())
	if field(h, "Failed messages") != "1" || field(h, "Sent messages") != "1" {
		t.Errorf("health = %+v, want one failed and one sent", h)
	}
	if !strings.Contains(logs.String(), "post log panicked") || !strings.Contains(logs.String(), "stack=") {
		t.Errorf("logs = %s, want the panic with its stack", logs.String())
	}
}

// TestJobAndClose runs the send job like the host does: posts go out on its senders, posts
// enqueued after its context ended are still accepted, and Close sends them.
func TestJobAndClose(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
	jobs := p.Jobs()
	if len(jobs) != 1 || jobs[0].Name != "send" {
		t.Fatalf("jobs = %+v", jobs)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- jobs[0].Run(ctx) }()
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "before"})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v", err)
	}
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "after"})

	if err := p.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "closed"})
	created := r.Created()
	got := make([]string, 0, len(created))
	for _, c := range created {
		if !c.HasDeadline || c.CtxDone {
			t.Errorf("message %q sent with deadline %v, ended context %v", c.Message.Content, c.HasDeadline, c.CtxDone)
		}
		got = append(got, c.Message.Content)
	}
	if !reflect.DeepEqual(got, []string{"before", "after"}) {
		t.Errorf("sent %q, want before and after", got)
	}
	if d := field(p.Health(t.Context()), "Dropped posts"); d != "1" {
		t.Errorf("dropped = %s, want the post after Close", d)
	}
}

func TestCloseWithoutJob(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "x"})
	if err := p.Close(t.Context()); err != nil || len(r.Created()) != 1 {
		t.Errorf("Close = %v after %d messages, want nil after one", err, len(r.Created()))
	}
	if err := p.Close(t.Context()); err != nil {
		t.Errorf("second Close = %v", err)
	}
}

func TestCloseDeadline(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	started := r.Block(discordtest.MethodCreateMessage)
	var logs strings.Builder
	p := logpost.New(r, fixedClock, slog.New(slog.NewTextHandler(&logs, nil)))
	jobCtx, cancelJob := context.WithCancel(t.Context())
	jobDone := make(chan struct{})
	go func() {
		defer close(jobDone)
		if err := p.Jobs()[0].Run(jobCtx); err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	defer func() {
		cancelJob()
		<-jobDone
	}()
	for _, c := range []string{"a", "b", "c"} {
		p.Enqueue(t.Context(), 5, logpost.Post{Content: c})
	}
	<-started // "a" is being sent; "b" and "c" are queued

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := p.Close(ctx)
	// "b" and "c" were queued; "a" was being sent when the deadline cut it.
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "3 log posts discarded") {
		t.Errorf("Close = %v, want the deadline and three discarded", err)
	}
	if !strings.Contains(logs.String(), "shutdown discarded log posts") {
		t.Errorf("logs = %s, want the discard logged", logs.String())
	}
}

func TestHealth(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	now := fixedClock()
	p := logpost.New(r, func() time.Time { return now }, slog.New(slog.DiscardHandler))

	if h := p.Health(t.Context()); h.State != core.StateOK || h.Detail != "" {
		t.Errorf("fresh: %+v", h)
	}
	r.FailWhere(discordtest.MethodCreateMessage, errors.New("boom"), func(c discordtest.Call) bool {
		return c.Message.Content == "fail"
	})
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "fail"})
	p.Flush(t.Context())
	if h := p.Health(t.Context()); h.State != core.StateDegraded || h.Detail != "last message failed: boom" ||
		field(h, "Failed messages") != "1" {
		t.Errorf("after a failure: %+v", h)
	}
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "ok"})
	if h := p.Health(t.Context()); field(h, "Queued posts") != "1" {
		t.Errorf("queued: %+v", h)
	}
	p.Flush(t.Context())
	if h := p.Health(t.Context()); h.State != core.StateOK || field(h, "Sent messages") != "1" {
		t.Errorf("after a success: %+v", h)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p.Enqueue(ctx, 5, logpost.Post{Content: "dropped"})
	if h := p.Health(t.Context()); h.State != core.StateDegraded || h.Detail != "dropping posts: context cancelled" {
		t.Errorf("after a drop: %+v", h)
	}
	now = now.Add(time.Minute)
	if h := p.Health(t.Context()); h.State != core.StateOK {
		t.Errorf("a minute after the drop: %+v", h)
	}
}

func field(h core.Health, name string) string {
	for _, f := range h.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}

// TestEnqueueEdit: an edit waits behind the posts queued before it, is never coalesced with
// them, is built when it is sent and pings nobody unless it says so.
func TestEnqueueEdit(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
	state := "queued"
	p.Enqueue(t.Context(), 5, logpost.Post{Embeds: embeds(1)})
	p.EnqueueEdit(t.Context(), 5, logpost.Edit{MessageID: 77, Update: func(context.Context) (discord.MessageUpdate, error) {
		return discord.NewMessageUpdate().WithContent(state), nil
	}})
	p.Enqueue(t.Context(), 5, logpost.Post{Embeds: embeds(1)})
	state = "sent"
	p.Flush(t.Context())

	if got, want := r.Methods(), []string{"CreateMessage", "UpdateMessage", "CreateMessage"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	u := r.Updated()[0]
	if u.ChannelID != 5 || u.MessageID != 77 || !u.HasDeadline {
		t.Errorf("edit = %+v, want message 77 in channel 5 with a deadline", u)
	}
	if u.Update.Content == nil || *u.Update.Content != "sent" {
		t.Errorf("edit content = %v, want the state when it was sent", u.Update.Content)
	}
	if !reflect.DeepEqual(u.Update.AllowedMentions, &discord.AllowedMentions{}) {
		t.Errorf("allowed mentions = %+v, want none", u.Update.AllowedMentions)
	}
}

func TestEnqueueEditDropped(t *testing.T) {
	t.Parallel()
	update := func(context.Context) (discord.MessageUpdate, error) { return discord.NewMessageUpdate(), nil }
	for _, tt := range []struct {
		name    string
		channel snowflake.ID
		edit    logpost.Edit
	}{
		{"log off", 0, logpost.Edit{MessageID: 1, Update: update}},
		{"no message", 5, logpost.Edit{Update: update}},
		{"no update", 5, logpost.Edit{MessageID: 1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &discordtest.Rest{}
			p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
			p.EnqueueEdit(t.Context(), tt.channel, tt.edit)
			p.Flush(t.Context())
			if calls := r.Methods(); len(calls) != 0 {
				t.Errorf("calls = %v, want none", calls)
			}
			if h := p.Health(t.Context()); h.State != core.StateOK || h.Fields[1].Value != "0" {
				t.Errorf("health = %+v, want OK with nothing dropped", h)
			}
		})
	}
}

// TestEditFailures: an edit that can't be built is skipped, one that fails or panics is
// logged, and each counts as a failed message; the posts behind them still go out.
func TestEditFailures(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	r.FailWhere(discordtest.MethodUpdateMessage, errors.New("404 Unknown Message"), func(c discordtest.Call) bool {
		return c.MessageID == 2
	})
	var logs strings.Builder
	p := logpost.New(r, fixedClock, slog.New(slog.NewTextHandler(&logs, nil)))
	p.EnqueueEdit(t.Context(), 5, logpost.Edit{MessageID: 1, Update: func(context.Context) (discord.MessageUpdate, error) {
		return discord.MessageUpdate{}, errors.New("no such case")
	}})
	p.EnqueueEdit(t.Context(), 5, logpost.Edit{MessageID: 2, Update: func(context.Context) (discord.MessageUpdate, error) {
		return discord.NewMessageUpdate().WithContent("x"), nil
	}})
	p.EnqueueEdit(t.Context(), 5, logpost.Edit{MessageID: 3, Update: func(context.Context) (discord.MessageUpdate, error) {
		panic("boom") //nolint:forbidigo // the panic under test
	}})
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "after"})
	p.Flush(t.Context())

	if got, want := r.Methods(), []string{"UpdateMessage", "CreateMessage"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	for _, msg := range []string{"build log edit", "edit log", "edit log panicked"} {
		if !strings.Contains(logs.String(), `msg="`+msg+`"`) {
			t.Errorf("no %q record in:\n%s", msg, logs.String())
		}
	}
	h := p.Health(t.Context())
	if h.Fields[2].Value != "1" || h.Fields[3].Value != "3" {
		t.Errorf("health fields = %+v, want 1 sent and 3 failed", h.Fields)
	}
}

// TestEditGone: Discord's Unknown Message runs OnGone and is logged, but is no failure.
func TestEditGone(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	r.Fail(discordtest.MethodUpdateMessage, &rest.Error{Code: rest.JSONErrorCodeUnknownMessage, Message: "Unknown Message"})
	var logs strings.Builder
	p := logpost.New(r, fixedClock, slog.New(slog.NewTextHandler(&logs, nil)))
	gone := 0
	p.EnqueueEdit(t.Context(), 5, logpost.Edit{
		MessageID: 7,
		Update:    func(context.Context) (discord.MessageUpdate, error) { return discord.NewMessageUpdate(), nil },
		OnGone:    func(context.Context) { gone++ },
	})
	p.Flush(t.Context())
	if gone != 1 {
		t.Errorf("OnGone ran %d times, want 1", gone)
	}
	if !strings.Contains(logs.String(), `level=WARN msg="edit log: message gone"`) {
		t.Errorf("no warning in:\n%s", logs.String())
	}
	if h := p.Health(t.Context()); h.State != core.StateOK || h.Fields[3].Value != "0" {
		t.Errorf("health = %+v, want OK with no failed message", h)
	}
}

// TestFollowUpWhileClosing: a post's OnPosted may queue a follow-up while Close drains; the
// drain sends it. Other posts offered after Close are dropped.
func TestFollowUpWhileClosing(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	p := logpost.New(r, fixedClock, slog.New(slog.DiscardHandler))
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "first", OnPosted: func(ctx context.Context, id snowflake.ID) {
		p.EnqueueEdit(ctx, 5, logpost.Edit{MessageID: id, Update: func(context.Context) (discord.MessageUpdate, error) {
			return discord.NewMessageUpdate().WithContent("edited"), nil
		}})
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	p.Enqueue(t.Context(), 5, logpost.Post{Content: "late"})
	if got, want := r.Methods(), []string{"CreateMessage", "UpdateMessage"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
}
