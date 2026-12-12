package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hazptr/kei-kun/internal/antispam"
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
	if !c.Antispam.Shadow {
		t.Error("shadow mode must default on")
	}
	if c.Antispam.HoneypotAction != antispam.ActionBan || c.Antispam.HoneypotDeleteSpan != time.Hour {
		t.Errorf("honeypot defaults: %v %v", c.Antispam.HoneypotAction, c.Antispam.HoneypotDeleteSpan)
	}
	if want := filepath.Join(os.TempDir(), "kei-kun-health.json"); c.HealthFile != want {
		t.Errorf("health file %q, want %q", c.HealthFile, want)
	}
	if c.Antispam.Dup.Channels != 3 || c.Antispam.Dup.Window != 30*time.Second || c.Modlog.CacheTTL != 7*24*time.Hour {
		t.Errorf("defaults: %+v", c)
	}
}

// TestLoadConfigDefaultsMatchSpecs: with no settings variables set, each group is its spec's
// default, so seeding an empty environment changes nothing.
func TestLoadConfigDefaultsMatchSpecs(t *testing.T) {
	t.Parallel()
	c, err := LoadConfig(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if want := settings.SharedSpec().Default(); !reflect.DeepEqual(c.Shared, want) {
		t.Errorf("shared = %+v, want %+v", c.Shared, want)
	}
	if want := antispam.DefaultSettings(); !reflect.DeepEqual(c.Antispam, want) {
		t.Errorf("antispam = %+v, want %+v", c.Antispam, want)
	}
	if want := modlog.DefaultSettings(); !reflect.DeepEqual(c.Modlog, want) {
		t.Errorf("modlog = %+v, want %+v", c.Modlog, want)
	}
}

func TestLoadConfigLogChannelFallback(t *testing.T) {
	t.Parallel()
	m := base()
	m["LOG_CHANNEL_ID"] = "1"
	m["LOG_CHANNEL_MOD"] = "2"
	m["STAFF_ROLE_IDS"] = "10, 11"
	m["SHADOW_MODE"] = "false"
	c, err := LoadConfig(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if l := c.Shared.Logs; l.Messages != 1 || l.Members != 1 || l.MemberUpdates != 1 || l.Mod != 2 {
		t.Errorf("logs: %+v", l)
	}
	if len(c.Shared.StaffRoles) != 2 || c.Antispam.Shadow {
		t.Errorf("staff %v shadow %v", c.Shared.StaffRoles, c.Antispam.Shadow)
	}
}

// TestLoadConfigErrors covers every validation path: each row breaks one variable and
// expects exactly one error naming it, or its setting key when the group's Validate rejects it.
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
		{"zero staff role", map[string]string{"STAFF_ROLE_IDS": "1, 0"}, "staff_roles"},
		{"repeated staff role", map[string]string{"STAFF_ROLE_IDS": "1, 1"}, "staff_roles"},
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
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		var joined interface{ Unwrap() []error }
		if !errors.As(err, &joined) || len(joined.Unwrap()) != 1 {
			t.Errorf("%s: want exactly one error, got %v", c.name, err)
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
	m["HONEYPOT_ACTION"] = "kick"
	m["DUPLICATE_TIMEOUT"] = "999h"
	_, err := LoadConfig(env(m))
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{"DISCORD_TOKEN", "GUILD_ID", "HONEYPOT_ACTION", "duplicate_timeout"} {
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
	}
	for _, c := range cases {
		m := base()
		maps.Copy(m, c.set)
		if _, err := LoadConfig(env(m)); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
