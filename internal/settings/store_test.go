package settings

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/testdb"
)

const guild snowflake.ID = 100

func newRegistry(pool *pgxpool.Pool, g snowflake.ID) *Registry {
	return NewRegistry(pool, g, slog.New(slog.DiscardHandler))
}

func values(kv ...string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		out[kv[i]] = json.RawMessage(kv[i+1])
	}
	return out
}

// registerSample registers the sample group, failing on an error.
func registerSample(t *testing.T, r *Registry, seed func() (sample, error)) (*Live[sample], Registered, *Group) {
	t.Helper()
	live, rep, err := Register(t.Context(), r, sampleSpec(), seed)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	g, ok := r.Group("sample")
	if !ok {
		t.Fatal("registered group not found")
	}
	return live, rep, g
}

// storedRow reads the sample row back with plain SQL: its document and version.
func storedRow(t *testing.T, pool *pgxpool.Pool, g snowflake.ID) (map[string]json.RawMessage, int64) {
	t.Helper()
	var doc map[string]json.RawMessage
	var version int64
	err := pool.QueryRow(t.Context(), `SELECT value, version FROM guild_settings WHERE guild_id = $1 AND grp = 'sample'`,
		int64(g)).Scan(&doc, &version)
	if err != nil {
		t.Fatalf("read row: %v", err)
	}
	return doc, version
}

// setRow overwrites the sample row's document with plain SQL, as a migration might.
func setRow(t *testing.T, pool *pgxpool.Pool, doc string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `UPDATE guild_settings SET value = $1::jsonb WHERE guild_id = $2 AND grp = 'sample'`,
		doc, int64(guild)); err != nil {
		t.Fatal(err)
	}
}

type auditRow struct {
	version int64
	actor   *int64
	via     string
}

func audit(t *testing.T, pool *pgxpool.Pool) []auditRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT version, actor_id, via FROM guild_settings_audit
		WHERE guild_id = $1 AND grp = 'sample' ORDER BY version`, int64(guild))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var a auditRow
		if err := rows.Scan(&a.version, &a.actor, &a.via); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRegisterSeedsOnce(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	seed := func() (sample, error) {
		v := sampleDefault()
		v.Count = 7
		v.Room = 5
		return v, nil
	}
	live, rep, g := registerSample(t, newRegistry(pool, guild), seed)
	if live == nil || live.Current().Count != 7 || !rep.Seeded || rep.Problems != nil || rep.Differs != nil {
		t.Fatalf("first start: live %v, report %+v", live, rep)
	}
	doc, version := storedRow(t, pool, guild)
	if version != 1 || string(doc["count"]) != "7" || string(doc["room"]) != `"5"` || len(doc) != len(sampleSpec().Fields) {
		t.Errorf("seeded row: version %d, %v", version, doc)
	}
	if got := audit(t, pool); len(got) != 1 || got[0].version != 1 || got[0].via != ViaSeed || got[0].actor != nil {
		t.Errorf("audit = %+v, want version 1 by seed", got)
	}
	if d := g.Snapshot(); !d.Exists || d.Version != 1 || d.UpdatedBy != 0 || d.UpdatedAt.IsZero() || d.Restart || d.Problems != nil {
		t.Errorf("snapshot = %+v", d)
	}

	// The next start: the database wins, and the report says where the seed differs.
	seed2 := func() (sample, error) {
		v := sampleDefault()
		v.Count = 8
		v.Room = 5
		return v, nil
	}
	live, rep, _ = registerSample(t, newRegistry(pool, guild), seed2)
	if live.Current().Count != 7 || rep.Seeded || !slices.Equal(rep.Differs, []string{"count"}) || rep.SeedErr != nil {
		t.Errorf("second start: count %d, report %+v", live.Current().Count, rep)
	}
	// A seed that fails once the row exists is reported, not fatal.
	errEnv := errors.New("bad env")
	live, rep, _ = registerSample(t, newRegistry(pool, guild), func() (sample, error) { return sample{}, errEnv })
	if live.Current().Count != 7 || !errors.Is(rep.SeedErr, errEnv) || rep.Differs != nil {
		t.Errorf("failing seed on a seeded group: live %v, report %+v", live.Current(), rep)
	}
	if _, version := storedRow(t, pool, guild); version != 1 || len(audit(t, pool)) != 1 {
		t.Errorf("later starts wrote: version %d", version)
	}
}

func TestRegisterSeedErrors(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	errEnv := errors.New("bad env")
	if _, _, err := Register(t.Context(), newRegistry(pool, guild), sampleSpec(), func() (sample, error) {
		return sample{}, errEnv
	}); !errors.Is(err, errEnv) {
		t.Errorf("failing seed: %v", err)
	}
	_, _, err := Register(t.Context(), newRegistry(pool, guild), sampleSpec(), func() (sample, error) {
		v := sampleDefault()
		v.Count = -1
		return v, nil
	})
	var ve ValidationError
	if !errors.As(err, &ve) || !sameProblems(ve.Fields, []core.FieldError{core.NewFieldError("count", core.MsgText, "must not be negative")}) {
		t.Errorf("invalid seed: %v", err)
	}
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM guild_settings`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows after failed seeds: %d (err %v)", n, err)
	}
	// nil seeds the defaults.
	r := newRegistry(pool, guild)
	live, rep, _ := registerSample(t, r, nil)
	if !rep.Seeded || live.Current().Count != sampleDefault().Count {
		t.Errorf("default seed: %+v, %+v", live.Current(), rep)
	}
	if _, _, err := Register(t.Context(), r, sampleSpec(), nil); err == nil {
		t.Error("registering a group twice succeeded")
	}
}

