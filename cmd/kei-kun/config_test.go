package main

import (
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hazptr/kei-kun/internal/antispam"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/modlog"
	"github.com/hazptr/kei-kun/internal/settings"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func base() map[string]string {
	return map[string]string{
		"DISCORD_TOKEN": "t",
		"GUILD_ID":      "349436576037732353",
		"DATABASE_URL":  "postgres://x",
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	t.Parallel()
	c, err := LoadConfig(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(os.TempDir(), "kei-kun-health.json"); c.HealthFile != want {
		t.Errorf("health file %q, want %q", c.HealthFile, want)
	}
	if c.LogLevel != slog.LevelInfo || c.LogFormat != "json" {
		t.Errorf("logging: %v %q", c.LogLevel, c.LogFormat)
	}
	if c.Dashboard.On() {
		t.Errorf("dashboard on without DASHBOARD_BASE_URL: %+v", c.Dashboard)
	}
}

func TestLoadConfigDashboard(t *testing.T) {
	t.Parallel()
	m := base()
	m["DASHBOARD_BASE_URL"] = "https://dash.example/"
	c, err := LoadConfig(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if d := c.Dashboard; !d.On() || d.BaseURL != "https://dash.example" || d.Listen != "127.0.0.1:8080" || d.WebDir != "/web" {
		t.Errorf("dashboard %+v", d)
	}
}

// seedAll runs every group's seed on m.
func seedAll(m map[string]string) (core.Shared, antispam.Settings, modlog.Settings, error) {
	sh, errShared := seedShared(env(m))
	as, errAntispam := seedAntispam(env(m))
	ml, errModlog := seedModlog(env(m))
	return sh, as, ml, errors.Join(errShared, errAntispam, errModlog)
}

// leaves flattens joined errors.
func leaves(err error) []error {
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		if err == nil {
			return nil
		}
		return []error{err}
	}
	var out []error
	for _, e := range joined.Unwrap() {
		out = append(out, leaves(e)...)
	}
	return out
}

// TestSeedDefaultsMatchSpecs: with no settings variables set, each group's seed is its spec's
// default, so seeding an empty environment stores the defaults.
func TestSeedDefaultsMatchSpecs(t *testing.T) {
	t.Parallel()
	sh, as, ml, err := seedAll(base())
	if err != nil {
		t.Fatal(err)
	}
	if want := settings.SharedSpec().Default(); !reflect.DeepEqual(sh, want) {
		t.Errorf("shared = %+v, want %+v", sh, want)
	}
	if want := antispam.DefaultSettings(); !reflect.DeepEqual(as, want) {
		t.Errorf("antispam = %+v, want %+v", as, want)
	}
	if want := modlog.DefaultSettings(); !reflect.DeepEqual(ml, want) {
		t.Errorf("modlog = %+v, want %+v", ml, want)
	}
}

func TestSeedLogChannelFallback(t *testing.T) {
	t.Parallel()
	m := base()
	m["LOG_CHANNEL_ID"] = "1"
	m["LOG_CHANNEL_MOD"] = "2"
	m["STAFF_ROLE_IDS"] = "10, 11"
	m["SHADOW_MODE"] = "false"
	sh, as, _, err := seedAll(m)
	if err != nil {
		t.Fatal(err)
	}
	if l := sh.Logs; l.Messages != 1 || l.Members != 1 || l.MemberUpdates != 1 || l.Mod != 2 {
		t.Errorf("logs: %+v", l)
	}
	if len(sh.StaffRoles) != 2 || as.Shadow {
		t.Errorf("staff %v shadow %v", sh.StaffRoles, as.Shadow)
	}
}

// TestEnvSettingsDocumented: every seeded setting's variables are the ones
// docs/configuration.md gives for its group and key, and the page documents no other.
func TestEnvSettingsDocumented(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile("../../docs/configuration.md")
	if err != nil {
		t.Fatal(err)
	}
	// A row: | `VARIABLE` | `group` `key` | ...
	row := regexp.MustCompile("(?m)^\\| `([A-Z_]+)` \\| `([a-z0-9-]+)` `([a-z0-9_]+)` \\|")
	documented := map[string]string{}
	for _, m := range row.FindAllStringSubmatch(string(page), -1) {
		documented[m[1]] = m[2] + " " + m[3]
	}
	mapped := map[string]string{}
	for _, s := range envSettings() {
		mapped[s.vars[0]] = s.group + " " + s.key
	}
	if !reflect.DeepEqual(documented, mapped) {
		t.Errorf("configuration.md documents %v, envSettings maps %v", documented, mapped)
	}
	// LOG_CHANNEL_ID is the one fallback, of the four log channels.
	fallbacks := map[string][]string{
		"shared log_messages":       {"LOG_CHANNEL_MESSAGES", "LOG_CHANNEL_ID"},
		"shared log_members":        {"LOG_CHANNEL_MEMBERS", "LOG_CHANNEL_ID"},
		"shared log_member_updates": {"LOG_CHANNEL_MEMBER_UPDATES", "LOG_CHANNEL_ID"},
		"shared log_mod":            {"LOG_CHANNEL_MOD", "LOG_CHANNEL_ID"},
	}
	got := map[string][]string{}
	for _, s := range envSettings() {
		if len(s.vars) > 1 {
			got[s.group+" "+s.key] = s.vars
		}
	}
	if !reflect.DeepEqual(got, fallbacks) {
		t.Errorf("settings with a fallback = %v, want %v", got, fallbacks)
	}
}

// TestSeedsReadMappedVariables: the variables each group's seed reads are exactly those
// envSettings maps to the group's keys, both ways.
func TestSeedsReadMappedVariables(t *testing.T) {
	t.Parallel()
	mapped := map[string][]string{}
	for _, s := range envSettings() {
		for _, v := range s.vars {
			if !slices.Contains(mapped[s.group], v) {
				mapped[s.group] = append(mapped[s.group], v)
			}
		}
	}
	read := map[string][]string{}
	for _, g := range settingsList(&botSettings{}) {
		get := func(k string) string {
			if !slices.Contains(read[g.name()], k) {
				read[g.name()] = append(read[g.name()], k)
			}
			return ""
		}
		if err := g.checkSeed(get); err != nil {
			t.Fatalf("%s: %v", g.name(), err)
		}
	}
	for grp := range mapped {
		slices.Sort(mapped[grp])
	}
	for grp := range read {
		slices.Sort(read[grp])
	}
	if !reflect.DeepEqual(read, mapped) {
		t.Errorf("seeds read %v, envSettings maps %v", read, mapped)
	}
}

func TestEnvVariable(t *testing.T) {
	t.Parallel()
	m := map[string]string{"LOG_CHANNEL_ID": "1", "LOG_CHANNEL_MOD": "2", "SHADOW_MODE": " ", "LOG_CHANNEL_MEMBER_UPDATES": "0"}
	for _, c := range []struct{ group, key, want string }{
		{"shared", "log_mod", "LOG_CHANNEL_MOD"},
		{"shared", "log_members", "LOG_CHANNEL_ID"},
		{"antispam", "shadow", ""},                                     // blank is unset
		{"shared", "log_member_updates", "LOG_CHANNEL_MEMBER_UPDATES"}, // 0 counts as set: the seed refuses it
		{"antispam", "nope", ""},
	} {
		if got := envVariable(env(m), c.group, c.key); got != c.want {
			t.Errorf("envVariable(%s, %s) = %q, want %q", c.group, c.key, got, c.want)
		}
	}
}

// TestLoadConfigErrors covers every validation path of the process configuration and the
// seeds: each row breaks one variable and expects exactly one error naming it, or its setting
// key when the group's Validate rejects it.
func TestLoadConfigErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		set  map[string]string // "" deletes the variable
		key  string            // the error names it
	}{
		{"token missing", map[string]string{"DISCORD_TOKEN": ""}, "DISCORD_TOKEN"},
		{"database URL missing", map[string]string{"DATABASE_URL": ""}, "DATABASE_URL"},
		{"guild missing", map[string]string{"GUILD_ID": ""}, "GUILD_ID"},
		{"guild not a number", map[string]string{"GUILD_ID": "abc"}, "GUILD_ID"},
		{"guild zero", map[string]string{"GUILD_ID": "0"}, "GUILD_ID"},
		{"guild zero, padded", map[string]string{"GUILD_ID": "000"}, "GUILD_ID"},
		{"relative health file", map[string]string{"HEALTH_FILE": "health.json"}, "HEALTH_FILE"},
		{"honeypot channel not a number", map[string]string{"HONEYPOT_CHANNEL_ID": "#spam"}, "HONEYPOT_CHANNEL_ID"},
		{"alert role not a number", map[string]string{"ANTISPAM_ALERT_ROLE_ID": "mods"}, "ANTISPAM_ALERT_ROLE_ID"},
		{"fallback log channel not a number", map[string]string{"LOG_CHANNEL_ID": "x"}, "LOG_CHANNEL_ID"},
		{"category log channel not a number", map[string]string{"LOG_CHANNEL_MOD": "x"}, "LOG_CHANNEL_MOD"},
		{"bad entry in staff roles", map[string]string{"STAFF_ROLE_IDS": "1, x 3"}, "STAFF_ROLE_IDS"},
		{"bad entry in ignored channels", map[string]string{"LOG_IGNORED_CHANNEL_IDS": "1,-2"}, "LOG_IGNORED_CHANNEL_IDS"},
		{"boolean", map[string]string{"SHADOW_MODE": "maybe"}, "SHADOW_MODE"},
		{"integer", map[string]string{"DUPLICATE_MIN_TEXT_LENGTH": "ten"}, "DUPLICATE_MIN_TEXT_LENGTH"},
		{"integer, not whole", map[string]string{"DUPLICATE_MIN_TEXT_LENGTH": "1.5"}, "DUPLICATE_MIN_TEXT_LENGTH"},
		{"duration", map[string]string{"MESSAGE_CACHE_TTL": "7d"}, "MESSAGE_CACHE_TTL"},
		{"duration, window", map[string]string{"DUPLICATE_WINDOW": "30"}, "DUPLICATE_WINDOW"},
		{"cache TTL zero", map[string]string{"MESSAGE_CACHE_TTL": "0s"}, "message_cache_ttl"},
		{"cache TTL negative", map[string]string{"MESSAGE_CACHE_TTL": "-1h"}, "message_cache_ttl"},
		{"honeypot action", map[string]string{"HONEYPOT_ACTION": "kick"}, "HONEYPOT_ACTION"},
		{"log level", map[string]string{"LOG_LEVEL": "loud"}, "LOG_LEVEL"},
		{"log format", map[string]string{"LOG_FORMAT": "xml"}, "LOG_FORMAT"},
		{"honeypot delete span negative", map[string]string{"HONEYPOT_DELETE_MESSAGES": "-1s"}, "honeypot_delete_messages"},
		{"honeypot delete span over 7 days", map[string]string{"HONEYPOT_DELETE_MESSAGES": "168h1s"}, "honeypot_delete_messages"},
		{"duplicate channels below 2", map[string]string{"DUPLICATE_CHANNELS": "1"}, "duplicate_channels"},
		{"duplicate timeout zero", map[string]string{"DUPLICATE_TIMEOUT": "0s"}, "duplicate_timeout"},
		{"duplicate timeout under 1s", map[string]string{"DUPLICATE_TIMEOUT": "999ms"}, "duplicate_timeout"},
		{"duplicate timeout of 28 days", map[string]string{"DUPLICATE_TIMEOUT": "672h"}, "duplicate_timeout"},
		{"duplicate window zero", map[string]string{"DUPLICATE_WINDOW": "0s"}, "duplicate_window"},
		{"duplicate text length zero", map[string]string{"DUPLICATE_MIN_TEXT_LENGTH": "0"}, "duplicate_min_text_length"},
		{"softban without history", map[string]string{"HONEYPOT_ACTION": "softban", "HONEYPOT_DELETE_MESSAGES": "0"}, "honeypot_delete_messages"},
		{"zero staff role", map[string]string{"STAFF_ROLE_IDS": "1, 0"}, "STAFF_ROLE_IDS"},
		{"zero log channel", map[string]string{"LOG_CHANNEL_MOD": "0"}, "LOG_CHANNEL_MOD"},
		{"guild above the ID range", map[string]string{"GUILD_ID": "9223372036854775808"}, "GUILD_ID"},
		{"honeypot channel above the ID range", map[string]string{"HONEYPOT_CHANNEL_ID": "9223372036854775808"}, "HONEYPOT_CHANNEL_ID"},
		{"staff role above the ID range", map[string]string{"STAFF_ROLE_IDS": "1 18446744073709551615"}, "STAFF_ROLE_IDS"},
		{"repeated staff role", map[string]string{"STAFF_ROLE_IDS": "1, 1"}, "staff_roles"},
		{"bad entry in exempt roles", map[string]string{"ANTISPAM_EXEMPT_ROLE_IDS": "1, mods"}, "ANTISPAM_EXEMPT_ROLE_IDS"},
		{"zero exempt role", map[string]string{"ANTISPAM_EXEMPT_ROLE_IDS": "0"}, "ANTISPAM_EXEMPT_ROLE_IDS"},
		{"repeated exempt role", map[string]string{"ANTISPAM_EXEMPT_ROLE_IDS": "2 2"}, "exempt_roles"},
		{"dashboard over http elsewhere", map[string]string{"DASHBOARD_BASE_URL": "http://dash.example"}, "DASHBOARD_BASE_URL"},
		{"dashboard listen", map[string]string{"DASHBOARD_BASE_URL": "https://d.example", "DASHBOARD_LISTEN": "8080"}, "DASHBOARD_LISTEN"},
		{"dashboard web dir", map[string]string{"DASHBOARD_BASE_URL": "https://d.example", "DASHBOARD_WEB_DIR": "dist"}, "DASHBOARD_WEB_DIR"},
	}
	for _, c := range cases {
		m := base()
		for k, v := range c.set {
			if v == "" {
				delete(m, k)
				continue
			}
			m[k] = v
		}
		_, err := LoadConfig(env(m))
		_, _, _, seedErr := seedAll(m)
		err = errors.Join(err, seedErr)
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		if n := len(leaves(err)); n != 1 {
			t.Errorf("%s: want exactly one error, got %d: %v", c.name, n, err)
		}
		if !strings.Contains(err.Error(), c.key) {
			t.Errorf("%s: error does not name %s: %v", c.name, c.key, err)
		}
	}
}

func TestLoadConfigAllErrorsAtOnce(t *testing.T) {
	t.Parallel()
	m := base()
	delete(m, "DISCORD_TOKEN")
	m["GUILD_ID"] = "abc"
	m["LOG_FORMAT"] = "xml"
	_, err := LoadConfig(env(m))
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{"DISCORD_TOKEN", "GUILD_ID", "LOG_FORMAT"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

// TestSeedAllErrorsAtOnce: a group's seed reports its unparsable variables and Validate's
// problems together.
func TestSeedAllErrorsAtOnce(t *testing.T) {
	t.Parallel()
	m := base()
	m["HONEYPOT_ACTION"] = "kick"
	m["DUPLICATE_TIMEOUT"] = "999h"
	m["DUPLICATE_WINDOW"] = "soon"
	_, err := seedAntispam(env(m))
	if n := len(leaves(err)); n != 3 {
		t.Fatalf("want 3 errors, got %d: %v", n, err)
	}
	for _, want := range []string{"HONEYPOT_ACTION", "DUPLICATE_WINDOW", "duplicate_timeout"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

// TestLoadConfigLimits checks that the documented limits themselves are accepted.
func TestLoadConfigLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		set  map[string]string
	}{
		{"no deleted history", map[string]string{"HONEYPOT_DELETE_MESSAGES": "0"}},
		{"7 days of history", map[string]string{"HONEYPOT_DELETE_MESSAGES": "168h"}},
		{"shortest timeout", map[string]string{"DUPLICATE_TIMEOUT": "1s"}},
		{"longest timeout", map[string]string{"DUPLICATE_TIMEOUT": "671h59m"}},
		{"shortest text length", map[string]string{"DUPLICATE_MIN_TEXT_LENGTH": "1"}},
		{"two channels", map[string]string{"DUPLICATE_CHANNELS": "2"}},
		{"text log format, debug level", map[string]string{"LOG_FORMAT": "text", "LOG_LEVEL": "DEBUG"}},
		{"padded values", map[string]string{"SHADOW_MODE": " 0 ", "STAFF_ROLE_IDS": " 1 ,2 "}},
		{"largest IDs", map[string]string{"GUILD_ID": "9223372036854775807", "HONEYPOT_CHANNEL_ID": "9223372036854775807"}},
	}
	for _, c := range cases {
		m := base()
		maps.Copy(m, c.set)
		_, cfgErr := LoadConfig(env(m))
		_, _, _, seedErr := seedAll(m)
		if err := errors.Join(cfgErr, seedErr); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
