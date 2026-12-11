package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/antispam"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/modlog"
)

// Config is everything read from the environment (see .env.example): the bootstrap values the
// process needs, then the settings, each group validated by its owner.
type Config struct {
	Token       string
	GuildID     snowflake.ID
	DatabaseURL string
	LogLevel    slog.Level
	LogFormat   string

	Shared   core.Shared
	Antispam antispam.Settings
	Modlog   modlog.Settings
}

type envReader struct {
	get  func(string) string
	errs []error
}

func (r *envReader) str(key, def string) string {
	if v := strings.TrimSpace(r.get(key)); v != "" {
		return v
	}
	return def
}

func (r *envReader) required(key string) string {
	v := r.str(key, "")
	if v == "" {
		r.errs = append(r.errs, fmt.Errorf("%s is required", key))
	}
	return v
}

func (r *envReader) id(key string) snowflake.ID {
	v := r.str(key, "")
	if v == "" {
		return 0
	}
	id, err := snowflake.Parse(v)
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("%s: %w", key, err))
	}
	return id
}

func (r *envReader) ids(key string) []snowflake.ID {
	var out []snowflake.ID
	for _, f := range strings.FieldsFunc(r.str(key, ""), func(c rune) bool { return c == ',' || c == ' ' }) {
		id, err := snowflake.Parse(f)
		if err != nil {
			r.errs = append(r.errs, fmt.Errorf("%s: %w", key, err))
			continue
		}
		out = append(out, id)
	}
	return out
}

func (r *envReader) boolean(key string, def bool) bool {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("%s: %w", key, err))
	}
	return b
}

func (r *envReader) integer(key string, def int) int {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		// The default keeps settings validation from reporting the variable a second time.
		r.errs = append(r.errs, fmt.Errorf("%s: %w", key, err))
		return def
	}
	return n
}

func (r *envReader) duration(key string, def time.Duration) time.Duration {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		// As in integer: the default keeps validation from reporting it again.
		r.errs = append(r.errs, fmt.Errorf("%s: %w", key, err))
		return def
	}
	return d
}

// LoadConfig reads the configuration through get (os.Getenv in production).
func LoadConfig(get func(string) string) (Config, error) {
	r := &envReader{get: get}
	c := Config{
		Token:       r.required("DISCORD_TOKEN"),
		GuildID:     r.id("GUILD_ID"),
		DatabaseURL: r.required("DATABASE_URL"),
		LogFormat:   r.str("LOG_FORMAT", "json"),

		Shared: core.Shared{StaffRoles: r.ids("STAFF_ROLE_IDS")},
		Antispam: antispam.Settings{
			// Default on: a missing flag must not let a fresh deployment start banning.
			Shadow:             r.boolean("SHADOW_MODE", true),
			HoneypotChannel:    r.id("HONEYPOT_CHANNEL_ID"),
			HoneypotDeleteSpan: r.duration("HONEYPOT_DELETE_MESSAGES", time.Hour),
			Dup: antispam.DupConfig{
				Channels: r.integer("DUPLICATE_CHANNELS", 3),
				Window:   r.duration("DUPLICATE_WINDOW", 30*time.Second),
			},
			DupMinTextLen: r.integer("DUPLICATE_MIN_TEXT_LENGTH", 10),
			DupTimeout:    r.duration("DUPLICATE_TIMEOUT", time.Hour),
			AlertRoleID:   r.id("ANTISPAM_ALERT_ROLE_ID"),
		},
		Modlog: modlog.Settings{
			IgnoredChannels: r.ids("LOG_IGNORED_CHANNEL_IDS"),
			CacheTTL:        r.duration("MESSAGE_CACHE_TTL", 7*24*time.Hour),
		},
	}
	if c.GuildID == 0 && r.str("GUILD_ID", "") == "" {
		r.errs = append(r.errs, errors.New("GUILD_ID is required"))
	}
	fallback := r.id("LOG_CHANNEL_ID")
	pick := func(key string) snowflake.ID {
		if id := r.id(key); id != 0 {
			return id
		}
		return fallback
	}
	c.Shared.Logs = core.LogChannels{
		Messages:      pick("LOG_CHANNEL_MESSAGES"),
		Members:       pick("LOG_CHANNEL_MEMBERS"),
		MemberUpdates: pick("LOG_CHANNEL_MEMBER_UPDATES"),
		Mod:           pick("LOG_CHANNEL_MOD"),
	}

	act, err := antispam.ParseHoneypotAction(r.str("HONEYPOT_ACTION", "ban"))
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("HONEYPOT_ACTION: %w", err))
	}
	c.Antispam.HoneypotAction = act
	if err := c.LogLevel.UnmarshalText([]byte(r.str("LOG_LEVEL", "info"))); err != nil {
		r.errs = append(r.errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		r.errs = append(r.errs, fmt.Errorf("LOG_FORMAT %q: want json or text", c.LogFormat))
	}
	r.validate(c.Shared, c.Antispam, c.Modlog)
	return c, errors.Join(r.errs...)
}

// validate runs each settings group's own validation, keeping every error on its own.
func (r *envReader) validate(groups ...core.Settings) {
	for _, g := range groups {
		err := g.Validate()
		var joined interface{ Unwrap() []error }
		if errors.As(err, &joined) {
			r.errs = append(r.errs, joined.Unwrap()...)
		} else if err != nil {
			r.errs = append(r.errs, err)
		}
	}
}

func loadConfigFromEnv() (Config, error) { return LoadConfig(os.Getenv) }