func TestRegisterGuildScoped(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	seed := func(n int) func() (sample, error) {
		return func() (sample, error) {
			v := sampleDefault()
			v.Count = n
			return v, nil
		}
	}
	a, _, _ := registerSample(t, newRegistry(pool, 1), seed(1))
	b, rep, _ := registerSample(t, newRegistry(pool, 2), seed(2))
	if a.Current().Count != 1 || b.Current().Count != 2 || !rep.Seeded {
		t.Errorf("guild 1 count %d, guild 2 count %d (seeded %v)", a.Current().Count, b.Current().Count, rep.Seeded)
	}
}

func TestSetInstalls(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	live, _, g := registerSample(t, newRegistry(pool, guild), nil)
	before := live.Current()
	d, err := g.Set(t.Context(), Actor{UserID: 42, Via: ViaDashboard}, Patch{
		BaseVersion: 1, Values: values("count", "5", "rooms", `["1","2"]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Version != 2 || d.UpdatedBy != 42 || string(d.Values["count"]) != "5" || d.Restart {
		t.Errorf("Set returned %+v", d)
	}
	if got := live.Current(); got.Count != 5 || !slices.Equal(got.Rooms, []snowflake.ID{1, 2}) {
		t.Errorf("live = %+v", got)
	}
	if before.Count != sampleDefault().Count {
		t.Error("an old snapshot changed")
	}
	if s := g.Snapshot(); s.Version != 2 || string(s.Values["count"]) != "5" {
		t.Errorf("snapshot = %+v", s)
	}
	d.Values["count"] = json.RawMessage("9")
	if string(g.Snapshot().Values["count"]) != "5" {
		t.Error("the returned Doc shares its values with the snapshot")
	}
	got := audit(t, pool)
	if len(got) != 2 || got[0].via != ViaSeed || got[1].version != 2 || got[1].via != ViaDashboard || got[1].actor == nil ||
		*got[1].actor != 42 {
		t.Errorf("audit = %+v", got)
	}

	// A reset key takes its default again.
	if _, err := g.Set(t.Context(), Actor{UserID: 42, Via: ViaDashboard}, Patch{BaseVersion: 2, Reset: []string{"count"}}); err != nil {
		t.Fatal(err)
	}
	if live.Current().Count != sampleDefault().Count {
		t.Errorf("after reset count = %d", live.Current().Count)
	}
	if doc, _ := storedRow(t, pool, guild); doc["count"] != nil {
		t.Errorf("reset key still stored: %s", doc["count"])
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	_, _, g := registerSample(t, newRegistry(pool, guild), nil)
	for v := int64(1); v <= 3; v++ {
		if _, err := g.Set(t.Context(), Actor{UserID: 9, Via: ViaDashboard}, Patch{
			BaseVersion: v, Values: values("count", strconv.FormatInt(10*v, 10)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	h, err := g.History(t.Context(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != 4 || h[0].Version != 4 || h[3].Version != 1 {
		t.Fatalf("history versions: %+v", h)
	}
	if string(h[0].After["count"]) != "30" || string(h[0].Before["count"]) != "20" || h[0].ActorID != 9 || h[0].Via != ViaDashboard {
		t.Errorf("newest change = %+v", h[0])
	}
	if h[3].Before != nil || h[3].Via != ViaSeed || h[3].ActorID != 0 || h[3].At.IsZero() {
		t.Errorf("seed change = %+v", h[3])
	}
	page, err := g.History(t.Context(), 3, 1)
	if err != nil || len(page) != 1 || page[0].Version != 2 || string(page[0].Before["count"]) != "3" {
		t.Errorf("page below 3 = %+v (err %v), want version 2 with its before", page, err)
	}
	if _, err = g.History(t.Context(), 0, 0); err == nil {
		t.Error("History with limit 0 succeeded")
	}
	// Another guild's history is its own.
	other, err := Describe(newRegistry(pool, guild+1), sampleSpec())
	if err != nil {
		t.Fatal(err)
	}
	if h, err := other.History(t.Context(), 0, 10); err != nil || len(h) != 0 {
		t.Errorf("other guild's history = %+v (err %v)", h, err)
	}
}

func TestConflictInstallsCurrent(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	live, _, g := registerSample(t, newRegistry(pool, guild), nil)
	// The CLI (another process) writes version 2; the bot doesn't see it yet.
	cli, err := Describe(newRegistry(pool, guild), sampleSpec())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cli.Write(t.Context(), Actor{Via: ViaCLI}, Patch{BaseVersion: 1, Values: values("count", "6")}); err != nil {
		t.Fatal(err)
	}
	if live.Current().Count != sampleDefault().Count {
		t.Fatal("Write installed a value")
	}
	// A dashboard save on the old version conflicts and installs what the row holds.
	d, err := g.Set(t.Context(), Actor{UserID: 1, Via: ViaDashboard}, Patch{BaseVersion: 1, Values: values("count", "9")})
	if !errors.Is(err, ErrConflict) || d.Version != 2 || string(d.Values["count"]) != "6" || d.UpdatedBy != 0 {
		t.Fatalf("stale Set: %+v, %v", d, err)
	}
	if live.Current().Count != 6 || g.Snapshot().Version != 2 {
		t.Errorf("after conflict: live count %d, snapshot version %d", live.Current().Count, g.Snapshot().Version)
	}
	if got := audit(t, pool); len(got) != 2 || got[1].via != ViaCLI || got[1].actor != nil {
		t.Errorf("audit = %+v", got)
	}
	// Write reports the conflict with the current document too.
	if d, err := cli.Write(t.Context(), Actor{Via: ViaCLI}, Patch{BaseVersion: 1}); !errors.Is(err, ErrConflict) || d.Version != 2 {
		t.Errorf("stale Write: %+v, %v", d, err)
	}
}

func TestWriteRefused(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	live, _, g := registerSample(t, newRegistry(pool, guild), nil)
	a := Actor{UserID: 1, Via: ViaDashboard}
	_, err := g.Set(t.Context(), a, Patch{BaseVersion: 1, Values: values("count", "-1", "on", "1")})
	var ve ValidationError
	if !errors.As(err, &ve) || !sameProblems(ve.Fields, []core.FieldError{
		core.NewFieldError("on", core.MsgText, "must be true or false"), core.NewFieldError("count", core.MsgText, "must not be negative"),
	}) {
		t.Errorf("invalid patch: %v", err)
	}
	if _, err := g.Set(t.Context(), a, Patch{BaseVersion: 1, Values: values("nope", "1")}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown key: %v", err)
	}
	if _, err := g.Set(t.Context(), Actor{Via: "seed"}, Patch{BaseVersion: 1}); err == nil {
		t.Error("a write via seed succeeded")
	}
	if _, version := storedRow(t, pool, guild); version != 1 || len(audit(t, pool)) != 1 || live.Current().Count != sampleDefault().Count {
		t.Errorf("refused writes changed something: version %d", version)
	}
	// Check sees the same problems without writing.
	if got := g.Check(Patch{Values: values("count", "-1")}); !reflect.DeepEqual(got, []core.FieldError{core.NewFieldError("count", core.MsgText, "must not be negative")}) {
		t.Errorf("Check = %v", got)
	}
	if got := g.Check(Patch{Values: values("count", "2")}); got != nil {
		t.Errorf("Check of a valid patch = %v", got)
	}
	if got := g.Check(Patch{Values: values("nope", "1")}); len(got) != 1 || got[0].Field != "" {
		t.Errorf("Check of an unknown key = %v", got)
	}
}

func TestUnknownKeysKept(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	registerSample(t, newRegistry(pool, guild), nil)
	setRow(t, pool, `{"count": 4, "later": {"x": 1}}`)
	live, rep, g := registerSample(t, newRegistry(pool, guild), nil)
	if live == nil || live.Current().Count != 4 || rep.Problems != nil {
		t.Fatalf("unknown key: live %v, %+v", live, rep)
	}
	if _, err := g.Set(t.Context(), Actor{Via: ViaDashboard, UserID: 1}, Patch{BaseVersion: 1, Values: values("count", "5")}); err != nil {
		t.Fatal(err)
	}
	doc, _ := storedRow(t, pool, guild)
	if string(doc["later"]) != `{"x": 1}` || string(doc["count"]) != "5" {
		t.Errorf("after write: %v", doc)
	}
	// An unknown key can be removed on purpose.
	if _, err := g.Set(t.Context(), Actor{Via: ViaDashboard, UserID: 1}, Patch{BaseVersion: 2, Reset: []string{"later"}}); err != nil {
		t.Fatal(err)
	}
	if doc, _ := storedRow(t, pool, guild); doc["later"] != nil {
		t.Errorf("reset unknown key still stored: %v", doc)
	}
}

// TestGoFormDurations: a document holding durations in Go's form ("1h0m0s", from before the d
// and w units) loads unchanged in meaning, and the next write stores them in the short form.
func TestGoFormDurations(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	registerSample(t, newRegistry(pool, guild), nil)
	setRow(t, pool, `{"wait": "36h0m0s", "count": 4}`)
	live, rep, g := registerSample(t, newRegistry(pool, guild), nil)
	if live == nil || rep.Problems != nil || live.Current().Wait != 36*time.Hour {
		t.Fatalf("Go form: live %v, %+v", live, rep)
	}
	if _, err := g.Set(t.Context(), Actor{Via: ViaCLI}, Patch{BaseVersion: 1, Values: values("count", "5")}); err != nil {
		t.Fatal(err)
	}
	if doc, _ := storedRow(t, pool, guild); string(doc["wait"]) != `"1d12h"` || live.Current().Wait != 36*time.Hour {
		t.Errorf("after write: wait %s, live %v", doc["wait"], live.Current().Wait)
	}
}

func TestInvalidStoredGroup(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	registerSample(t, newRegistry(pool, guild), nil)
	// A bad stored value and a Validate failure are reported together.
	setRow(t, pool, `{"count": -1, "wait": 5, "limit": 3}`)
	r := newRegistry(pool, guild)
	live, rep, g := registerSample(t, r, nil)
	want := []core.FieldError{core.NewFieldError("wait", core.MsgText, "must be a duration (30s, 1h30m, 7d)"), core.NewFieldError("count", core.MsgText, "must not be negative")}
	if live != nil || !sameProblems(rep.Problems, want) {
		t.Fatalf("invalid row: live %v, problems %v", live, rep.Problems)
	}
	// Other groups of the registry are unaffected.
	other := sampleSpec()
	other.Name = "other"
	if l, otherRep, err := Register(t.Context(), r, other, nil); err != nil || l == nil || otherRep.Problems != nil {
		t.Errorf("other group: %v, %+v, %v", l, otherRep, err)
	}
	snap := g.Snapshot()
	if !sameProblems(snap.Problems, want) || !snap.Restart || string(snap.Values["limit"]) != "3" {
		t.Errorf("snapshot = %+v", snap)
	}
	if d, err := g.Load(t.Context()); err != nil || !sameProblems(d.Problems, want) || !d.Restart {
		t.Errorf("Load = %+v, %v", d, err)
	}
	// One fix covering both problems is accepted; the module picks it up on restart.
	d, err := g.Set(t.Context(), Actor{UserID: 1, Via: ViaDashboard}, Patch{
		BaseVersion: 1, Values: values("count", "1"), Reset: []string{"wait"},
	})
	if err != nil || d.Problems != nil || !d.Restart || d.Version != 2 {
		t.Fatalf("fix: %+v, %v", d, err)
	}
	if s := g.Snapshot(); s.Problems != nil || !s.Restart {
		t.Errorf("snapshot after fix = %+v", s)
	}
	live, rep, _ = registerSample(t, newRegistry(pool, guild), nil)
	if live == nil || rep.Problems != nil || live.Current().Count != 1 || live.Current().Inner.Limit != 3 {
		t.Errorf("restart after fix: %v, %+v", live, rep)
	}
}

func TestLoadAndWriteNeverSeed(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	g, err := Describe(newRegistry(pool, guild), sampleSpec())
	if err != nil {
		t.Fatal(err)
	}
	d, err := g.Load(t.Context())
	if err != nil || d.Exists || d.Version != 0 || string(d.Values["count"]) != "3" || d.Problems != nil || d.Restart {
		t.Errorf("Load of a missing row = %+v, %v", d, err)
	}
	if _, err := g.Write(t.Context(), Actor{Via: ViaCLI}, Patch{Values: values("count", "4")}); !errors.Is(err, ErrNotSeeded) {
		t.Errorf("Write of a missing row: %v", err)
	}
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM guild_settings`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows = %d (err %v), want none", n, err)
	}
	// Once seeded, Load reads the row.
	registerSample(t, newRegistry(pool, guild), nil)
	if d, err := g.Load(t.Context()); err != nil || !d.Exists || d.Version != 1 {
		t.Errorf("Load of the seeded row = %+v, %v", d, err)
	}
}

// TestSetConcurrent: Sets racing on one version: exactly one wins and the rest conflict; Sets
// that retry on conflict all land, in turn, and the live value only ever moves forward and ends
// at the last commit.
func TestSetConcurrent(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	live, _, g := registerSample(t, newRegistry(pool, guild), nil)
	const writers = 8
	a := Actor{UserID: 1, Via: ViaDashboard}

	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			_, errs[i] = g.Set(t.Context(), a, Patch{BaseVersion: 1, Values: values("count", strconv.Itoa(10+i))})
		})
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrConflict):
			t.Fatal(err)
		}
	}
	doc, version := storedRow(t, pool, guild)
	if won != 1 || version != 2 || string(doc["count"]) != strconv.Itoa(live.Current().Count) {
		t.Fatalf("one version: %d won, version %d, stored %s, live %d", won, version, doc["count"], live.Current().Count)
	}

	// Increments: each reads the snapshot and retries on conflict.
	reset := g.Snapshot().Version
	if _, err := g.Set(t.Context(), a, Patch{BaseVersion: reset, Values: values("count", "0")}); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	readerErr := make(chan string, 1)
	var reader sync.WaitGroup
	reader.Go(func() {
		last := 0
		for ctx.Err() == nil {
			n := live.Current().Count
			if n < last {
				readerErr <- "live value went back"
				return
			}
			last = n
		}
	})
	for range writers {
		wg.Go(func() {
			for {
				s := g.Snapshot()
				n, err := strconv.Atoi(string(s.Values["count"]))
				if err != nil {
					t.Error(err)
					return
				}
				_, err = g.Set(t.Context(), a, Patch{BaseVersion: s.Version, Values: values("count", strconv.Itoa(n+1))})
				if errors.Is(err, ErrConflict) {
					continue
				}
				if err != nil {
					t.Error(err)
				}
				return
			}
		})
	}
	wg.Wait()
	stop()
	reader.Wait()
	close(readerErr)
	for e := range readerErr {
		t.Error(e)
	}
	doc, version = storedRow(t, pool, guild)
	if live.Current().Count != writers || string(doc["count"]) != strconv.Itoa(writers) || version != reset+1+writers {
		t.Errorf("after increments: live %d, stored %s, version %d", live.Current().Count, doc["count"], version)
	}
	if h, err := g.History(t.Context(), 0, maxHistory); err != nil || int64(len(h)) != version {
		t.Errorf("history has %d rows (err %v), want %d", len(h), err, version)
	}
}

