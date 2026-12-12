package main

import (
	"context"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/antispam"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/modlog"
	"github.com/hazptr/kei-kun/internal/settings"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// defaultSettings is every group at its defaults, as fixed sources.
func defaultSettings() botSettings {
	return botSettings{
		shared:   group[core.Shared]{src: core.Fixed(settings.SharedSpec().Default())},
		antispam: group[antispam.Settings]{src: core.Fixed(antispam.DefaultSettings())},
		modlog:   group[modlog.Settings]{src: core.Fixed(modlog.DefaultSettings())},
	}
}

// record is one log record: level, message and attributes as text.
type record struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

// recorder is a slog handler keeping every record.
type recorder struct {
	mu   sync.Mutex
	recs []record
}

func (l *recorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *recorder) Handle(_ context.Context, r slog.Record) error {
	rec := record{level: r.Level, msg: r.Message, attrs: map[string]string{}}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.String()
		return true
	})
	l.mu.Lock()
	l.recs = append(l.recs, rec)
	l.mu.Unlock()
	return nil
}

func (l *recorder) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *recorder) WithGroup(string) slog.Handler      { return l }

// at returns the records at level.
func (l *recorder) at(level slog.Level) []record {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []record
	for _, r := range l.recs {
		if r.level == level {
			out = append(out, r)
		}
	}
	return out
}

const testGuild snowflake.ID = 349436576037732353

// load runs loadSettings on pool with m's variables, failing on an error.
func load(t *testing.T, pool *pgxpool.Pool, m map[string]string) (botSettings, *recorder) {
	t.Helper()
	logs := &recorder{}
	log := slog.New(logs)
	set, err := loadSettings(t.Context(), settings.NewRegistry(pool, testGuild, log), env(m), log)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	return set, logs
}

// current is each group's live value; every group must be valid.
func current(t *testing.T, set botSettings) (core.Shared, antispam.Settings, modlog.Settings) {
	t.Helper()
	if set.shared.src == nil || set.antispam.src == nil || set.modlog.src == nil {
		t.Fatalf("a group is down: %+v %+v %+v", set.shared.problems, set.antispam.problems, set.modlog.problems)
	}
	return set.shared.src.Current(), set.antispam.src.Current(), set.modlog.src.Current()
}

// TestSeedEquivalence: seeding a fresh database from an environment gives the values the
// variables used to configure directly (the old LoadConfig results, written out).
func TestSeedEquivalence(t *testing.T) {
	t.Parallel()
	asDefault, mlDefault := antispam.DefaultSettings(), modlog.DefaultSettings()
	full := antispam.Settings{
		Shadow: false, ExemptRoles: []snowflake.ID{42, 43}, HoneypotChannel: 40, HoneypotAction: antispam.ActionSoftban, HoneypotDeleteSpan: 2 * time.Hour,
		Dup: antispam.DupConfig{Channels: 4, Window: time.Minute}, DupMinTextLen: 5, DupTimeout: 90 * time.Minute,
		AlertRoleID: 41,
	}
	cases := []struct {
		name string
		set  map[string]string
		sh   core.Shared
		as   antispam.Settings
		ml   modlog.Settings
	}{
		{"nothing set", nil, core.Shared{}, asDefault, mlDefault},
		{
			"log channel fallback",
			map[string]string{"LOG_CHANNEL_ID": "1", "LOG_CHANNEL_MOD": "2", "STAFF_ROLE_IDS": "10, 11", "SHADOW_MODE": "false"},
			core.Shared{StaffRoles: []snowflake.ID{10, 11}, Logs: core.LogChannels{Messages: 1, Members: 1, MemberUpdates: 1, Mod: 2}},
			func() antispam.Settings { s := asDefault; s.Shadow = false; return s }(),
			mlDefault,
		},
		{
			"every variable",
			map[string]string{
				"STAFF_ROLE_IDS": "10", "LOG_CHANNEL_ID": "1", "LOG_CHANNEL_MESSAGES": "20", "LOG_CHANNEL_MEMBERS": "21",
				"LOG_CHANNEL_MEMBER_UPDATES": "22", "LOG_CHANNEL_MOD": "23", "SHADOW_MODE": "0", "HONEYPOT_CHANNEL_ID": "40",
				"HONEYPOT_ACTION": "SOFTBAN", "HONEYPOT_DELETE_MESSAGES": "2h", "DUPLICATE_CHANNELS": "4",
				"DUPLICATE_WINDOW": "60s", "DUPLICATE_MIN_TEXT_LENGTH": "5", "DUPLICATE_TIMEOUT": "90m",
				"ANTISPAM_ALERT_ROLE_ID": "41", "ANTISPAM_EXEMPT_ROLE_IDS": "42, 43", "LOG_IGNORED_CHANNEL_IDS": "30 31",
				"MESSAGE_CACHE_TTL": "24h",
			},
			core.Shared{StaffRoles: []snowflake.ID{10}, Logs: core.LogChannels{Messages: 20, Members: 21, MemberUpdates: 22, Mod: 23}},
			full,
			modlog.Settings{IgnoredChannels: []snowflake.ID{30, 31}, CacheTTL: 24 * time.Hour},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := base()
			maps.Copy(m, c.set)
			set, logs := load(t, testdb.Pool(t), m)
			sh, as, ml := current(t, set)
			if !reflect.DeepEqual(sh, c.sh) || !reflect.DeepEqual(as, c.as) || !reflect.DeepEqual(ml, c.ml) {
				t.Errorf("seeded\n%+v\n%+v\n%+v\nwant\n%+v\n%+v\n%+v", sh, as, ml, c.sh, c.as, c.ml)
			}
			if w := logs.at(slog.LevelWarn); len(w) != 0 {
				t.Errorf("warnings on the first start: %+v", w)
			}
		})
	}
}

