package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/settings"
	"github.com/hazptr/kei-kun/internal/settingscli"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// TestSettingsCommandOffline runs the command lines that fail or finish before the database.
func TestSettingsCommandOffline(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		args     []string
		env      map[string]string
		code     int
		out, err string // err: a prefix
	}{
		{"help", []string{"settings", "help"}, nil, 0, settingscli.Usage, ""},
		{
			"usage",
			[]string{"settings", "set", "antispam"},
			nil, 2, "",
			"kei-kun settings: set takes a group, then a key and a value for each setting\n" + settingscli.Usage,
		},
		{"no subcommand", []string{"settings"}, nil, 2, "", "kei-kun settings: missing subcommand\nusage:"},
		{
			"no config",
			[]string{"settings", "show"},
			nil, 1, "",
			"kei-kun settings: config: GUILD_ID is required\nDATABASE_URL is required\n",
		},
		{
			"bad URL",
			[]string{"settings", "show"},
			map[string]string{"GUILD_ID": "1", "DATABASE_URL": "postgres://%"},
			1, "",
			"kei-kun settings: parse DATABASE_URL: ",
		},
		{
			"database down",
			[]string{"settings", "show"},
			map[string]string{"GUILD_ID": "1", "DATABASE_URL": "postgres://x@127.0.0.1:1/x?sslmode=disable"},
			1, "",
			"kei-kun settings: connect to the database: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out, errOut strings.Builder
			code := command(t.Context(), tt.args, env(tt.env), &out, &errOut, time.Now())
			if code != tt.code || out.String() != tt.out || !strings.HasPrefix(errOut.String(), tt.err) ||
				(tt.err == "") != (errOut.Len() == 0) {
				t.Errorf("= %d, out %q, err %q; want %d, %q, %q…", code, out.String(), errOut.String(), tt.code, tt.out, tt.err)
			}
		})
	}
}

// hasRow reports whether out has a show row of the columns cols (regular expressions).
func hasRow(out string, cols ...string) bool {
	return regexp.MustCompile(`(?m)^  ` + strings.Join(cols, `\s+`) + `$`).MatchString(out)
}

