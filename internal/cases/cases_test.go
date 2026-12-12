package cases_test

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/logpost"
	"github.com/hazptr/kei-kun/internal/testdb"
)

const modLog = snowflake.ID(1215000000000000050)

// ts returns a timestamp Postgres round-trips exactly (microsecond precision, UTC).
func ts(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// sharedSource is a shared settings source a test can change.
type sharedSource struct{ v atomic.Pointer[core.Shared] }

func (s *sharedSource) Current() core.Shared { return *s.v.Load() }

func (s *sharedSource) setModLog(id snowflake.ID) {
	s.v.Store(&core.Shared{Logs: core.LogChannels{Mod: id}})
}

// env is a Service on a fresh database, posting through a logpost.Poster to a REST fake.
type env struct {
	pool   *pgxpool.Pool
	svc    *cases.Service
	rest   *discordtest.Rest
	posts  *logpost.Poster
	shared *sharedSource
}

func newEnv(tb testing.TB) env {
	tb.Helper()
	pool := testdb.Pool(tb)
	r := &discordtest.Rest{}
	log := slog.New(slog.DiscardHandler)
	posts := logpost.New(r, time.Now, log)
	shared := &sharedSource{}
	shared.setModLog(modLog)
	return env{pool: pool, svc: cases.NewService(pool, shared, posts, log), rest: r, posts: posts, shared: shared}
}

func (e env) create(tb testing.TB, c cases.New) cases.Case {
	tb.Helper()
	got, err := e.svc.Create(tb.Context(), e.pool, c)
	if err != nil {
		tb.Fatal(err)
	}
	return got
}

// post posts c through the service with detail as its alert's embeds.
func (e env) post(tb testing.TB, c cases.Case, detail ...discord.Embed) {
	tb.Helper()
	e.svc.Post(tb.Context(), c.ID, logpost.Post{Embeds: detail})
}

func (e env) get(tb testing.TB, number int) cases.Case {
	tb.Helper()
	c, ok, err := e.svc.Get(tb.Context(), e.pool, 1, number)
	if err != nil || !ok {
		tb.Fatalf("get case %d: ok=%v err=%v", number, ok, err)
	}
	return c
}

func TestCreate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	expires := ts(time.Now().Add(time.Hour))

	c := e.create(t, cases.New{
		GuildID: 1, Action: "timeout", TargetID: 5, ModeratorID: 6,
		Reason: "spam", Source: "antispam", ExpiresAt: &expires, Extra: map[string]any{"k": "v"},
	})
	if c.ID == 0 || c.CreatedAt.IsZero() {
		t.Fatalf("first case: %+v", c)
	}
	if c.ExpiresAt == nil || !c.ExpiresAt.Equal(expires) {
		t.Errorf("expires at %v, want %v", c.ExpiresAt, expires)
	}
	want := cases.Case{
		ID: c.ID, GuildID: 1, Number: 1, Action: "timeout", TargetID: 5, ModeratorID: 6, Reason: "spam",
		Source: "antispam", CreatedAt: c.CreatedAt, ExpiresAt: c.ExpiresAt, Active: true, Extra: map[string]any{"k": "v"},
	}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("created:\n got %+v\nwant %+v", c, want)
	}
	if got := e.get(t, 1); !reflect.DeepEqual(got, want) {
		t.Errorf("read back:\n got %+v\nwant %+v", got, want)
	}

	// Defaults: source "bot", empty reason stored as NULL, extra {}.
	c2 := e.create(t, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6})
	if c2.Number != 2 || c2.Source != "bot" || c2.Reason != "" || c2.ExpiresAt != nil || len(c2.Extra) != 0 {
		t.Errorf("defaults: %+v", c2)
	}
	var reason *string
	if err := e.pool.QueryRow(t.Context(), `SELECT reason FROM cases WHERE id = $1`, c2.ID).Scan(&reason); err != nil || reason != nil {
		t.Errorf("stored reason = %v (err %v), want NULL", reason, err)
	}

	// Numbers are per guild.
	if c := e.create(t, cases.New{GuildID: 2, Action: "ban", TargetID: 5, ModeratorID: 6}); c.Number != 1 {
		t.Errorf("other guild: %+v, want number 1", c)
	}
	// Create posts nothing: the caller posts after its commit.
	e.posts.Flush(t.Context())
	if calls := e.rest.Calls(); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
}