// TestDatabaseWins: the first start seeds; later ones keep the stored values whatever the
// environment says, warning only for variables that are set and differ.
func TestDatabaseWins(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	m := base()
	maps.Copy(m, map[string]string{"HONEYPOT_CHANNEL_ID": "1", "DUPLICATE_CHANNELS": "4", "LOG_CHANNEL_ID": "5"})
	load(t, pool, m)

	// HONEYPOT_CHANNEL_ID changed; DUPLICATE_CHANNELS unset, so its seed (the default) differs
	// from the stored 4 without the environment saying so; LOG_CHANNEL_ID unchanged.
	m = base()
	maps.Copy(m, map[string]string{"HONEYPOT_CHANNEL_ID": "2", "LOG_CHANNEL_ID": "5"})
	set, logs := load(t, pool, m)
	sh, as, _ := current(t, set)
	if as.HoneypotChannel != 1 || as.Dup.Channels != 4 || sh.Logs.Mod != 5 {
		t.Errorf("after restart: %+v %+v", as, sh)
	}
	w := logs.at(slog.LevelWarn)
	if len(w) != 1 {
		t.Fatalf("warnings = %+v, want one", w)
	}
	want := map[string]string{
		"variable": "HONEYPOT_CHANNEL_ID", "group": "antispam", "key": "honeypot_channel",
		"fix": "kei-kun settings set antispam honeypot_channel <value>",
	}
	if !maps.Equal(w[0].attrs, want) {
		t.Errorf("warning attrs = %v, want %v", w[0].attrs, want)
	}
	loaded := map[string]map[string]string{}
	for _, r := range logs.at(slog.LevelInfo) {
		if r.msg == "settings loaded" {
			loaded[r.attrs["group"]] = r.attrs
		}
	}
	wantLoaded := map[string]map[string]string{
		"shared":   {"group": "shared", "version": "1", "seeded": "false", "valid": "true"},
		"antispam": {"group": "antispam", "version": "1", "seeded": "false", "valid": "true", "shadow": "true"},
		"modlog":   {"group": "modlog", "version": "1", "seeded": "false", "valid": "true"},
	}
	if !reflect.DeepEqual(loaded, wantLoaded) {
		t.Errorf("settings loaded records = %v, want %v", loaded, wantLoaded)
	}
	var versions int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM guild_settings_audit WHERE via = 'seed'`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 3 {
		t.Errorf("seed versions = %d, want one per group", versions)
	}
}

// TestEnvVariablesSetTheirKeys: each variable, set alone over stored defaults, differs at
// exactly the keys envSettings maps it to, and the warnings name it.
func TestEnvVariablesSetTheirKeys(t *testing.T) {
	t.Parallel()
	values := map[string]string{
		"STAFF_ROLE_IDS": "5", "LOG_CHANNEL_ID": "5", "LOG_CHANNEL_MESSAGES": "5", "LOG_CHANNEL_MEMBERS": "5",
		"LOG_CHANNEL_MEMBER_UPDATES": "5", "LOG_CHANNEL_MOD": "5", "SHADOW_MODE": "false", "HONEYPOT_CHANNEL_ID": "5",
		"HONEYPOT_ACTION": "softban", "HONEYPOT_DELETE_MESSAGES": "2h", "DUPLICATE_CHANNELS": "4",
		"DUPLICATE_WINDOW": "1m", "DUPLICATE_MIN_TEXT_LENGTH": "5", "DUPLICATE_TIMEOUT": "2h",
		"ANTISPAM_ALERT_ROLE_ID": "5", "ANTISPAM_EXEMPT_ROLE_IDS": "5", "LOG_IGNORED_CHANNEL_IDS": "5",
		"MESSAGE_CACHE_TTL": "24h",
	}
	want := map[string][]string{ // variable -> "group key", spec order
		"STAFF_ROLE_IDS":             {"shared staff_roles"},
		"LOG_CHANNEL_ID":             {"shared log_messages", "shared log_members", "shared log_member_updates", "shared log_mod"},
		"LOG_CHANNEL_MESSAGES":       {"shared log_messages"},
		"LOG_CHANNEL_MEMBERS":        {"shared log_members"},
		"LOG_CHANNEL_MEMBER_UPDATES": {"shared log_member_updates"},
		"LOG_CHANNEL_MOD":            {"shared log_mod"},
		"SHADOW_MODE":                {"antispam shadow"},
		"ANTISPAM_EXEMPT_ROLE_IDS":   {"antispam exempt_roles"},
		"HONEYPOT_CHANNEL_ID":        {"antispam honeypot_channel"},
		"HONEYPOT_ACTION":            {"antispam honeypot_action"},
		"HONEYPOT_DELETE_MESSAGES":   {"antispam honeypot_delete_messages"},
		"DUPLICATE_CHANNELS":         {"antispam duplicate_channels"},
		"DUPLICATE_WINDOW":           {"antispam duplicate_window"},
		"DUPLICATE_MIN_TEXT_LENGTH":  {"antispam duplicate_min_text_length"},
		"DUPLICATE_TIMEOUT":          {"antispam duplicate_timeout"},
		"ANTISPAM_ALERT_ROLE_ID":     {"antispam alert_role"},
		"LOG_IGNORED_CHANNEL_IDS":    {"modlog ignored_channels"},
		"MESSAGE_CACHE_TTL":          {"modlog message_cache_ttl"},
	}
	if !slices.Equal(slices.Sorted(maps.Keys(values)), slices.Sorted(maps.Keys(want))) {
		t.Fatalf("test values for %v, variables %v", slices.Sorted(maps.Keys(values)), slices.Sorted(maps.Keys(want)))
	}
	pool := testdb.Pool(t)
	load(t, pool, base())
	for v, val := range values {
		m := base()
		m[v] = val
		_, logs := load(t, pool, m)
		warns := logs.at(slog.LevelWarn)
		got := make([]string, 0, len(warns))
		for _, w := range warns {
			if w.attrs["variable"] != v {
				t.Errorf("%s: warning names %q", v, w.attrs["variable"])
			}
			got = append(got, w.attrs["group"]+" "+w.attrs["key"])
		}
		if !slices.Equal(got, want[v]) {
			t.Errorf("%s: warnings for %v, want %v", v, got, want[v])
		}
	}
}

// TestInvalidVariablesOnceStored: once a group is stored, its invalid variables are a warning,
// not a failed start; on the first start they fail it, every group's at once.
func TestInvalidVariablesOnceStored(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	bad := base()
	maps.Copy(bad, map[string]string{"HONEYPOT_ACTION": "kick", "MESSAGE_CACHE_TTL": "0s"})
	logs := &recorder{}
	_, err := loadSettings(t.Context(), settings.NewRegistry(pool, testGuild, slog.New(logs)), env(bad), slog.New(logs))
	if err == nil || !strings.Contains(err.Error(), "HONEYPOT_ACTION") || !strings.Contains(err.Error(), "message_cache_ttl") {
		t.Fatalf("first start with invalid variables: %v", err)
	}
	if n := countRows(t, pool); n != 0 {
		t.Errorf("failed first start stored %d groups", n)
	}
	// One bad variable of a later group: still nothing stored, not even the groups before it.
	one := base()
	one["DUPLICATE_WINDOW"] = "soon"
	if _, err := loadSettings(t.Context(), settings.NewRegistry(pool, testGuild, slog.New(logs)), env(one), slog.New(logs)); err == nil ||
		err.Error() != `seed settings group antispam: DUPLICATE_WINDOW: time: invalid duration "soon"` {
		t.Fatalf("first start with one invalid variable: %v", err)
	}
	if n := countRows(t, pool); n != 0 {
		t.Errorf("failed first start stored %d groups", n)
	}

	load(t, pool, base()) // seeds what's missing
	set, logs := load(t, pool, bad)
	if _, as, ml := current(t, set); as.HoneypotAction != antispam.ActionBan || ml.CacheTTL != 7*24*time.Hour {
		t.Errorf("stored values replaced: %+v %+v", as, ml)
	}
	warns := logs.at(slog.LevelWarn)
	groups := make([]string, 0, len(warns))
	for _, w := range warns {
		groups = append(groups, w.attrs["group"])
		if w.msg != "settings: invalid env ignored, group already stored" {
			t.Errorf("warning %q", w.msg)
		}
	}
	if !slices.Equal(groups, []string{"antispam", "modlog"}) {
		t.Errorf("warned for %v, want antispam and modlog", groups)
	}
}

func countRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM guild_settings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// setStored overwrites a group's stored document, as a bad migration or manual edit might.
func setStored(t *testing.T, pool *pgxpool.Pool, grp, doc string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `UPDATE guild_settings SET value = $1::jsonb WHERE guild_id = $2 AND grp = $3`,
		doc, int64(testGuild), grp); err != nil {
		t.Fatal(err)
	}
}

// health starts h, returns each module's state with its field names, and stops it.
func health(t *testing.T, set botSettings, pool *pgxpool.Pool) (map[string]core.Health, []string) {
	t.Helper()
	cfg, err := LoadConfig(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	cfg.HealthFile = filepath.Join(t.TempDir(), "health.json")
	logs := &errorCounter{}
	h, posts, err := buildHost(cfg, set, pool, discordtest.Client(&discordtest.Rest{}), readyGateway{}, slog.New(logs))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	out := map[string]core.Health{}
	rows := h.Health(t.Context())
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		out[row.Module] = row.Health
		names = append(names, row.Module)
	}
	stopHost(t, h, posts)
	if errs := logs.errors(); len(errs) != 0 {
		t.Errorf("error records: %q", errs)
	}
	return out, names
}

func fieldNames(h core.Health) []string {
	out := make([]string, 0, len(h.Fields))
	for _, f := range h.Fields {
		out = append(out, f.Name)
	}
	return out
}

// TestInvalidStoredGroup: a stored group that doesn't validate takes down only the modules
// using it, named in their health by group and key; the rest of the bot starts.
func TestInvalidStoredGroup(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	load(t, pool, base())

	setStored(t, pool, "antispam", `{"duplicate_channels": 1}`)
	differing := base()
	differing["HONEYPOT_CHANNEL_ID"] = "9"
	set, logs := load(t, pool, differing)
	if set.antispam.src != nil || set.shared.src == nil || set.modlog.src == nil {
		t.Fatalf("antispam %+v, shared %v, modlog %v", set.antispam, set.shared.src, set.modlog.src)
	}
	// An invalid group still warns about the variables that differ from it.
	if w := logs.at(slog.LevelWarn); len(w) != 1 || w[0].attrs["key"] != "honeypot_channel" {
		t.Errorf("warnings = %+v, want honeypot_channel's", w)
	}
	if e := logs.at(slog.LevelError); len(e) != 1 || e[0].attrs["group"] != "antispam" ||
		e[0].attrs["problems"] != "antispam.duplicate_channels: must be at least 2" {
		t.Errorf("error records = %+v", e)
	}
	rows, names := health(t, set, pool)
	if want := []string{"logpost", "modlog", "antispam", "mod", "status", "healthcheck", "chain", "router"}; !slices.Equal(names, want) {
		t.Errorf("health rows = %v, want %v", names, want)
	}
	if as := rows["antispam"]; as.State != core.StateDown || !slices.Equal(fieldNames(as), []string{"antispam.duplicate_channels"}) {
		t.Errorf("antispam health = %+v", as)
	}
	for _, m := range []string{"logpost", "modlog", "mod", "status"} {
		if rows[m].State != core.StateOK {
			t.Errorf("%s health = %+v", m, rows[m])
		}
	}

	// Shared invalid too: the modules using it are down, each listing every group's problems.
	setStored(t, pool, "shared", `{"staff_roles": ["1", "1"], "log_mod": "x"}`)
	set, _ = load(t, pool, base())
	if set.shared.src != nil || set.modlog.src == nil {
		t.Fatalf("shared %+v, modlog %v", set.shared, set.modlog.src)
	}
	rows, _ = health(t, set, pool)
	if ml := rows["modlog"]; ml.State != core.StateDown || !slices.Equal(fieldNames(ml), []string{"shared.log_mod", "shared.staff_roles"}) {
		t.Errorf("modlog health = %+v", ml)
	}
	want := []string{"shared.log_mod", "shared.staff_roles", "antispam.duplicate_channels"}
	if as := rows["antispam"]; as.State != core.StateDown || !slices.Equal(fieldNames(as), want) {
		t.Errorf("antispam health = %+v", as)
	}
	if md := rows["mod"]; md.State != core.StateDown || !slices.Equal(fieldNames(md), []string{"shared.log_mod", "shared.staff_roles"}) {
		t.Errorf("mod health = %+v", md)
	}
	for _, m := range []string{"logpost", "status"} {
		if rows[m].State != core.StateOK {
			t.Errorf("%s health = %+v", m, rows[m])
		}
	}
}

func TestQualify(t *testing.T) {
	t.Parallel()
	got := qualify("shared", []core.FieldError{{Field: "staff_roles", Msg: "a"}, {Msg: "b"}})
	want := []core.FieldError{{Field: "shared.staff_roles", Msg: "a"}, {Field: "shared", Msg: "b"}}
	if !slices.Equal(got, want) {
		t.Errorf("qualify = %+v, want %+v", got, want)
	}
}

// TestBuildHostSharedDown runs without a database: with shared invalid, no module that uses
// it is built (nothing touches the nil pool) and the chain is empty.
func TestBuildHostSharedDown(t *testing.T) {
	t.Parallel()
	set := defaultSettings()
	set.shared = group[core.Shared]{problems: []core.FieldError{{Field: "shared.staff_roles", Msg: "1 listed twice"}}}
	rows, names := health(t, set, nil)
	if want := []string{"logpost", "modlog", "antispam", "mod", "status", "healthcheck", "chain", "router"}; !slices.Equal(names, want) {
		t.Errorf("health rows = %v, want %v", names, want)
	}
	for _, m := range []string{"modlog", "antispam", "mod"} {
		if h := rows[m]; h.State != core.StateDown || h.Detail != "invalid settings: shared.staff_roles: 1 listed twice" {
			t.Errorf("%s health = %+v", m, h)
		}
	}
}

// TestRegisterWithoutSeed: a group with no seed function (one added after ADR 0004) stores its
// defaults, whatever the environment says, and never warns.
func TestRegisterWithoutSeed(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t)
	m := base()
	m["MESSAGE_CACHE_TTL"] = "1h"
	for range 2 {
		logs := &recorder{}
		var g group[modlog.Settings]
		e := &entry[modlog.Settings]{spec: modlog.SettingsSpec(), dst: &g}
		err := e.register(t.Context(), settings.NewRegistry(pool, testGuild, slog.New(logs)), env(m), slog.New(logs))
		if err != nil || g.src == nil || !reflect.DeepEqual(g.src.Current(), modlog.DefaultSettings()) {
			t.Fatalf("register = %+v, %v", g, err)
		}
		if w := logs.at(slog.LevelWarn); len(w) != 0 {
			t.Errorf("warnings: %+v", w)
		}
	}
}
