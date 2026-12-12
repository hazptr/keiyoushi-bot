package modlog

import (
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/settings"
)

// keyMessageCacheTTL is the setting key Validate names.
const keyMessageCacheTTL = "message_cache_ttl"

// Settings are modlog's settings. The log channels are shared (core.Shared.Logs).
type Settings struct {
	IgnoredChannels []snowflake.ID // no message logging (log channels are always ignored)
	CacheTTL        time.Duration
}

// Validate implements core.Settings.
func (s Settings) Validate() error {
	if s.CacheTTL <= 0 {
		// A purge with a TTL of 0 or less empties the cache on every run.
		return core.NewFieldError(keyMessageCacheTTL, core.MsgAboveZero)
	}
	return nil
}

// DefaultSettings are modlog's defaults: a week of cached messages, no channel ignored.
func DefaultSettings() Settings {
	return Settings{CacheTTL: 7 * 24 * time.Hour}
}

// SettingsSpec describes modlog's settings group. It only observes, so it has no shadow mode.
func SettingsSpec() settings.Spec[Settings] {
	const section = "Message logging"
	return settings.Spec[Settings]{
		Name:    "modlog",
		Module:  "modlog",
		Title:   "Logging",
		Default: DefaultSettings,
		Fields: []settings.Field[Settings]{
			settings.Channels("ignored_channels", func(s *Settings) *[]snowflake.ID { return &s.IgnoredChannels }, settings.Opts{
				Label: "Ignored channels", Help: "Edits and deletes here aren't logged or cached.", Section: section,
			}),
			settings.Duration(keyMessageCacheTTL, func(s *Settings) *time.Duration { return &s.CacheTTL }, settings.Opts{
				Label: "Message cache", Help: "How long message content is kept for edit and delete logs.", Section: section,
			}),
		},
	}
}
