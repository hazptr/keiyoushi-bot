package core

import (
	"errors"
	"fmt"

	"github.com/disgoorg/snowflake/v2"
)

// Settings is a module's settings group.
type Settings interface {
	Validate() error
}

// Source gives the current settings. Derive from Current per use, or rebuild what depends on
// it when the snapshot changes; never copy settings into a field at construction.
type Source[T Settings] interface {
	Current() T
}

// Fixed returns a Source that never changes. It is for tests; the bot passes live sources
// (settings.Live) once settings are in the database.
func Fixed[T Settings](v T) Source[T] {
	return fixed[T]{v: v}
}

type fixed[T Settings] struct{ v T }

func (f fixed[T]) Current() T { return f.v }

// FieldError is a Validate error about one setting, by its key in the settings group; a
// cross-field rule names the field to change. Validate returns them by value (not pointer),
// alone or joined with errors.Join.
type FieldError struct {
	Field string // the setting's key; "" for the group as a whole
	Msg   string
}

// Error is the key and the message.
func (e FieldError) Error() string {
	if e.Field == "" {
		return e.Msg
	}
	return e.Field + ": " + e.Msg
}

// Shared is the settings group several modules and services use. The guild ID is bootstrap
// configuration, not a setting.
type Shared struct {
	// StaffRoles are exempt from anti-spam and may use staff commands.
	StaffRoles []snowflake.ID
	Logs       LogChannels
}

// LogChannels are the log channels; a zero channel turns that log off.
type LogChannels struct {
	Messages      snowflake.ID // edits, deletes, bulk deletes
	Members       snowflake.ID // joins, leaves
	MemberUpdates snowflake.ID // nickname, role, server avatar changes
	Mod           snowflake.ID // bans, unbans, kicks, timeouts, cases and anti-spam alerts
}

// String describes the channels for the startup log.
func (c LogChannels) String() string {
	return fmt.Sprintf("messages=%d members=%d member_updates=%d mod=%d", c.Messages, c.Members, c.MemberUpdates, c.Mod)
}

// Validate reports zero or repeated staff roles.
func (s Shared) Validate() error {
	seen := make(map[snowflake.ID]bool, len(s.StaffRoles))
	var errs []error
	for _, id := range s.StaffRoles {
		switch {
		case id == 0:
			errs = append(errs, FieldError{Field: "staff_roles", Msg: "zero role ID"})
		case seen[id]:
			errs = append(errs, FieldError{Field: "staff_roles", Msg: fmt.Sprintf("%d listed twice", id)})
		}
		seen[id] = true
	}
	return errors.Join(errs...)
}
