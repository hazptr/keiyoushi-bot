package main

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/dashboard"
)

// Config is the process configuration, read from the environment at every start (see
// .env.example). The settings groups live in the database (ADR 0004).
type Config struct {
	Token       string
	GuildID     snowflake.ID
	DatabaseURL string
	LogLevel    slog.Level
	LogFormat   string
	// HealthFile is where the bot writes the report `kei-kun healthcheck` reads.
	HealthFile string
	// Dashboard is off unless DASHBOARD_BASE_URL is set.
	Dashboard dashboard.Config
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

// parseID parses one ID: a decimal snowflake from 1 to math.MaxInt64 (the database's BIGINT).
// 0 is refused rather than read as unset, so an ID variable that is set always counts.
func parseID(s string) (snowflake.ID, error) {
	id, err := snowflake.Parse(s)
	switch {
	case err != nil:
		return 0, fmt.Errorf("not an ID: %w", err)
	case id == 0:
		return 0, errors.New("0: not an ID (empty for none)")
	case uint64(id) > math.MaxInt64:
		return 0, fmt.Errorf("%s: above the largest ID (%d)", s, int64(math.MaxInt64))
	}
	return id, nil
}

func (r *envReader) id(key string) snowflake.ID {
	v := r.str(key, "")
	if v == "" {
		return 0
	}
	id, err := parseID(v)
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("%s: %w", key, err))
	}
	return id
}

func (r *envReader) ids(key string) []snowflake.ID {
	var out []snowflake.ID
	for _, f := range strings.FieldsFunc(r.str(key, ""), func(c rune) bool { return c == ',' || c == ' ' }) {
		id, err := parseID(f)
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

// LoadConfig reads the process configuration through get (os.Getenv in production). The
// settings groups are read from the database; their variables only seed it (seed.go).
func LoadConfig(get func(string) string) (Config, error) {
	r := &envReader{get: get}
	c := Config{
		Token:       r.required("DISCORD_TOKEN"),
		GuildID:     r.guildID(),
		DatabaseURL: r.required("DATABASE_URL"),
		LogFormat:   r.str("LOG_FORMAT", "json"),
		HealthFile:  r.healthFile(),
	}
	if err := c.LogLevel.UnmarshalText([]byte(r.str("LOG_LEVEL", "info"))); err != nil {
		r.errs = append(r.errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		r.errs = append(r.errs, fmt.Errorf("LOG_FORMAT %q: want json or text", c.LogFormat))
	}
	dash, err := dashboard.ParseConfig(r.str("DASHBOARD_BASE_URL", ""), r.str("DASHBOARD_LISTEN", ""),
		r.str("DASHBOARD_WEB_DIR", ""))
	if err != nil {
		r.errs = append(r.errs, err)
	}
	c.Dashboard = dash
	return c, errors.Join(r.errs...)
}

// guildID is GUILD_ID, which is required. id refuses 0 (it names no guild: every event would be
// dropped as another guild's) and IDs above the database's range.
func (r *envReader) guildID() snowflake.ID {
	if r.str("GUILD_ID", "") == "" {
		r.errs = append(r.errs, errors.New("GUILD_ID is required"))
		return 0
	}
	return r.id("GUILD_ID")
}

// CLIConfig is what `kei-kun settings` reads from the environment: the guild and the database,
// as the bot reads them. In the bot's container they are the bot's own.
type CLIConfig struct {
	GuildID     snowflake.ID
	DatabaseURL string
}

// LoadCLIConfig reads the CLI's configuration through get.
func LoadCLIConfig(get func(string) string) (CLIConfig, error) {
	r := &envReader{get: get}
	c := CLIConfig{GuildID: r.guildID(), DatabaseURL: r.required("DATABASE_URL")}
	return c, errors.Join(r.errs...)
}

// healthFile is HEALTH_FILE, by default in the temporary directory; an absolute path, so the
// bot and the healthcheck subcommand (which reads only this) agree whatever their directory.
func (r *envReader) healthFile() string {
	v := r.str("HEALTH_FILE", filepath.Join(os.TempDir(), "kei-kun-health.json"))
	if !filepath.IsAbs(v) {
		r.errs = append(r.errs, fmt.Errorf("HEALTH_FILE %q: want an absolute path", v))
	}
	return v
}

func loadConfigFromEnv() (Config, error) { return LoadConfig(os.Getenv) }