func TestCreateRejectedLeavesNoGap(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, c := range []struct {
		name string
		bad  cases.New
	}{
		{"unknown action", cases.New{GuildID: 1, Action: "explode", TargetID: 5, ModeratorID: 6}},
		{"unknown source", cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6, Source: "nowhere"}},
	} {
		if got, err := e.svc.Create(t.Context(), e.pool, c.bad); err == nil || got.ID != 0 {
			t.Errorf("%s: %+v err=%v, want a zero case and a check constraint error", c.name, got, err)
		}
	}
	// The counter increment rolled back with the failed insert.
	if c := e.create(t, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6}); c.Number != 1 {
		t.Errorf("after rejected cases: %+v, want number 1", c)
	}
}

func TestCreateConcurrentNumbersAreUnique(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const workers = 20
	numbers := make([]int, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			var c cases.Case
			c, errs[i] = e.svc.Create(t.Context(), e.pool, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6})
			numbers[i] = c.Number
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	slices.Sort(numbers)
	for i, n := range numbers {
		if n != i+1 {
			t.Fatalf("numbers = %v, want 1..%d", numbers, workers)
		}
	}
}

// TestCreateConcurrentTransactions: cases opened in concurrent transactions, half of which roll
// back, leave the committed ones numbered 1..n without gaps; a transaction waits for the one
// holding the counter, and takes its number if it rolled back.
func TestCreateConcurrentTransactions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// Each waiting transaction holds a connection; the whole suite shares one server's limit.
	const workers = 8
	errRollback := errors.New("roll back")
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			err := db.InTx(t.Context(), e.pool, func(tx pgx.Tx) error {
				if _, err := e.svc.Create(t.Context(), tx, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6}); err != nil {
					return err
				}
				if i%2 == 1 {
					return errRollback
				}
				return nil
			})
			if !errors.Is(err, errRollback) {
				errs[i] = err
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	rows, err := e.pool.Query(t.Context(), `SELECT number FROM cases WHERE guild_id = 1 ORDER BY number`)
	if err != nil {
		t.Fatal(err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatal(err)
	}
	if len(numbers) != workers/2 {
		t.Fatalf("numbers = %v, want %d", numbers, workers/2)
	}
	for i, n := range numbers {
		if int(n) != i+1 {
			t.Fatalf("numbers = %v, want 1..%d", numbers, workers/2)
		}
	}
}

func TestCreateInTransaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	errLater := errors.New("later step failed")
	err := db.InTx(ctx, e.pool, func(tx pgx.Tx) error {
		if _, err := e.svc.Create(ctx, tx, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6}); err != nil {
			return err
		}
		return errLater
	})
	if !errors.Is(err, errLater) {
		t.Fatalf("err = %v", err)
	}
	// The rolled-back case took its number with it.
	if c := e.create(t, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6}); c.Number != 1 {
		t.Errorf("after rollback: %+v, want number 1", c)
	}
}

