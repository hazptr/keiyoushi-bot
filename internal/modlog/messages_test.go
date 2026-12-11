package modlog

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/discordtest"
)

const (
	colorRed    = 0xE74C3C
	colorOrange = 0xE67E22
	colorYellow = 0xF1C40F
	colorGreen  = 0x2ECC71
	colorBlue   = 0x3498DB
	colorGrey   = 0x95A5A6
)

var errPost = errors.New("403 Forbidden: Missing Access")

func TestCacheOnCreate(t *testing.T) {
	t.Parallel()
	webhook := snowflake.ID(1215000000000000099)
	ct := "image/png"
	edited := sentAt(5)
	tests := []struct {
		name   string
		modify func(m *discord.Message)
		want   func(r *cachedRow)
	}{
		{"plain", func(*discord.Message) {}, func(*cachedRow) {}},
		{"created time from the ID when missing", func(m *discord.Message) { m.CreatedAt = time.Time{} }, func(*cachedRow) {}},
		{"bot", func(m *discord.Message) { m.Author.Bot = true }, func(r *cachedRow) { r.AuthorBot = true }},
		{"webhook", func(m *discord.Message) { m.WebhookID = &webhook }, func(r *cachedRow) { r.AuthorBot = true }},
		{"own message", func(m *discord.Message) { m.Author.ID = discordtest.SelfID }, func(r *cachedRow) {
			r.AuthorID = int64(discordtest.SelfID)
		}},
		{"edited", func(m *discord.Message) { m.EditedTimestamp = &edited }, func(r *cachedRow) { r.EditedAt = &edited }},
		{"forwarded", func(m *discord.Message) {
			m.Content = ""
			m.Flags = discord.MessageFlagHasSnapshot
			m.MessageSnapshots = []discord.MessageSnapshot{{Message: discord.PartialMessage{
				Content:     "hello *world*",
				Attachments: []discord.Attachment{{ID: 503, Filename: "f.png", URL: "https://cdn.example/f.png", Size: 9}},
			}}}
		}, func(r *cachedRow) {
			r.Attachments = `[{"id": "503", "url": "https://cdn.example/f.png", "size": 9, "filename": "f.png"}]`
		}},
		{"attachments", func(m *discord.Message) {
			m.Attachments = []discord.Attachment{{
				ID: 501, Filename: "a.png", URL: "https://cdn.example/a.png", ProxyURL: "https://media.example/a.png",
				Size: 2048, ContentType: &ct,
			}, {ID: 502, Filename: "b.txt", URL: "https://cdn.example/b.txt", Size: 3}}
		}, func(r *cachedRow) {
			r.Attachments = `[{"id": "501", "url": "https://cdn.example/a.png", "size": 2048, "filename": "a.png", ` +
				`"proxy_url": "https://media.example/a.png", "content_type": "image/png"}, ` +
				`{"id": "502", "url": "https://cdn.example/b.txt", "size": 3, "filename": "b.txt"}]`
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, baseConfig())
			m := message(1, chanA, "hello *world*")
			tt.modify(&m)
			h.create(m)

			want := cachedRow{
				MessageID: int64(m.ID), GuildID: int64(guildID), ChannelID: int64(chanA), AuthorID: int64(authorID),
				AuthorTag: authorName, Content: "hello *world*", Attachments: "[]", CreatedAt: sentAt(1),
			}
			tt.want(&want)
			if got := h.cached(t); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
				t.Errorf("cache:\n got %+v\nwant [%+v]", got, want)
			}
			if calls := h.rest.Methods(); len(calls) != 0 {
				t.Errorf("REST calls = %v, want none", calls)
			}
			if n := h.logs.errors(); n != 0 {
				t.Errorf("%d error logs", n)
			}
		})
	}
}

// TestNotCachedWhereNotLogged: messages in ignored and log channels are never logged, so they
// aren't cached either (review item 20).
func TestNotCachedWhereNotLogged(t *testing.T) {
	t.Parallel()
	for _, ch := range []snowflake.ID{ignoredCh, messagesLog, membersLog, updatesLog, modLog} {
		t.Run(ch.String(), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, baseConfig())
			h.create(message(1, ch, "hello"))
			edited := clock()
			cur := message(2, ch, "edited")
			cur.EditedTimestamp = &edited
			h.svc.OnEvent(discordtest.GuildMessageUpdate(h.client, cur, discord.Message{}))
			if got := h.cached(t); len(got) != 0 {
				t.Errorf("cache = %+v, want nothing", got)
			}
			checkPosts(t, h, nil)
		})
	}
}

func TestCacheWriteFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	h.breakCache(t)
	h.create(message(1, chanA, "hello"))
	if n := h.logs.errors(); n != 1 {
		t.Errorf("%d error logs, want the cache write failure once", n)
	}
	if calls := h.rest.Methods(); len(calls) != 0 {
		t.Errorf("REST calls = %v, want none", calls)
	}
}

func jumpURL(channelID, messageID snowflake.ID) string {
	return fmt.Sprintf("https://discord.com/channels/%d/%d/%d", guildID, channelID, messageID)
}

func TestEdit(t *testing.T) {
	t.Parallel()
	edited := clock().Add(-10 * time.Second)
	longAgo := sentAt(30)
	webhook := snowflake.ID(1215000000000000099)
	tests := []struct {
		name       string
		seed       bool // the message was created (and cached) first
		modify     func(m *discord.Message)
		cfg        func(c *Config)
		breakCache bool
		failPost   bool
		notCached  bool   // the channel isn't cached at all
		wantBefore string // "" = no post
		wantErrs   int    // error-level log records
	}{
		{name: "cached, text changed", seed: true, wantBefore: "```\nold text\n```"},
		{name: "cached, same text", seed: true, modify: func(m *discord.Message) { m.Content = "old text" }},
		{name: "not cached, marked edited", wantBefore: "*(not in cache)*"},
		{name: "not cached, not marked edited", modify: func(m *discord.Message) { m.EditedTimestamp = nil }},
		// A pin or an unfurl of an old message: Discord resends its old edit time (review item 7).
		{name: "not cached, edited long ago", modify: func(m *discord.Message) { m.EditedTimestamp = &longAgo }},
		{
			name: "cached, edited long ago", seed: true, modify: func(m *discord.Message) { m.EditedTimestamp = &longAgo },
			wantBefore: "```\nold text\n```",
		},
		{name: "own message", seed: true, modify: func(m *discord.Message) { m.Author.ID = discordtest.SelfID }},
		{name: "bot", seed: true, modify: func(m *discord.Message) { m.Author.Bot = true }},
		{name: "webhook", seed: true, modify: func(m *discord.Message) { m.WebhookID = &webhook }},
		{name: "ignored channel", seed: true, notCached: true, modify: func(m *discord.Message) { m.ChannelID = ignoredCh }},
		{name: "log channel", seed: true, notCached: true, modify: func(m *discord.Message) { m.ChannelID = messagesLog }},
		{name: "message log off", seed: true, cfg: func(c *Config) { c.Channels.Messages = 0 }},
		{name: "cache unavailable", breakCache: true, wantBefore: "*(not in cache)*", wantErrs: 1},
		{name: "post fails", seed: true, failPost: true, wantBefore: "```\nold text\n```", wantErrs: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			if tt.cfg != nil {
				tt.cfg(&cfg)
			}
			h := newHarness(t, cfg)
			cur := message(1, chanA, "new text")
			cur.EditedTimestamp = &edited
			if tt.modify != nil {
				tt.modify(&cur)
			}
			if tt.seed {
				old := message(1, cur.ChannelID, "old text")
				old.Author = cur.Author
				h.create(old)
			}
			if tt.breakCache {
				h.breakCache(t)
			}
			if tt.failPost {
				h.rest.Fail(discordtest.MethodCreateMessage, errPost)
			}

			h.svc.OnEvent(discordtest.GuildMessageUpdate(h.client, cur, discord.Message{}))

			var want []post
			if tt.wantBefore != "" {
				want = []post{{channel: messagesLog, embeds: []discord.Embed{discord.NewEmbed().
					WithTitle("Message edited").
					WithColor(colorYellow).
					WithDescription(fmt.Sprintf("<@%d> %s (`%d`) in <#%d> · [jump](%s)",
						authorID, authorEscaped, authorID, chanA, jumpURL(chanA, cur.ID))).
					AddField("Before", tt.wantBefore, false).
					AddField("After", "```\nnew text\n```", false).
					WithFooterText(fmt.Sprintf("Message %d", cur.ID))}}}
			}
			checkPosts(t, h, want)
			if n := h.logs.errors(); n != tt.wantErrs {
				t.Errorf("error logs = %d, want %d", n, tt.wantErrs)
			}
			if tt.breakCache {
				return
			}
			got := h.cached(t)
			if tt.notCached {
				if len(got) != 0 {
					t.Errorf("cache after edit = %+v, want nothing", got)
				}
				return
			}
			// The edit refreshes the cache.
			if len(got) != 1 || got[0].Content != cur.Content || !reflect.DeepEqual(got[0].EditedAt, cur.EditedTimestamp) {
				t.Errorf("cache after edit = %+v, want content %q edited %v", got, cur.Content, cur.EditedTimestamp)
			}
		})
	}
}