// cliDB is a migrated test database for the CLI, with its URL; the bot's first start seeds it
// from vars (nil: seeds nothing).
func cliDB(t *testing.T, vars map[string]string) (*pgxpool.Pool, func(string) string) {
	t.Helper()
	dsn := testdb.URL(t)
	pool, err := db.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(t.Context(), pool, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if vars != nil {
		load(t, pool, vars)
	}
	return pool, env(map[string]string{"GUILD_ID": testGuild.String(), "DATABASE_URL": dsn})
}

// cli runs `kei-kun settings args…` with get's environment.
func cli(t *testing.T, get func(string) string, args ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e strings.Builder
	code = command(t.Context(), append([]string{"settings"}, args...), get, &o, &e, time.Now())
	return code, o.String(), e.String()
}

// stored loads group's stored document.
func stored(t *testing.T, pool *pgxpool.Pool, group string) settings.Doc {
	t.Helper()
	g, ok := cliGroup(t, pool, group)
	if !ok {
		t.Fatalf("no group %s", group)
	}
	doc, err := g.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func cliGroup(t *testing.T, pool *pgxpool.Pool, group string) (*settings.Group, bool) {
	t.Helper()
	reg := settings.NewRegistry(pool, testGuild, slog.New(slog.DiscardHandler))
	if _, err := describeGroups(reg); err != nil {
		t.Fatal(err)
	}
	return reg.Group(group)
}

// TestCLIShowSetResetHistory goes through the commands against the database: what set and reset
// store, what show and history print about it.
func TestCLIShowSetResetHistory(t *testing.T) {
	t.Parallel()
	pool, get := cliDB(t, map[string]string{"HONEYPOT_CHANNEL_ID": "40"})

	code, out, errOut := cli(t, get, "show")
	if code != 0 || errOut != "" {
		t.Fatalf("show = %d, %q", code, errOut)
	}
	for _, want := range []string{
		"shared (Shared): version 1, seed at ", "\n\nantispam (Anti-spam): version 1, seed at ", "\n\nmodlog (Logging): version 1, seed at ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	for _, row := range [][]string{{"honeypot_channel", "40", "channel"}, {"shadow", "true", "bool"}, {"staff_roles", `''`, "roles"}} {
		if !hasRow(out, row...) {
			t.Errorf("show lacks the row %q:\n%s", row, out)
		}
	}

	code, out, errOut = cli(t, get, "set", "--by", "42", "antispam", "shadow", "false", "duplicate_window", "60m")
	want := "antispam saved as version 2:\n  shadow = false\n  duplicate_window = 1h0m0s\n" + settingscli.RestartHint + "\n"
	if code != 0 || out != want || errOut != "" {
		t.Fatalf("set = %d, %q, %q; want %q", code, out, errOut, want)
	}
	if doc := stored(t, pool, "antispam"); doc.Version != 2 || string(doc.Values["shadow"]) != "false" || doc.UpdatedBy != 42 {
		t.Errorf("stored %+v", doc)
	}

	// The same value again writes nothing.
	if code, out, _ = cli(t, get, "set", "antispam", "shadow", "false"); code != 0 || out != "antispam unchanged (version 2)\n" {
		t.Errorf("set again = %d, %q", code, out)
	}

	code, out, _ = cli(t, get, "reset", "antispam", "duplicate_window", "honeypot_action")
	want = "antispam saved as version 3:\n  honeypot_action reset to the default (ban)\n  duplicate_window reset to the default (30s)\n" +
		settingscli.RestartHint + "\n"
	if code != 0 || out != want {
		t.Errorf("reset = %d, %q; want %q", code, out, want)
	}
	if doc := stored(t, pool, "antispam"); doc.Version != 3 || doc.Values["duplicate_window"] != nil || doc.UpdatedBy != 0 {
		t.Errorf("stored %+v", doc)
	}

	code, out, _ = cli(t, get, "set", "shared", "staff_roles", "1, 2", "log_mod", "9")
	if code != 0 || !strings.Contains(out, "  staff_roles = 1,2\n  log_mod = 9\n") {
		t.Errorf("set shared = %d, %q", code, out)
	}
	if code, out, _ = cli(t, get, "set", "shared", "staff_roles", ""); code != 0 || !strings.Contains(out, "  staff_roles = ''\n") {
		t.Errorf("unset staff_roles = %d, %q", code, out)
	}

	code, out, _ = cli(t, get, "history", "antispam")
	stamp := ` at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d UTC\n`
	re := regexp.MustCompile(`^version 3, cli` + stamp +
		`  honeypot_action: ban -> \(default\)\n  duplicate_window: 1h0m0s -> \(default\)\n` +
		`version 2, cli by 42` + stamp +
		`  shadow: true -> false\n  duplicate_window: 30s -> 1h0m0s\n` +
		`version 1, seed` + stamp +
		`(  \w+ = .*\n)+$`)
	if code != 0 || !re.MatchString(out) || !strings.Contains(out, "  honeypot_channel = 40\n") {
		t.Errorf("history = %d:\n%s", code, out)
	}

	code, out, _ = cli(t, get, "show", "antispam")
	if code != 0 || !regexp.MustCompile(`^antispam \(Anti-spam\): version 3, cli`+stamp).MatchString(out) ||
		!hasRow(out, "shadow", "false", "bool") || !hasRow(out, "honeypot_action", "ban", `ban\|softban`, "default") {
		t.Errorf("show antispam = %d:\n%s", code, out)
	}

	// reset records --by too.
	if code, _, errOut := cli(t, get, "reset", "--by", "43", "antispam", "shadow"); code != 0 || errOut != "" {
		t.Fatalf("reset --by = %d, %q", code, errOut)
	}
	if doc := stored(t, pool, "antispam"); doc.Version != 4 || doc.UpdatedBy != 43 || doc.Values["shadow"] != nil {
		t.Errorf("after reset --by: %+v", doc)
	}
}

// TestCLIRefused: values that don't parse or validate, and unknown keys, are refused with every
// problem listed, and the database is left as it was.
func TestCLIRefused(t *testing.T) {
	t.Parallel()
	pool, get := cliDB(t, map[string]string{})
	tests := []struct {
		name string
		args []string
		err  string
	}{
		{
			"one good value, one bad",
			[]string{"set", "antispam", "shadow", "false", "duplicate_channels", "x"},
			"kei-kun settings: refused, antispam not changed:\n  duplicate_channels: want a whole number\n",
		},
		{
			"one good value, one invalid",
			[]string{"set", "antispam", "shadow", "false", "duplicate_channels", "1"},
			"kei-kun settings: refused, antispam not changed:\n  duplicate_channels: must be at least 2\n",
		},
		{
			"does not parse",
			[]string{"set", "antispam", "shadow", "maybe", "alert_role", "x"},
			"kei-kun settings: refused, antispam not changed:\n  shadow: want true or false\n  alert_role: \"x\" is not an ID\n",
		},
		{
			"unknown key",
			[]string{"set", "antispam", "shadw", "false"},
			"kei-kun settings: refused, antispam not changed:\n  unknown setting \"shadw\"; the keys are shadow, exempt_roles, honeypot_channel, " +
				"honeypot_action, honeypot_delete_messages, duplicate_channels, duplicate_window, duplicate_min_text_length, " +
				"duplicate_timeout, alert_role\n",
		},
		{
			"does not validate",
			[]string{"set", "antispam", "duplicate_channels", "1", "honeypot_action", "softban", "honeypot_delete_messages", "0s"},
			"kei-kun settings: refused, antispam not changed:\n  honeypot_delete_messages: must be above 0 with honeypot_action softban " +
				"(a softban that deletes nothing is a kick)\n  duplicate_channels: must be at least 2\n",
		},
		{
			"reset unknown key",
			[]string{"reset", "modlog", "nope"},
			"kei-kun settings: refused, modlog not changed:\n  unknown setting \"nope\"\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			code, out, errOut := cli(t, get, tt.args...)
			if code != 1 || out != "" || errOut != tt.err {
				t.Errorf("= %d, %q, %q; want 1, %q", code, out, errOut, tt.err)
			}
		})
	}
	for _, g := range []string{"antispam", "modlog"} {
		if doc := stored(t, pool, g); doc.Version != 1 {
			t.Errorf("%s at version %d after refused writes", g, doc.Version)
		}
	}
	if doc := stored(t, pool, "antispam"); string(doc.Values["shadow"]) != "true" {
		t.Errorf("shadow = %s after refused writes", doc.Values["shadow"])
	}
}

// racingEditor is a group another editor changes between the CLI's Load and its Write.
type racingEditor struct {
	*settings.Group
	t *testing.T
}

func (r racingEditor) Load(ctx context.Context) (settings.Doc, error) {
	doc, err := r.Group.Load(ctx)
	if err != nil {
		return doc, err
	}
	if _, err := r.Write(ctx, settings.Actor{Via: settings.ViaDashboard, UserID: 5},
		settings.Patch{BaseVersion: doc.Version, Values: map[string]json.RawMessage{"shadow": json.RawMessage("false")}}); err != nil {
		r.t.Errorf("racing write: %v", err)
	}
	return doc, nil
}

// TestCLIConflict: a change saved between the CLI's read and its write wins; the CLI writes
// nothing and says so.
func TestCLIConflict(t *testing.T) {
	t.Parallel()
	pool, _ := cliDB(t, map[string]string{})
	g, _ := cliGroup(t, pool, "antispam")
	var out, errOut strings.Builder
	open := func(context.Context) ([]settingscli.Editor, func(), error) {
		return []settingscli.Editor{racingEditor{Group: g, t: t}}, func() {}, nil
	}
	code := settingscli.Run(t.Context(), []string{"set", "antispam", "honeypot_channel", "40"}, open, &out, &errOut)
	want := "kei-kun settings: antispam changed since it was read (now version 2); nothing written, run the command again\n"
	if code != 1 || out.String() != "" || errOut.String() != want {
		t.Errorf("= %d, %q, %q; want %q", code, out.String(), errOut.String(), want)
	}
	if doc := stored(t, pool, "antispam"); doc.Version != 2 || doc.UpdatedBy != 5 || string(doc.Values["honeypot_channel"]) != "null" {
		t.Errorf("stored %+v", doc)
	}
}

// TestCLINotStored: before the bot's first start a group has no row (show prints the defaults,
// writes are refused), and before its migrations there are no tables at all.
func TestCLINotStored(t *testing.T) {
	t.Parallel()
	_, get := cliDB(t, nil)
	code, out, _ := cli(t, get, "show", "modlog")
	if code != 0 || !strings.HasPrefix(out, "modlog (Logging): not stored yet, the bot stores it on its first start; the defaults:\n") ||
		!hasRow(out, "message_cache_ttl", "168h0m0s", "duration", "default") {
		t.Errorf("show = %d:\n%s", code, out)
	}
	notStored := "kei-kun settings: settings group modlog isn't stored yet: start the bot once, it stores the group on its first start\n"
	for _, args := range [][]string{{"set", "modlog", "message_cache_ttl", "1h"}, {"reset", "modlog", "message_cache_ttl"}} {
		if code, out, errOut := cli(t, get, args...); code != 1 || out != "" || errOut != notStored {
			t.Errorf("%v = %d, %q, %q", args, code, out, errOut)
		}
	}
	if code, out, _ := cli(t, get, "history", "modlog"); code != 0 || out != "modlog (Logging): not stored yet, the bot stores it on its first start\n" {
		t.Errorf("history = %d, %q", code, out)
	}

	bare := env(map[string]string{"GUILD_ID": testGuild.String(), "DATABASE_URL": testdb.URL(t)})
	for _, args := range [][]string{{"show"}, {"set", "modlog", "message_cache_ttl", "1h"}, {"history", "modlog"}} {
		if code, out, errOut := cli(t, bare, args...); code != 1 || out != "" ||
			errOut != "kei-kun settings: the database has no settings yet: start the bot once\n" {
			t.Errorf("no tables, %v = %d, %q, %q", args, code, out, errOut)
		}
	}
}

// TestCLIConnection: an unknown group is a usage error once the groups are known; a refused
// login fails at once with the server's reason.
func TestCLIConnection(t *testing.T) {
	t.Parallel()
	_, get := cliDB(t, map[string]string{})
	if code, _, errOut := cli(t, get, "show", "nosuch"); code != 2 ||
		!strings.HasPrefix(errOut, "kei-kun settings: unknown group \"nosuch\"; the groups are shared, antispam, modlog\nusage:") {
		t.Errorf("unknown group = %d, %q", code, errOut)
	}
	u, err := url.Parse(get("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(u.User.Username(), "wrong")
	wrong := env(map[string]string{"GUILD_ID": testGuild.String(), "DATABASE_URL": u.String()})
	start := time.Now()
	code, out, errOut := cli(t, wrong, "show")
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "kei-kun settings: connect to the database: ") ||
		!strings.Contains(errOut, "password authentication failed") || time.Since(start) > cliConnectTimeout {
		t.Errorf("wrong password = %d, %q, %q after %v", code, out, errOut, time.Since(start))
	}
}

// TestCLIFixesInvalidGroup: show lists an invalid stored group's problems, a set that fixes
// only some of them is refused, and one that fixes all of them is stored.
func TestCLIFixesInvalidGroup(t *testing.T) {
	t.Parallel()
	pool, get := cliDB(t, map[string]string{})
	setStored(t, pool, "antispam", `{"duplicate_channels": 1, "honeypot_action": "kick", "legacy": true}`)

	code, out, _ := cli(t, get, "show", "antispam")
	if !hasRow(out, "honeypot_action", `"kick"`, `ban\|softban`, "invalid") || !hasRow(out, "legacy", "true", "unknown key") {
		t.Errorf("show:\n%s", out)
	}
	for _, want := range []string{
		"\n  invalid: the modules using it stay down until it is fixed and the bot restarted\n" +
			"    honeypot_action: want one of ban, softban\n    duplicate_channels: must be at least 2\n",
	} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("show = %d, lacks %q:\n%s", code, want, out)
		}
	}

	code, _, errOut := cli(t, get, "set", "antispam", "duplicate_channels", "2")
	if code != 1 || errOut != "kei-kun settings: refused, antispam not changed:\n  honeypot_action: want one of ban, softban\n" {
		t.Errorf("partial fix = %d, %q", code, errOut)
	}
	if code, out, errOut = cli(t, get, "set", "antispam", "duplicate_channels", "2", "honeypot_action", "softban"); code != 0 {
		t.Fatalf("fix = %d, %q, %q", code, out, errOut)
	}
	if code, out, _ = cli(t, get, "reset", "antispam", "legacy"); code != 0 || !strings.Contains(out, "  legacy removed\n") {
		t.Errorf("reset legacy = %d, %q", code, out)
	}
	doc := stored(t, pool, "antispam")
	if len(doc.Problems) != 0 || doc.Version != 3 || doc.Values["legacy"] != nil {
		t.Errorf("stored %+v", doc)
	}
	if _, out, _ = cli(t, get, "show", "antispam"); strings.Contains(out, "invalid") {
		t.Errorf("show after the fix:\n%s", out)
	}
}
