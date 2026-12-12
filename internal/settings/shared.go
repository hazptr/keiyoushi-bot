package settings

import (
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// SharedSpec is the spec of core.Shared, the group several modules use: staff roles and the
// log channels. Unset log channels turn that log off.
func SharedSpec() Spec[core.Shared] {
	logs := []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews}
	logChannel := func(key string, f func(*core.LogChannels) *snowflake.ID, label, help string) Field[core.Shared] {
		return Channel(key, func(s *core.Shared) *snowflake.ID { return f(&s.Logs) }, Opts{
			Label: label, Help: help, Section: "Log channels", ChannelTypes: logs,
		})
	}
	return Spec[core.Shared]{
		Name:    "shared",
		Module:  "core",
		Title:   "Shared",
		Default: func() core.Shared { return core.Shared{} },
		Fields: []Field[core.Shared]{
			Roles("staff_roles", func(s *core.Shared) *[]snowflake.ID { return &s.StaffRoles }, Opts{
				Label:   "Staff roles",
				Help:    "Count as staff, besides the server owner and Administrators.",
				Section: "Staff",
			}),
			logChannel("log_messages", func(l *core.LogChannels) *snowflake.ID { return &l.Messages },
				"Messages", "Edits, deletes and bulk deletes."),
			logChannel("log_members", func(l *core.LogChannels) *snowflake.ID { return &l.Members },
				"Members", "Joins and leaves."),
			logChannel("log_member_updates", func(l *core.LogChannels) *snowflake.ID { return &l.MemberUpdates },
				"Member updates", "Nickname, role and server avatar changes."),
			logChannel("log_mod", func(l *core.LogChannels) *snowflake.ID { return &l.Mod },
				"Mod actions", "Bans, unbans, kicks, timeouts, cases and anti-spam alerts."),
		},
	}
}
