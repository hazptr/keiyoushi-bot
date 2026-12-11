package store

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// Runs against a scratch database when KBOT_TEST_DATABASE_URL is set, e.g.
// docker run --rm -d -p 127.0.0.1:55432:5432 -e POSTGRES_PASSWORD=test postgres:17
// KBOT_TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres?sslmode=disable go test ./internal/store
func testStore(t *testing.T) *Store {
	url := os.Getenv("KBOT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("KBOT_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	// Idempotent.
	if err := s.Migrate(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMessageCache(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	id := snowflake.New(now)
	m := CachedMessage{
		MessageID: id, GuildID: 1, ChannelID: 2, AuthorID: 3, AuthorTag: "u", Content: "hello",
		Attachments: []Attachment{{ID: 9, Filename: "a.png", URL: "https://cdn/a.png", Size: 10}},
		CreatedAt:   now,
	}
	if err := s.UpsertMessage(ctx, m); err != nil {
		t.Fatal(err)
	}
	m.Content = "edited"
	m.EditedAt = &now
	if err := s.UpsertMessage(ctx, m); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetMessage(ctx, id)
	if err != nil || !ok || got.Content != "edited" || len(got.Attachments) != 1 || got.Attachments[0].ID != 9 || got.EditedAt == nil {
		t.Fatalf("got %+v ok=%v err=%v", got, ok, err)
	}
	if _, ok, err := s.GetMessage(ctx, id+1); ok || err != nil {
		t.Fatalf("missing message: ok=%v err=%v", ok, err)
	}
	old := m
	old.MessageID = snowflake.New(now.Add(-8 * 24 * time.Hour))
	old.CreatedAt = now.Add(-8 * 24 * time.Hour)
	if err := s.UpsertMessage(ctx, old); err != nil {
		t.Fatal(err)
	}
	many, err := s.GetMessages(ctx, []snowflake.ID{id, old.MessageID, 12345})
	if err != nil || len(many) != 2 || many[0].MessageID != old.MessageID {
		t.Fatalf("many = %+v err=%v", many, err)
	}
	n, err := s.PurgeMessages(ctx, now.Add(-7*24*time.Hour))
	if err != nil || n < 1 {
		t.Fatalf("purge n=%d err=%v", n, err)
	}
	if _, ok, _ := s.GetMessage(ctx, old.MessageID); ok {
		t.Fatal("old message survived the purge")
	}
}

func TestCasesAndHoneypot(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	guild := snowflake.New(time.Now())
	id1, n1, err := s.CreateCase(ctx, Case{GuildID: guild, Action: "ban", TargetID: 5, ModeratorID: 6, Source: "antispam"})
	if err != nil {
		t.Fatal(err)
	}
	_, n2, err := s.CreateCase(ctx, Case{GuildID: guild, Action: "timeout", TargetID: 5, ModeratorID: 6, Reason: "x"})
	if err != nil || n1 != 1 || n2 != 2 {
		t.Fatalf("numbers %d %d err=%v", n1, n2, err)
	}
	if err := s.SetCaseLogMessage(ctx, id1, 7, 8); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordHoneypotHit(ctx, HoneypotHit{GuildID: guild, UserID: 5, ChannelID: 1, MessageID: 2,
		Content: "spam", Action: "ban", CaseID: id1}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordHoneypotHit(ctx, HoneypotHit{GuildID: guild, UserID: 5, ChannelID: 1, MessageID: 3,
		Action: "softban", Shadow: true, Error: "boom"}); err != nil {
		t.Fatal(err)
	}
}