func TestGet(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6})
	e.create(t, cases.New{GuildID: 2, Action: "kick", TargetID: 5, ModeratorID: 6})
	tests := []struct {
		name   string
		guild  snowflake.ID
		number int
		action string // "" if not found
	}{
		{"found", 1, 1, "warn"},
		{"other guild's number", 2, 1, "kick"},
		{"next number", 1, 2, ""},
		{"zero", 1, 0, ""},
		{"negative", 1, -1, ""},
		{"beyond INTEGER", 1, 1 << 40, ""},
	}
	for _, tt := range tests {
		c, ok, err := e.svc.Get(t.Context(), e.pool, tt.guild, tt.number)
		if err != nil || ok != (tt.action != "") || c.Action != tt.action {
			t.Errorf("%s: %+v ok=%v err=%v, want action %q", tt.name, c, ok, err, tt.action)
		}
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const target = 5
	for i := range 25 {
		e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: target, ModeratorID: 6})
		if i%5 == 0 { // other members' and other guilds' cases in between
			e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: 7, ModeratorID: 6})
			e.create(t, cases.New{GuildID: 2, Action: "warn", TargetID: target, ModeratorID: 6})
		}
	}
	numbers := func(p cases.Page) []int {
		out := make([]int, 0, len(p.Cases))
		for _, c := range p.Cases {
			if c.TargetID != target || c.GuildID != 1 {
				t.Errorf("case %+v isn't the member's in guild 1", c)
			}
			out = append(out, c.Number)
		}
		return out
	}
	// The member's numbers, newest first: 30 cases in guild 1, 5 of them member 7's.
	var all []int
	for n := 30; n >= 1; n-- {
		if (n-2)%6 != 0 || n > 26 { // member 7's are 2, 8, 14, 20, 26
			all = append(all, n)
		}
	}
	if len(all) != 25 {
		t.Fatalf("test setup: %d numbers", len(all))
	}
	tests := []struct {
		page, size  int
		wantPage    int
		wantPages   int
		wantNumbers []int
	}{
		{1, 10, 1, 3, all[:10]},
		{2, 10, 2, 3, all[10:20]},
		{3, 10, 3, 3, all[20:]},
		{4, 10, 3, 3, all[20:]},
		{math.MaxInt, 10, 3, 3, all[20:]},
		{0, 10, 1, 3, all[:10]},
		{-5, 10, 1, 3, all[:10]},
		{1, 100, 1, 1, all},
	}
	for _, tt := range tests {
		p, err := e.svc.History(t.Context(), e.pool, 1, target, tt.page, tt.size)
		if err != nil {
			t.Fatal(err)
		}
		if got := numbers(p); !slices.Equal(got, tt.wantNumbers) || p.Total != 25 || p.Number != tt.wantPage || p.Pages != tt.wantPages {
			t.Errorf("page %d size %d: numbers %v, page %d of %d, total %d; want %v, page %d of %d, 25", tt.page, tt.size,
				got, p.Number, p.Pages, p.Total, tt.wantNumbers, tt.wantPage, tt.wantPages)
		}
	}
	if p, err := e.svc.History(t.Context(), e.pool, 1, 99, 7, 10); err != nil || len(p.Cases) != 0 || p.Total != 0 ||
		p.Number != 1 || p.Pages != 1 {
		t.Errorf("no cases: %+v err=%v, want one empty page", p, err)
	}
	for _, size := range []int{0, -1, 101} {
		if _, err := e.svc.History(t.Context(), e.pool, 1, target, 1, size); err == nil {
			t.Errorf("size %d: no error", size)
		}
	}
}

func TestUpdateReason(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6, Reason: "old"})
	at := ts(time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC))

	c, ok, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{Reason: "new", By: 8, At: at})
	if err != nil || !ok {
		t.Fatalf("update: ok=%v err=%v", ok, err)
	}
	if c.Reason != "new" || c.ReasonEditedBy != 8 || c.ReasonEditedAt == nil || !c.ReasonEditedAt.Equal(at) {
		t.Errorf("updated case = %+v", c)
	}
	if got := e.get(t, 1); !reflect.DeepEqual(got, c) {
		t.Errorf("read back:\n got %+v\nwant %+v", got, c)
	}

	// An empty reason removes it; the edit is still recorded.
	if c, ok, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{By: 9, At: at.Add(time.Minute)}); err != nil ||
		!ok || c.Reason != "" || c.ReasonEditedBy != 9 {
		t.Errorf("clear: %+v ok=%v err=%v", c, ok, err)
	}
	for _, tt := range []struct {
		guild  snowflake.ID
		number int
	}{{1, 2}, {2, 1}, {1, 0}} {
		if c, ok, err := e.svc.UpdateReason(t.Context(), e.pool, tt.guild, tt.number, cases.ReasonEdit{Reason: "x", By: 8, At: at}); err != nil ||
			ok || c.ID != 0 {
			t.Errorf("guild %d case %d: %+v ok=%v err=%v, want not found", tt.guild, tt.number, c, ok, err)
		}
	}
}

