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

// Fixed returns a Source that never changes: for tests, and for a stand-in when a stored group
// is invalid. Otherwise the bot passes live sources (settings.Live).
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
	// StaffRoles make their members staff (IsStaff), besides the owner and Administrators.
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

// Validate reports zero or repeated staff roles.
func (s Shared) Validate() error {
	return errors.Join(CheckRoles("staff_roles", s.StaffRoles)...)
}

// CheckRoles reports zero or repeated IDs in the role list under key, as FieldErrors. Every
// role-list setting's Validate uses it (exempt_roles included).
func CheckRoles(key string, ids []snowflake.ID) []error {
	seen := make(map[snowflake.ID]bool, len(ids))
	var errs []error
	for _, id := range ids {
		switch {
		case id == 0:
			errs = append(errs, FieldError{Field: key, Msg: "zero role ID"})
		case seen[id]:
			errs = append(errs, FieldError{Field: key, Msg: fmt.Sprintf("%d listed twice", id)})
		}
		seen[id] = true
	}
	return errs
}
