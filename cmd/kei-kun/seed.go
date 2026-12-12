package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/antispam"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/modlog"
	"github.com/hazptr/kei-kun/internal/settings"
)

// The settings groups' variables are only their first start's seed (ADR 0004): a group with no
// row in the database is seeded from them, and from then on the stored value wins. Each seed
// reads its group's variables through get, an unset one taking the group's default, and
// reports every bad value at once: those that don't parse by variable, those the group's
// Validate refuses by setting key.

// envSetting is a setting the environment seeds: its group and key, and the variables that set
// it, the first one set taking precedence.
type envSetting struct {
	group, key string
	vars       []string
}

// envSettings maps each seeded setting to its variables (docs/configuration.md lists the same).
func envSettings() []envSetting {
	return []envSetting{
		{"shared", "staff_roles", []string{"STAFF_ROLE_IDS"}},
		{"shared", "log_messages", []string{"LOG_CHANNEL_MESSAGES", "LOG_CHANNEL_ID"}},
		{"shared", "log_members", []string{"LOG_CHANNEL_MEMBERS", "LOG_CHANNEL_ID"}},
		{"shared", "log_member_updates", []string{"LOG_CHANNEL_MEMBER_UPDATES", "LOG_CHANNEL_ID"}},
		{"shared", "log_mod", []string{"LOG_CHANNEL_MOD", "LOG_CHANNEL_ID"}},
		{"antispam", "shadow", []string{"SHADOW_MODE"}},
		{"antispam", "exempt_roles", []string{"ANTISPAM_EXEMPT_ROLE_IDS"}},
		{"antispam", "honeypot_channel", []string{"HONEYPOT_CHANNEL_ID"}},
		{"antispam", "honeypot_action", []string{"HONEYPOT_ACTION"}},
		{"antispam", "honeypot_delete_messages", []string{"HONEYPOT_DELETE_MESSAGES"}},
		{"antispam", "duplicate_channels", []string{"DUPLICATE_CHANNELS"}},
		{"antispam", "duplicate_window", []string{"DUPLICATE_WINDOW"}},
		{"antispam", "duplicate_min_text_length", []string{"DUPLICATE_MIN_TEXT_LENGTH"}},
		{"antispam", "duplicate_timeout", []string{"DUPLICATE_TIMEOUT"}},
		{"antispam", "alert_role", []string{"ANTISPAM_ALERT_ROLE_ID"}},
		{"modlog", "ignored_channels", []string{"LOG_IGNORED_CHANNEL_IDS"}},
		{"modlog", "message_cache_ttl", []string{"MESSAGE_CACHE_TTL"}},
	}
}

// envVariable names the variable that sets group's key in get's environment: the first of its
// variables that is set (not blank, as envReader reads them; an ID of 0 is refused there, so
// a set ID variable is never one the seed passed over), or "" when none is and the seed took
// the default.
func envVariable(get func(string) string, group, key string) string {
	for _, s := range envSettings() {
		if s.group != group || s.key != key {
			continue
		}
		for _, v := range s.vars {
			if strings.TrimSpace(get(v)) != "" {
				return v
			}
		}
	}
	return ""
}

// seedShared reads the shared group: staff roles, and the log channels, each from its own
// variable or else LOG_CHANNEL_ID.
func seedShared(get func(string) string) (core.Shared, error) {
	r := &envReader{get: get}
	s := settings.SharedSpec().Default()
	s.StaffRoles = r.ids("STAFF_ROLE_IDS")
	fallback := r.id("LOG_CHANNEL_ID")
	pick := func(key string) snowflake.ID {
		if id := r.id(key); id != 0 {
			return id
		}
		return fallback
	}
	s.Logs = core.LogChannels{
		Messages:      pick("LOG_CHANNEL_MESSAGES"),
		Members:       pick("LOG_CHANNEL_MEMBERS"),
		MemberUpdates: pick("LOG_CHANNEL_MEMBER_UPDATES"),
		Mod:           pick("LOG_CHANNEL_MOD"),
	}
	r.validate(s)
	return s, errors.Join(r.errs...)
}

// seedAntispam reads anti-spam's group. SHADOW_MODE unset keeps the default (on), so a missing
// flag can't make a fresh deployment start banning.
func seedAntispam(get func(string) string) (antispam.Settings, error) {
	r := &envReader{get: get}
	d := antispam.DefaultSettings()
	s := antispam.Settings{
		Shadow:             r.boolean("SHADOW_MODE", d.Shadow),
		ExemptRoles:        r.ids("ANTISPAM_EXEMPT_ROLE_IDS"),
		HoneypotChannel:    r.id("HONEYPOT_CHANNEL_ID"),
		HoneypotDeleteSpan: r.duration("HONEYPOT_DELETE_MESSAGES", d.HoneypotDeleteSpan),
		Dup: antispam.DupConfig{
			Channels: r.integer("DUPLICATE_CHANNELS", d.Dup.Channels),
			Window:   r.duration("DUPLICATE_WINDOW", d.Dup.Window),
		},
		DupMinTextLen: r.integer("DUPLICATE_MIN_TEXT_LENGTH", d.DupMinTextLen),
		DupTimeout:    r.duration("DUPLICATE_TIMEOUT", d.DupTimeout),
		AlertRoleID:   r.id("ANTISPAM_ALERT_ROLE_ID"),
	}
	act, err := antispam.ParseHoneypotAction(r.str("HONEYPOT_ACTION", string(d.HoneypotAction)))
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("HONEYPOT_ACTION: %w", err))
		act = d.HoneypotAction // keeps Validate from reporting it again
	}
	s.HoneypotAction = act
	r.validate(s)
	return s, errors.Join(r.errs...)
}

// seedModlog reads logging's group.
func seedModlog(get func(string) string) (modlog.Settings, error) {
	r := &envReader{get: get}
	d := modlog.DefaultSettings()
	s := modlog.Settings{
		IgnoredChannels: r.ids("LOG_IGNORED_CHANNEL_IDS"),
		CacheTTL:        r.duration("MESSAGE_CACHE_TTL", d.CacheTTL),
	}
	r.validate(s)
	return s, errors.Join(r.errs...)
}

// validate runs a settings group's own validation, keeping every error on its own.
func (r *envReader) validate(s core.Settings) {
	err := s.Validate()
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		r.errs = append(r.errs, joined.Unwrap()...)
	} else if err != nil {
		r.errs = append(r.errs, err)
	}
}
