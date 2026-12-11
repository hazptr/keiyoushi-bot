package modlog

import (
	"slices"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/testdb"
)

// ts returns a timestamp Postgres round-trips exactly (microsecond precision, UTC).
func ts(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

func TestQueryUpsertMessage(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	created := ts(time.Now().Add(-time.Minute))
	m := CachedMessage{
		MessageID: snowflake.New(created), GuildID: 1, ChannelID: 2, AuthorID: 3, AuthorTag: "before", AuthorBot: true,
		Content: "hello", CreatedAt: created,
		Attachments: []Attachment{{
			ID: 9, Filename: "a.png", URL: "https://cdn/a.png", ProxyURL: "https://media/a.png",
			Size: 10, ContentType: "image/png",
		}},
	}
	if err := upsertMessage(ctx, pool, m); err != nil {
		t.Fatal(err)
	}
	got, ok, err := cachedMessage(ctx, pool, m.MessageID)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if got.GuildID != 1 || got.ChannelID != 2 || got.AuthorID != 3 || got.AuthorTag != "before" || !got.AuthorBot ||
		got.Content != "hello" || !got.CreatedAt.Equal(created) || got.EditedAt != nil {
		t.Errorf("first insert read back as %+v", got)
	}
	if !slices.Equal(got.Attachments, m.Attachments) {
		t.Errorf("attachments = %+v, want %+v", got.Attachments, m.Attachments)
	}

	// An edit replaces content, attachments, edited_at and author_tag, and nothing else.
	edited := ts(time.Now())
	upd := m
	upd.ChannelID, upd.AuthorID, upd.AuthorBot, upd.CreatedAt = 20, 30, false, edited
	upd.AuthorTag, upd.Content, upd.Attachments, upd.EditedAt = "after", "edited", nil, &edited
	if err = upsertMessage(ctx, pool, upd); err != nil {
		t.Fatal(err)
	}
	got, _, err = cachedMessage(ctx, pool, m.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "edited" || got.AuthorTag != "after" || got.EditedAt == nil || !got.EditedAt.Equal(edited) {
		t.Errorf("updated fields: %+v", got)
	}
	if got.ChannelID != 2 || got.AuthorID != 3 || !got.AuthorBot || !got.CreatedAt.Equal(created) {
		t.Errorf("fields that must not change on edit: %+v", got)
	}
	if got.Attachments == nil || len(got.Attachments) != 0 {
		t.Errorf("nil attachments should read back as an empty list, got %#v", got.Attachments)
	}
}

func TestQueryMessageMissing(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	if _, ok, err := cachedMessage(t.Context(), pool, 12345); ok || err != nil {
		t.Fatalf("missing message: ok=%v err=%v", ok, err)
	}
}

func TestQueryTakeMessage(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	created := ts(time.Now().Add(-time.Minute))
	m := CachedMessage{MessageID: snowflake.New(created), GuildID: 1, ChannelID: 2, AuthorID: 3, Content: "bye", CreatedAt: created}
	if err := upsertMessage(ctx, pool, m); err != nil {
		t.Fatal(err)
	}
	got, ok, err := takeMessage(ctx, pool, m.MessageID)
	if err != nil || !ok || got.Content != "bye" {
		t.Fatalf("take = %+v, %v, %v; want the message", got, ok, err)
	}
	if _, ok, err := takeMessage(ctx, pool, m.MessageID); ok || err != nil {
		t.Errorf("second take: ok=%v err=%v, want not cached", ok, err)
	}
}

func TestQueryTakeMessages(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	base := ts(time.Now().Add(-time.Hour))
	var ids []snowflake.ID
	// Insert newest first, so ordering comes from the query, not insertion order.
	for i := 3; i >= 1; i-- {
		at := base.Add(time.Duration(i) * time.Second)
		id := snowflake.New(at)
		ids = append(ids, id)
		if err := upsertMessage(ctx, pool, CachedMessage{MessageID: id, GuildID: 1, ChannelID: 2, AuthorID: 3, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := takeMessages(ctx, pool, append(slices.Clone(ids), 999))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d messages, want 3 (the unknown id is skipped)", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].MessageID >= got[i].MessageID {
			t.Errorf("not oldest first: %d before %d", got[i-1].MessageID, got[i].MessageID)
		}
	}
	if again, err := takeMessages(ctx, pool, ids); err != nil || len(again) != 0 {
		t.Errorf("second take = %v, %v; want nothing left", again, err)
	}
	for _, c := range []struct {
		name string
		ids  []snowflake.ID
	}{
		{"nil", nil},
		{"empty", []snowflake.ID{}},
		{"unknown only", []snowflake.ID{999}},
	} {
		got, err := takeMessages(ctx, pool, c.ids)
		if err != nil || len(got) != 0 {
			t.Errorf("%s: Messages = %v, %v; want nothing", c.name, got, err)
		}
	}
}

func TestQueryPurgeMessages(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	cutoff := ts(time.Now().Add(-7 * 24 * time.Hour))
	at := map[string]time.Time{
		"older":     cutoff.Add(-time.Hour),
		"justolder": cutoff.Add(-time.Microsecond),
		"atcutoff":  cutoff,
		"newer":     cutoff.Add(time.Hour),
	}
	ids := map[string]snowflake.ID{}
	i := 0
	for name, created := range at {
		i++
		ids[name] = snowflake.ID(1000 + i)
		if err := upsertMessage(ctx, pool, CachedMessage{
			MessageID: ids[name], GuildID: 1, ChannelID: 2, AuthorID: 3,
			CreatedAt: created,
		}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := purgeMessages(ctx, pool, cutoff)
	if err != nil || n != 2 {
		t.Fatalf("purge: n=%d err=%v, want 2", n, err)
	}
	for name, want := range map[string]bool{"older": false, "justolder": false, "atcutoff": true, "newer": true} {
		if _, ok, err := cachedMessage(ctx, pool, ids[name]); err != nil || ok != want {
			t.Errorf("%s: kept=%v err=%v, want kept=%v", name, ok, err, want)
		}
	}
	if n, err := purgeMessages(ctx, pool, cutoff); err != nil || n != 0 {
		t.Errorf("second purge: n=%d err=%v, want 0", n, err)
	}
}

func TestQueryEstimateMessages(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	for i := range 3 {
		if err := upsertMessage(ctx, pool, CachedMessage{
			MessageID: snowflake.ID(100 + i), GuildID: 1, ChannelID: 2, AuthorID: 3, CreatedAt: ts(time.Now()),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if n, ok, err := estimateMessages(ctx, pool); err != nil || ok {
		t.Errorf("before ANALYZE: %d, %v, %v; want not known yet", n, ok, err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE message_cache`); err != nil {
		t.Fatal(err)
	}
	if n, ok, err := estimateMessages(ctx, pool); err != nil || !ok || n != 3 {
		t.Errorf("estimate = %d, %v, %v; want 3", n, ok, err)
	}
}