func TestEditRefreshesCachedRow(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	h.create(message(1, chanA, "old text"))
	cur := message(1, chanA, "new text")
	cur.Author.Username = "renamed"
	cur.CreatedAt = sentAt(9) // not updated: the created time stays the first one
	edited := sentAt(30)
	cur.EditedTimestamp = &edited
	cur.Attachments = []discord.Attachment{{ID: 7, Filename: "c.txt", URL: "https://cdn.example/c.txt", Size: 1}}
	h.svc.OnEvent(discordtest.GuildMessageUpdate(h.client, cur, discord.Message{}))

	want := cachedRow{
		MessageID: int64(cur.ID), GuildID: int64(guildID), ChannelID: int64(chanA), AuthorID: int64(authorID),
		AuthorTag: "renamed", Content: "new text",
		Attachments: `[{"id": "7", "url": "https://cdn.example/c.txt", "size": 1, "filename": "c.txt"}]`,
		CreatedAt:   sentAt(1), EditedAt: &edited,
	}
	if got := h.cached(t); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("cache:\n got %+v\nwant [%+v]", got, want)
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	cachedDesc := fmt.Sprintf("<@%d> %s (`%d`) in <#%d>, sent <t:%d:R>\n```\nbye now\n```",
		authorID, authorEscaped, authorID, chanA, sentAt(1).Unix())
	uncachedDesc := fmt.Sprintf("In <#%d>, sent <t:%d:R>. Not in cache.", chanA, sentAt(1).Unix())
	tests := []struct {
		name       string
		seed       func(m *discord.Message) // nil: not cached
		channel    snowflake.ID
		cfg        func(c *Config)
		breakCache bool
		failPost   bool
		wantDesc   string // "" = no post
		wantAtt    string
		wantErrs   int // error-level log records
	}{
		{name: "cached", seed: func(*discord.Message) {}, wantDesc: cachedDesc},
		{name: "cached with attachments", seed: func(m *discord.Message) {
			m.Attachments = []discord.Attachment{
				{ID: 501, Filename: "a_b.png", URL: "https://cdn.example/a.png", Size: 2048},
				{ID: 502, Filename: "c.zip", URL: "https://cdn.example/c.zip", Size: 3 << 20},
				{ID: 503, Filename: "d.txt", URL: "https://cdn.example/d.txt", Size: 12},
			}
		}, wantDesc: cachedDesc, wantAtt: "[a\\_b.png](https://cdn.example/a.png) (2.0 KB)\n" +
			"[c.zip](https://cdn.example/c.zip) (3.0 MB)\n[d.txt](https://cdn.example/d.txt) (12 B)\n"},
		{name: "not cached", wantDesc: uncachedDesc},
		{name: "own cached message", seed: func(m *discord.Message) { m.Author.ID = discordtest.SelfID }},
		{name: "bot's cached message", seed: func(m *discord.Message) { m.Author.Bot = true }},
		{name: "webhook's cached message", seed: func(m *discord.Message) {
			w := snowflake.ID(1215000000000000099)
			m.WebhookID = &w
		}},
		{name: "ignored channel", seed: func(*discord.Message) {}, channel: ignoredCh},
		{name: "log channel, not cached", channel: modLog},
		{name: "message log off", seed: func(*discord.Message) {}, cfg: func(c *Config) { c.Channels.Messages = 0 }},
		{name: "cache unavailable", breakCache: true, wantDesc: uncachedDesc, wantErrs: 1},
		{name: "post fails", seed: func(*discord.Message) {}, failPost: true, wantDesc: cachedDesc, wantErrs: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			if tt.cfg != nil {
				tt.cfg(&cfg)
			}
			h := newHarness(t, cfg)
			channel := chanA
			if tt.channel != 0 {
				channel = tt.channel
			}
			if tt.seed != nil {
				m := message(1, channel, "bye now")
				tt.seed(&m)
				h.create(m)
			}
			if tt.breakCache {
				h.breakCache(t)
			}
			if tt.failPost {
				h.rest.Fail(discordtest.MethodCreateMessage, errPost)
			}

			h.svc.OnEvent(discordtest.GuildMessageDelete(h.client, guildID, channel, messageID(1)))

			var want []post
			if tt.wantDesc != "" {
				e := discord.NewEmbed().
					WithTitle("Message deleted").
					WithColor(colorRed).
					WithFooterText(fmt.Sprintf("Message %d", messageID(1))).
					WithDescription(tt.wantDesc)
				if tt.wantAtt != "" {
					e = e.AddField("Attachments", tt.wantAtt, false)
				}
				want = []post{{channel: messagesLog, embeds: []discord.Embed{e}}}
			}
			checkPosts(t, h, want)
			if n := h.logs.errors(); n != tt.wantErrs {
				t.Errorf("error logs = %d, want %d", n, tt.wantErrs)
			}
			if !tt.breakCache {
				if got := h.cached(t); len(got) != 0 {
					t.Errorf("cache after delete = %+v, want the row gone", got)
				}
			}
		})
	}
}