// TestPost: the case's embed and the alert go out as one message, with the alert's ping; the
// message and the alert's embeds are recorded, and a reason edit resends both.
func TestPost(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.create(t, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6, Reason: "spam"})
	alert := discord.Embed{Title: "Honeypot: banned", Description: "detail"}
	mentions := &discord.AllowedMentions{Roles: []snowflake.ID{9}}
	e.svc.Post(t.Context(), c.ID, logpost.Post{Content: "<@&9>", Embeds: []discord.Embed{alert}, AllowedMentions: mentions})
	e.posts.Flush(t.Context())

	created := e.rest.Created()
	if len(created) != 1 || created[0].ChannelID != modLog {
		t.Fatalf("posts = %+v, want one in the mod log", created)
	}
	msg := created[0].Message
	if want := []discord.Embed{cases.Embed(c), alert}; !reflect.DeepEqual(msg.Embeds, want) {
		t.Errorf("post embeds = %+v, want the case's then the alert", msg.Embeds)
	}
	if msg.Content != "<@&9>" || !reflect.DeepEqual(msg.AllowedMentions, mentions) {
		t.Errorf("content %q mentions %+v, want the alert's ping", msg.Content, msg.AllowedMentions)
	}
	got := e.get(t, 1)
	if got.LogChannelID != modLog || got.LogMessageID != 1 || !reflect.DeepEqual(got.LogDetail, []discord.Embed{alert}) {
		t.Errorf("recorded post: channel %d message %d detail %+v", got.LogChannelID, got.LogMessageID, got.LogDetail)
	}
	if !reflect.DeepEqual(cases.PostEmbeds(got), []discord.Embed{cases.Embed(got), alert}) {
		t.Errorf("PostEmbeds = %+v", cases.PostEmbeds(got))
	}
	if calls := e.rest.Methods(); len(calls) != 1 {
		t.Errorf("calls = %v, want the post only: nothing changed since it was built", calls)
	}

	c, _, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{Reason: "raid", By: 8, At: ts(time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.RefreshPost(t.Context(), c)
	e.posts.Flush(t.Context())
	u := e.rest.Updated()
	if len(u) != 1 || !reflect.DeepEqual(*u[0].Update.Embeds, []discord.Embed{cases.Embed(e.get(t, 1)), alert}) {
		t.Errorf("edits = %+v, want the edited case and the alert", u)
	}
}

// TestPostUncommitted: Post reads the case outside the caller's transaction, so a case posted
// before its transaction commits (or after it rolled back) isn't posted; the alert still is.
func TestPostUncommitted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alert := discord.Embed{Title: "alert"}
	err := db.InTx(t.Context(), e.pool, func(tx pgx.Tx) error {
		c, err := e.svc.Create(t.Context(), tx, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6})
		if err != nil {
			return err
		}
		e.svc.Post(t.Context(), c.ID, logpost.Post{Embeds: []discord.Embed{alert}})
		return errors.New("roll back")
	})
	if err == nil {
		t.Fatal("transaction committed")
	}
	e.posts.Flush(t.Context())
	created := e.rest.Created()
	if len(created) != 1 || !reflect.DeepEqual(created[0].Message.Embeds, []discord.Embed{alert}) {
		t.Errorf("posts = %+v, want the alert alone", created)
	}
}

func TestPostModLogOff(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.shared.setModLog(0)
	c := e.create(t, cases.New{GuildID: 1, Action: "ban", TargetID: 5, ModeratorID: 6})
	e.post(t, c)
	c, _, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{Reason: "x", By: 8, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.RefreshPost(t.Context(), c)
	e.posts.Flush(t.Context())
	if calls := e.rest.Calls(); len(calls) != 0 {
		t.Errorf("calls = %+v, want none", calls)
	}
	if got := e.get(t, 1); got.LogChannelID != 0 || got.LogMessageID != 0 {
		t.Errorf("case %+v records a post", got)
	}
}

// editedEmbeds returns the first (the case's) embed of each UpdateMessage call, checking where
// each went.
func editedEmbeds(tb testing.TB, e env, channelID, messageID snowflake.ID) []discord.Embed {
	tb.Helper()
	updated := e.rest.Updated()
	out := make([]discord.Embed, 0, len(updated))
	for i := range updated {
		u := &updated[i]
		if u.ChannelID != channelID || u.MessageID != messageID || u.Update.Embeds == nil || len(*u.Update.Embeds) == 0 {
			tb.Fatalf("edit = %+v, want embeds on message %d in channel %d", u, messageID, channelID)
		}
		out = append(out, (*u.Update.Embeds)[0])
	}
	return out
}

// TestRefreshPost: a reason edit edits the stored post, in the channel it was posted to even
// after the mod log moved.
func TestRefreshPost(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post(t, e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6, Reason: "old"}))
	e.posts.Flush(t.Context())
	e.shared.setModLog(modLog + 1)

	at := ts(time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC))
	c, _, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{Reason: "new", By: 8, At: at})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.RefreshPost(t.Context(), c)
	e.posts.Flush(t.Context())

	edits := editedEmbeds(t, e, modLog, 1)
	if len(edits) != 1 || !reflect.DeepEqual(edits[0], cases.Embed(c)) {
		t.Fatalf("edits = %+v, want one showing the new reason", edits)
	}
	if f := edits[0].Fields; f[len(f)-2].Value != "new" || f[len(f)-1].Name != "Reason edited" {
		t.Errorf("edited fields = %+v", f)
	}
	if n := len(e.rest.Created()); n != 1 {
		t.Errorf("posted %d messages, want the first post only", n)
	}
}