func TestSetWaitsWithContext(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	_, _, g := registerSample(t, newRegistry(pool, guild), nil)
	g.lock <- struct{}{} // a Set in progress
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := g.Set(ctx, Actor{Via: ViaDashboard}, Patch{BaseVersion: 1}); !errors.Is(err, context.Canceled) {
		t.Errorf("Set while another runs, ctx done: %v", err)
	}
	<-g.lock
	if d, err := g.Set(t.Context(), Actor{Via: ViaDashboard}, Patch{BaseVersion: 1, Values: values("count", "5")}); err != nil ||
		d.Version != 2 {
		t.Errorf("Set after the other: %+v, %v", d, err)
	}
}

func TestTableConstraints(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	ctx := t.Context()
	for _, tt := range []struct{ name, sql string }{
		{"group name", `INSERT INTO guild_settings (guild_id, grp, value, version) VALUES (1, 'Bad_Name', '{}', 1)`},
		{"not an object", `INSERT INTO guild_settings (guild_id, grp, value, version) VALUES (1, 'a', '[]', 1)`},
		{"version 0", `INSERT INTO guild_settings (guild_id, grp, value, version) VALUES (1, 'a', '{}', 0)`},
		{"audit of no group", `INSERT INTO guild_settings_audit (guild_id, grp, version, value, via) VALUES (1, 'a', 1, '{}', 'seed')`},
	} {
		if _, err := pool.Exec(ctx, tt.sql); err == nil {
			t.Errorf("%s: accepted", tt.name)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO guild_settings (guild_id, grp, value, version) VALUES (1, 'a', '{}', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO guild_settings_audit (guild_id, grp, version, value, via) VALUES (1, 'a', 1, '{}', 'web')`); err == nil {
		t.Error("audit via web: accepted")
	}
}

func TestSeedRefusesWhatDecodeRefuses(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	for i, tt := range []struct {
		name   string
		modify func(*sample)
		want   string // the FieldError's text
	}{
		{"blank required string", func(s *sample) { s.Name = "" }, `name: must be set`},
		{"too long", func(s *sample) { s.Note = "abcd" }, `note: must be at most 3 characters`},
		{"not a choice", func(s *sample) { s.Mode = "z" }, `mode: must be one of a, b`},
		{"control character", func(s *sample) { s.Name = "a\x00" }, "name: contains a control character other than newline or tab"},
		{"ID above BIGINT", func(s *sample) { s.Room = 1 << 63 }, `room: must be an ID, not "9223372036854775808"`},
	} {
		_, _, err := Register(t.Context(), newRegistry(pool, snowflake.ID(i+1)), sampleSpec(), func() (sample, error) {
			v := sampleDefault()
			tt.modify(&v)
			return v, nil
		})
		var ve ValidationError
		if !errors.As(err, &ve) || len(ve.Fields) != 1 || ve.Fields[0].Error() != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM guild_settings`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows = %d (err %v), want none", n, err)
	}
}

// TestSeedRaceLoser: a process whose seed lost to another's still reports where its seed
// differs from the stored row.
func TestSeedRaceLoser(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	live, rep, _ := registerSample(t, newRegistry(pool, guild), func() (sample, error) {
		// The other process seeds after this one found no row.
		if _, err := pool.Exec(t.Context(), `INSERT INTO guild_settings (guild_id, grp, value, version)
			VALUES ($1, 'sample', '{"count": 9}', 1)`, int64(guild)); err != nil {
			return sample{}, err
		}
		v := sampleDefault()
		v.Count = 7
		return v, nil
	})
	if rep.Seeded || !slices.Equal(rep.Differs, []string{"count"}) || live.Current().Count != 9 {
		t.Errorf("loser: %+v, live count %d", rep, live.Current().Count)
	}
}

func TestWriteCanonical(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	live, _, g := registerSample(t, newRegistry(pool, guild), nil)
	a := Actor{UserID: 1, Via: ViaDashboard}
	// A lone surrogate decodes as U+FFFD; that is what is stored.
	patch := Patch{BaseVersion: 1, Values: values("name", `"\ud800"`, "wait", `"60m"`, "rooms", `["2", "1"]`)}
	if got := g.Check(patch); got != nil {
		t.Fatalf("Check = %v", got)
	}
	d, err := g.Set(t.Context(), a, patch)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := storedRow(t, pool, guild)
	if string(doc["name"]) != "\"\ufffd\"" || string(doc["wait"]) != `"1h"` || string(doc["rooms"]) != `["2", "1"]` ||
		live.Current().Name != "\ufffd" {
		t.Errorf("stored %s %s %s", doc["name"], doc["wait"], doc["rooms"])
	}
	// null clears a list.
	d, err = g.Set(t.Context(), a, Patch{BaseVersion: d.Version, Values: values("rooms", "null")})
	if err != nil || live.Current().Rooms != nil {
		t.Fatalf("clear list: %+v, %v, rooms %v", d, err, live.Current().Rooms)
	}
	if doc, _ := storedRow(t, pool, guild); string(doc["rooms"]) != "[]" {
		t.Errorf("cleared list stored as %s", doc["rooms"])
	}
	// The same values again, written differently, change nothing.
	before := len(audit(t, pool))
	same, err := g.Set(t.Context(), a, Patch{BaseVersion: d.Version, Values: values("wait", `"1h"`, "rooms", "[]")})
	if err != nil || same.Version != d.Version || !same.UpdatedAt.Equal(d.UpdatedAt) || len(audit(t, pool)) != before {
		t.Errorf("no-op write: %+v, %v; audit rows %d, want %d", same, err, len(audit(t, pool)), before)
	}
}

// TestWriteRace: Writes from separate processes on one version: exactly one wins, and every
// loser gets the winner's version back (the row lock makes it wait for the winner's commit).
func TestWriteRace(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	registerSample(t, newRegistry(pool, guild), nil)
	const writers = 8
	for round := int64(1); round <= 5; round++ {
		docs := make([]Doc, writers)
		errs := make([]error, writers)
		var wg sync.WaitGroup
		for i := range writers {
			g, err := Describe(newRegistry(pool, guild), sampleSpec())
			if err != nil {
				t.Fatal(err)
			}
			wg.Go(func() {
				docs[i], errs[i] = g.Write(t.Context(), Actor{Via: ViaCLI}, Patch{
					BaseVersion: round, Values: values("count", strconv.Itoa(100*int(round)+i)),
				})
			})
		}
		wg.Wait()
		won := 0
		for i, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, ErrConflict):
				t.Fatal(err)
			case docs[i].Version != round+1:
				t.Errorf("round %d: a loser got version %d back, want %d", round, docs[i].Version, round+1)
			}
		}
		if _, version := storedRow(t, pool, guild); won != 1 || version != round+1 {
			t.Fatalf("round %d: %d won, version %d", round, won, version)
		}
	}
}

