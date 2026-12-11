package logpost_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/logpost"
)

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
			logpost.New(r, slog.New(slog.DiscardHandler)).Enqueue(t.Context(), tt.channel, tt.post)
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
	p := logpost.New(r, slog.New(slog.NewTextHandler(&logs, nil)))
	p.Enqueue(t.Context(), 5, logpost.Post{
		Embeds:   embeds(11),
		OnPosted: func(_ context.Context, id snowflake.ID) { posted = append(posted, id) },
	})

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
	logpost.New(r, slog.New(slog.DiscardHandler)).Enqueue(t.Context(), 5, logpost.Post{
		Embeds:   embeds(1),
		OnPosted: func(_ context.Context, id snowflake.ID) { posted = append(posted, id) },
	})
	if len(posted) != 1 || posted[0] == 0 {
		t.Errorf("OnPosted got %v, want the message ID", posted)
	}
}