// TestReasonEditBeforePostIsSent: a reason edit that lands while the post is still queued finds
// no message to edit; the post, once sent and recorded, is edited to show it.
func TestReasonEditBeforePostIsSent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post(t, e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6, Reason: "old"}))
	c, _, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{Reason: "new", By: 8, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.RefreshPost(t.Context(), c) // no message yet: nothing queued
	e.posts.Flush(t.Context())

	if got, want := e.rest.Methods(), []string{"CreateMessage", "UpdateMessage"}; !slices.Equal(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if old := e.rest.Created()[0].Message.Embeds[0]; reflect.DeepEqual(old, cases.Embed(c)) {
		t.Errorf("the post was built after the edit; the test needs it built before")
	}
	c = e.get(t, 1)
	if edits := editedEmbeds(t, e, modLog, 1); !reflect.DeepEqual(edits[0], cases.Embed(c)) {
		t.Errorf("edit = %+v, want the case with the new reason", edits[0])
	}
}

// TestEditsShowLatest: edits are built when sent, so queued edits all show the latest reason.
func TestEditsShowLatest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post(t, e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6}))
	e.posts.Flush(t.Context())
	var last cases.Case
	for i, reason := range []string{"first", "second"} {
		c, _, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{Reason: reason, By: 8, At: ts(time.Now()).Add(time.Duration(i) * time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		e.svc.RefreshPost(t.Context(), c)
		last = c
	}
	e.posts.Flush(t.Context())
	edits := editedEmbeds(t, e, modLog, 1)
	if len(edits) != 2 {
		t.Fatalf("%d edits, want 2", len(edits))
	}
	for i, got := range edits {
		if !reflect.DeepEqual(got, cases.Embed(last)) {
			t.Errorf("edit %d = %+v, want the latest reason", i, got)
		}
	}
}

// TestPostGone: an edit of a post deleted by hand forgets the post, and isn't a failure.
func TestPostGone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post(t, e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6}), discord.Embed{Title: "alert"})
	e.posts.Flush(t.Context())
	e.rest.Fail(discordtest.MethodUpdateMessage, &rest.Error{Code: rest.JSONErrorCodeUnknownMessage, Message: "Unknown Message"})
	c, _, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{Reason: "x", By: 8, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.RefreshPost(t.Context(), c)
	e.posts.Flush(t.Context())

	if got := e.get(t, 1); got.LogChannelID != 0 || got.LogMessageID != 0 || got.LogDetail != nil {
		t.Errorf("case %+v still records the post", got)
	}
	if h := e.posts.Health(t.Context()); h.State != core.StateOK {
		t.Errorf("logpost health = %+v, want OK", h)
	}
	// With no post left, a later edit queues nothing.
	c = e.get(t, 1)
	e.svc.RefreshPost(t.Context(), c)
	e.posts.Flush(t.Context())
	if n := len(e.rest.Methods()); n != 2 {
		t.Errorf("%d calls, want the post and the one edit", n)
	}
}

// TestCatchUpEditAtShutdown: a reason edit made while the post is still queued is shown even
// when the post goes out during Close's drain: the catch-up edit it queues is sent too.
func TestCatchUpEditAtShutdown(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post(t, e.create(t, cases.New{GuildID: 1, Action: "warn", TargetID: 5, ModeratorID: 6, Reason: "old"}))
	if _, _, err := e.svc.UpdateReason(t.Context(), e.pool, 1, 1, cases.ReasonEdit{Reason: "new", By: 8, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := e.posts.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := e.rest.Methods(), []string{"CreateMessage", "UpdateMessage"}; !slices.Equal(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if edits := editedEmbeds(t, e, modLog, 1); !reflect.DeepEqual(edits[0], cases.Embed(e.get(t, 1))) {
		t.Errorf("edit = %+v, want the new reason", edits[0])
	}
}