// TestUpdateRowNeedsBase: the update itself refuses a row that isn't at the base version.
func TestUpdateRowNeedsBase(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	registerSample(t, newRegistry(pool, guild), nil)
	if _, ok, err := updateRow(t.Context(), pool, guild, "sample", 2, values("count", "1"), 0); ok || err != nil {
		t.Errorf("update on a stale base: ok %v, err %v", ok, err)
	}
	if r, ok, err := updateRow(t.Context(), pool, guild, "sample", 1, values("count", "1"), 0); !ok || err != nil || r.version != 2 {
		t.Errorf("update on the base: %+v, %v, %v", r, ok, err)
	}
}

// TestSetInstallOrder: a Set that committed but hasn't installed yet holds the group, so a later
// Set can't install first and have the earlier one overwrite it with an older value.
func TestSetInstallOrder(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	live, _, g := registerSample(t, newRegistry(pool, guild), nil)
	a := Actor{UserID: 1, Via: ViaDashboard}
	committed, release := make(chan struct{}), make(chan struct{})
	var calls sync.Mutex
	first := true
	g.beforeInstall = func() {
		calls.Lock()
		isFirst := first
		first = false
		calls.Unlock()
		if isFirst {
			close(committed)
			<-release
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := g.Set(t.Context(), a, Patch{BaseVersion: 1, Values: values("count", "5")}); err != nil {
			t.Error(err)
		}
	})
	<-committed
	second := make(chan error, 1)
	go func() {
		_, err := g.Set(t.Context(), a, Patch{BaseVersion: 2, Values: values("count", "6")})
		second <- err
	}()
	// The second Set must wait for the first; give it time to (wrongly) finish.
	select {
	case err := <-second:
		t.Errorf("second Set finished while the first was installing: %v", err)
		second <- err
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if got := live.Current().Count; got != 6 {
		t.Errorf("live count = %d, want 6 (the last commit)", got)
	}
}

// TestRefusedInstallsCurrent: a refused Set still installs what the row holds, and a conflict
// with an invalid current row keeps the live value and shows the problems.
func TestRefusedInstallsCurrent(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	live, _, g := registerSample(t, newRegistry(pool, guild), nil)
	cli, err := Describe(newRegistry(pool, guild), sampleSpec())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cli.Write(t.Context(), Actor{Via: ViaCLI}, Patch{BaseVersion: 1, Values: values("count", "6")}); err != nil {
		t.Fatal(err)
	}
	a := Actor{UserID: 1, Via: ViaDashboard}
	var ve ValidationError
	if _, err = g.Set(t.Context(), a, Patch{BaseVersion: 2, Values: values("count", "-1")}); !errors.As(err, &ve) {
		t.Fatalf("invalid patch: %v", err)
	}
	if live.Current().Count != 6 || g.Snapshot().Version != 2 {
		t.Errorf("after refused patch: live count %d, snapshot version %d", live.Current().Count, g.Snapshot().Version)
	}
	// Another process leaves an invalid version 3 (as a bad migration might).
	if _, err = pool.Exec(t.Context(), `UPDATE guild_settings SET value = '{"count": -5}', version = 3
		WHERE guild_id = $1 AND grp = 'sample'`, int64(guild)); err != nil {
		t.Fatal(err)
	}
	d, err := g.Set(t.Context(), a, Patch{BaseVersion: 2, Values: values("count", "7")})
	want := []core.FieldError{core.NewFieldError("count", core.MsgText, "must not be negative")}
	if !errors.Is(err, ErrConflict) || d.Version != 3 || !sameProblems(d.Problems, want) {
		t.Fatalf("conflict on an invalid row: %+v, %v", d, err)
	}
	if s := g.Snapshot(); live.Current().Count != 6 || !sameProblems(s.Problems, want) || s.Version != 3 {
		t.Errorf("after: live count %d, snapshot %+v", live.Current().Count, s)
	}
	s := g.Snapshot()
	s.Problems[0] = core.TextError("changed")
	if g.Snapshot().Problems[0].Msg() != want[0].Msg() {
		t.Error("Snapshot shares its problems")
	}
}

func TestStored(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	r := newRegistry(pool, guild)
	if ok, err := r.Stored(t.Context(), "sample"); err != nil || ok {
		t.Fatalf("before seeding: %v, %v", ok, err)
	}
	registerSample(t, r, nil)
	if ok, err := newRegistry(pool, guild).Stored(t.Context(), "sample"); err != nil || !ok {
		t.Errorf("after seeding: %v, %v", ok, err)
	}
	if ok, err := newRegistry(pool, guild+1).Stored(t.Context(), "sample"); err != nil || ok {
		t.Errorf("another guild: %v, %v", ok, err)
	}
}
