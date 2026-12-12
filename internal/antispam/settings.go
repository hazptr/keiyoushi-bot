package antispam

import (
	"errors"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/settings"
)

// Setting keys that Validate names.
const (
	keyHoneypotAction         = "honeypot_action"
	keyHoneypotDeleteMessages = "honeypot_delete_messages"
	keyDuplicateChannels      = "duplicate_channels"
	keyDuplicateWindow        = "duplicate_window"
	keyDuplicateMinTextLength = "duplicate_min_text_length"
	keyDuplicateTimeout       = "duplicate_timeout"
	keyExemptRoles            = "exempt_roles"
)

// Settings are anti-spam's settings.
type Settings struct {
	Shadow      bool           // log what would happen, act on nothing
	ExemptRoles []snowflake.ID // members with any of these are skipped like staff

	HoneypotChannel    snowflake.ID
	HoneypotAction     Action
	HoneypotDeleteSpan time.Duration // message history deleted with the ban

	Dup           DupConfig
	DupMinTextLen int
	DupTimeout    time.Duration
	AlertRoleID   snowflake.ID // pinged on duplicate alerts; optional
}

// maxTimeout is the longest timeout anti-spam sets: a minute under Discord's 28 days, so a
// clock running a little ahead of Discord's doesn't get it refused.
const maxTimeout = 28*core.Day - time.Minute

// maxDeleteSpan is the longest message history Discord deletes with a ban.
const maxDeleteSpan = 7 * core.Day

// Validate reports values Discord or the detector can't work with, by setting key.
func (s Settings) Validate() error {
	errs := core.CheckRoles(keyExemptRoles, s.ExemptRoles)
	switch {
	case s.HoneypotDeleteSpan < 0 || s.HoneypotDeleteSpan > maxDeleteSpan:
		errs = append(errs, core.NewFieldError(keyHoneypotDeleteMessages, core.MsgBetween, time.Duration(0), maxDeleteSpan))
	case s.HoneypotAction == ActionSoftban && s.HoneypotDeleteSpan == 0:
		errs = append(errs, core.NewFieldError(keyHoneypotDeleteMessages, core.MsgAboveZeroWhen,
			core.KeyRef(keyHoneypotAction), core.ValueRef(keyHoneypotAction, string(ActionSoftban))))
	}
	if s.DupTimeout < time.Second || s.DupTimeout > maxTimeout {
		errs = append(errs, core.NewFieldError(keyDuplicateTimeout, core.MsgBetween, time.Second, maxTimeout))
	}
	if s.Dup.Channels < 2 {
		errs = append(errs, core.NewFieldError(keyDuplicateChannels, core.MsgAtLeast, 2))
	}
	if s.Dup.Window <= 0 {
		errs = append(errs, core.NewFieldError(keyDuplicateWindow, core.MsgAboveZero))
	}
	if s.DupMinTextLen < 1 {
		errs = append(errs, core.NewFieldError(keyDuplicateMinTextLength, core.MsgAtLeast, 1))
	}
	return errors.Join(errs...)
}

// DefaultSettings are anti-spam's defaults: shadow mode on and no honeypot channel, so a fresh
// install acts on nothing.
func DefaultSettings() Settings {
	return Settings{
		Shadow:             true,
		HoneypotAction:     ActionBan,
		HoneypotDeleteSpan: time.Hour,
		Dup:                DupConfig{Channels: 3, Window: 30 * time.Second},
		DupMinTextLen:      10,
		DupTimeout:         time.Hour,
	}
}

// SettingsSpec describes anti-spam's settings group.
func SettingsSpec() settings.Spec[Settings] {
	const honeypot, dup, alerts = "Honeypot", "Duplicate messages", "Alerts"
	return settings.Spec[Settings]{
		Name:    "antispam",
		Module:  "antispam",
		Title:   "Anti-spam",
		Default: DefaultSettings,
		Fields: []settings.Field[Settings]{
			settings.Shadow(func(s *Settings) *bool { return &s.Shadow }),
			settings.Channel("honeypot_channel", func(s *Settings) *snowflake.ID { return &s.HoneypotChannel }, settings.Opts{
				Label: "Channel", Help: "Nobody should post here; threads and forum posts under it count too.",
				Section:      honeypot,
				ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildForum},
			}),
			settings.Enum(keyHoneypotAction, func(s *Settings) *Action { return &s.HoneypotAction },
				[]settings.Choice{{Value: string(ActionBan), Label: "Ban"}, {Value: string(ActionSoftban), Label: "Softban"}},
				settings.Opts{
					Label: "Action", Help: "softban bans and unbans at once, deleting recent messages.", Section: honeypot,
				}),
			settings.Duration(keyHoneypotDeleteMessages, func(s *Settings) *time.Duration { return &s.HoneypotDeleteSpan }, settings.Opts{
				Label: "Delete history", Help: "Message history deleted with the ban.", Section: honeypot,
			}),
			settings.Int(keyDuplicateChannels, func(s *Settings) *int { return &s.Dup.Channels }, settings.Opts{
				Label: "Channels", Help: "Distinct channels the same content must reach.", Section: dup,
			}),
			settings.Duration(keyDuplicateWindow, func(s *Settings) *time.Duration { return &s.Dup.Window }, settings.Opts{
				Label: "Window", Help: "How far back copies count.", Section: dup,
			}),
			settings.Int(keyDuplicateMinTextLength, func(s *Settings) *int { return &s.DupMinTextLen }, settings.Opts{
				Label: "Minimum text length", Help: "Shorter texts are ignored; attachments always count.", Section: dup,
			}),
			settings.Duration(keyDuplicateTimeout, func(s *Settings) *time.Duration { return &s.DupTimeout }, settings.Opts{
				Label: "Timeout", Help: "How long the author is timed out.", Section: dup,
			}),
			settings.Role("alert_role", func(s *Settings) *snowflake.ID { return &s.AlertRoleID }, settings.Opts{
				Label: "Alert role", Help: "Pinged on duplicate-spam alerts.", Section: alerts,
			}),
			settings.ExemptRoles(func(s *Settings) *[]snowflake.ID { return &s.ExemptRoles }),
		},
	}
}