func TestBulkDelete(t *testing.T) {
	t.Parallel()
	ids := []snowflake.ID{messageID(1), messageID(2), messageID(3), messageID(4)}
	seed := func(h *harness, channel snowflake.ID) {
		m1 := message(1, channel, "first")
		m1.Attachments = []discord.Attachment{{ID: 9, Filename: "a.png", URL: "https://cdn.example/a.png", Size: 5}}
		m2 := message(2, channel, "second")
		m2.Author = discord.User{ID: author2ID, Username: "two"}
		m3 := message(3, channel, "third")
		for _, m := range []discord.Message{m3, m1, m2} {
			h.create(m)
		}
	}
	transcript := fmt.Sprintf("[2026-12-01 12:00:01] user_one (%d): first\n"+
		"    attachment: a.png https://cdn.example/a.png\n"+
		"[2026-12-01 12:00:02] two (%d): second\n"+
		"[2026-12-01 12:00:03] user_one (%d): third\n", authorID, author2ID, authorID)
	full := post{
		channel: messagesLog,
		embeds: []discord.Embed{discord.NewEmbed().
			WithTitle("Messages bulk deleted").
			WithColor(colorRed).
			WithDescription(fmt.Sprintf("4 messages in <#%d>, 3 of them cached (transcript attached).", chanA)).
			AddField("Authors", fmt.Sprintf("<@%d>: 2\n<@%d>: 1\n", authorID, author2ID), false)},
		file: &discordtest.File{Name: fmt.Sprintf("bulk-delete-%d.txt", chanA), Content: transcript},
	}
	uncached := post{
		channel: messagesLog,
		embeds: []discord.Embed{discord.NewEmbed().
			WithTitle("Messages bulk deleted").
			WithColor(colorRed).
			WithDescription(fmt.Sprintf("4 messages in <#%d>, 0 of them cached (transcript attached).", chanA))},
	}
	tests := []struct {
		name       string
		seed       bool
		channel    snowflake.ID
		cfg        func(c *Config)
		breakCache bool
		failPost   bool
		want       []post
		wantErrs   int // error-level log records
	}{
		{name: "partly cached", seed: true, want: []post{full}},
		{name: "none cached", want: []post{uncached}},
		{name: "ignored channel", seed: true, channel: ignoredCh},
		{name: "log channel", seed: true, channel: messagesLog},
		{name: "message log off", seed: true, cfg: func(c *Config) { c.Channels.Messages = 0 }},
		{name: "cache unavailable", breakCache: true, want: []post{uncached}, wantErrs: 1},
		{name: "post fails", seed: true, failPost: true, want: []post{full}, wantErrs: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			if tt.cfg != nil {
				tt.cfg(&cfg)
			}
			h := newHarness(t, cfg)
			channel := chanA
			if tt.channel != 0 {
				channel = tt.channel
			}
			if tt.seed {
				seed(h, channel)
			}
			h.create(message(5, chanA, "kept")) // not in the bulk delete
			if tt.breakCache {
				h.breakCache(t)
			}
			if tt.failPost {
				h.rest.Fail(discordtest.MethodCreateMessage, errPost)
			}

			h.svc.OnEvent(discordtest.BulkDelete(h.client, guildID, channel, ids...))

			checkPosts(t, h, tt.want)
			if n := h.logs.errors(); n != tt.wantErrs {
				t.Errorf("error logs = %d, want %d", n, tt.wantErrs)
			}
			if !tt.breakCache {
				if got := h.cached(t); len(got) != 1 || got[0].MessageID != int64(messageID(5)) {
					t.Errorf("cache after bulk delete = %+v, want only the message outside it", got)
				}
			}
		})
	}
}
