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

// Fixed returns a Source that never changes (settings from the environment).
func Fixed[T Settings](v T) Source[T] {
	return fixed[T]{v: v}
}

type fixed[T Settings] struct{ v T }

func (f fixed[T]) Current() T { return f.v }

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

// Validate reports zero or repeated staff roles.
func (s Shared) Validate() error {
	seen := make(map[snowflake.ID]bool, len(s.StaffRoles))
	var errs []error
	for _, id := range s.StaffRoles {
		switch {
		case id == 0:
			errs = append(errs, errors.New("staff roles: zero role ID"))
		case seen[id]:
			errs = append(errs, fmt.Errorf("staff roles: %d listed twice", id))
		}
		seen[id] = true
	}
	return errors.Join(errs...)
}
