// Package settings describes the guild settings groups (ADR 0004): one spec per group, a field
// list that drives encoding, decoding, text input and the dashboard form; Live, the source
// modules read the current value from; and the registry, which stores each group in
// guild_settings (with every version in guild_settings_audit) and installs what it commits.
//
// A group's stored form is a JSON object (the document): keys [a-z0-9_], IDs as decimal
// strings, durations as core.FormatDuration writes them ("30s", "1d12h"), enums and strings
// as strings, lists as arrays, an unset ID as null. Decoding starts from the defaults and
// overlays the stored keys, so an absent key takes its default; keys no field knows are
// reported and left alone.
package settings

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// Spec describes one settings group.
type Spec[T core.Settings] struct {
	Name   string // group key, [a-z0-9-]
	Module string // the owner's Name(); "core" for shared
	Title  string
	// Default returns the defaults; they must validate. Each call returns a fresh value that
	// shares no slice with an earlier one, since it becomes a snapshot.
	Default func() T
	Fields  []Field[T]
}

// Field is one setting of T. Built by the constructors in this package; its other methods are
// unexported.
type Field[T any] interface {
	// Info describes the field for forms and text input.
	Info() FieldInfo

	encode(v *T) (json.RawMessage, error)
	// decode sets the field from a document value; the error's text is the FieldError message.
	decode(v *T, raw json.RawMessage) error
	// target is the pointer the accessor returns, for CheckSpec.
	target(v *T) any
}

// Opts are a field's descriptive options.
type Opts struct {
	Label, Help string
	// Section is the field's heading within the group's form; every field has one, and a
	// section's fields are listed together (CheckSpec).
	Section string
	// Optional lets a String be "" (unset, meaning off); a String that isn't must not be blank,
	// checked on decode before Validate. ID and list kinds are always optional (null, empty):
	// a module that needs one set says so in Validate. Other kinds can't be unset.
	Optional bool
	// MaxLen bounds String (runes), enforced on decode; 0 is no bound.
	MaxLen       int
	ChannelTypes []discord.ChannelType // picker filter
}

// Kind is a field's value type.
type Kind string

// The kinds. A new kind is a new constructor; nothing else changes.
const (
	KindBool     Kind = "bool"
	KindInt      Kind = "int"
	KindDuration Kind = "duration"
	KindString   Kind = "string"
	KindEnum     Kind = "enum"
	KindChannel  Kind = "channel"
	KindChannels Kind = "channels"
	KindRole     Kind = "role"
	KindRoles    Kind = "roles"
)

// FieldInfo describes a field.
type FieldInfo struct {
	Key, Label, Help, Section string
	Kind                      Kind
	Choices                   []Choice // an enum's values
	Optional                  bool     // may be unset: always for IDs and lists
	MaxLen                    int
	ChannelTypes              []discord.ChannelType
	Shadow                    bool // the module's shadow-mode toggle
}

// Bool is a true/false setting.
func Bool[T any](key string, f func(*T) *bool, o Opts) Field[T] {
	return newField(key, KindBool, f, o, codec[bool]{encodeJSON[bool], decodeBool})
}

// Int is a whole-number setting.
func Int[T any](key string, f func(*T) *int, o Opts) Field[T] {
	return newField(key, KindInt, f, o, codec[int]{encodeJSON[int], decodeInt})
}

// Duration is a duration setting, stored as core.FormatDuration's text ("1h30m", "1w");
// Go's form ("1h30m0s") decodes too.
func Duration[T any](key string, f func(*T) *time.Duration, o Opts) Field[T] {
	return newField(key, KindDuration, f, o, codec[time.Duration]{encodeDuration, decodeDuration})
}

// String is a text setting, at most o.MaxLen runes when that is set.
func String[T any](key string, f func(*T) *string, o Opts) Field[T] {
	return newField(key, KindString, f, o, codec[string]{encodeJSON[string], decodeString})
}

// Choice is one value of an enum and its label in forms.
type Choice struct{ Value, Label string }

// Enum is a setting that takes one of the choices' values.
func Enum[T any, E ~string](key string, f func(*T) *E, choices []Choice, o Opts) Field[T] {
	fd := newField(key, KindEnum, f, o, codec[E]{encodeEnum[E], decodeEnum[E]})
	fd.info.Choices = slices.Clone(choices)
	return fd
}

// Channel is one channel ID; 0 is unset (null).
func Channel[T any](key string, f func(*T) *snowflake.ID, o Opts) Field[T] {
	return newField(key, KindChannel, f, nullable(o), codec[snowflake.ID]{encodeID, decodeID})
}

// Channels is a list of channel IDs; empty is unset.
func Channels[T any](key string, f func(*T) *[]snowflake.ID, o Opts) Field[T] {
	return newField(key, KindChannels, f, nullable(o), codec[[]snowflake.ID]{encodeIDs, decodeIDs})
}

// Role is one role ID; 0 is unset (null).
func Role[T any](key string, f func(*T) *snowflake.ID, o Opts) Field[T] {
	return newField(key, KindRole, f, nullable(o), codec[snowflake.ID]{encodeID, decodeID})
}

// Roles is a list of role IDs; empty is unset.
func Roles[T any](key string, f func(*T) *[]snowflake.ID, o Opts) Field[T] {
	return newField(key, KindRoles, f, nullable(o), codec[[]snowflake.ID]{encodeIDs, decodeIDs})
}

// nullable marks an ID or list field optional, as those always are.
func nullable(o Opts) Opts {
	o.Optional = true
	return o
}

// Shadow is the module's shadow-mode toggle: key "shadow", a fixed label and help, section
// "Mode", and FieldInfo.Shadow set. Its default must be true (CheckSpec).
func Shadow[T any](f func(*T) *bool) Field[T] {
	fd := newField("shadow", KindBool, f, Opts{
		Label:   "Shadow mode",
		Help:    "Log and alert what it would do; act on nothing.",
		Section: "Mode",
	}, codec[bool]{encodeJSON[bool], decodeBool})
	fd.info.Shadow = true
	return fd
}

// ExemptRoles is a feature's exempt roles: key "exempt_roles", a fixed label and help, section
// "Exemptions". Members
// with any of them are skipped by the feature the way staff are, without becoming staff
// (core.Shared.IsStaff). The group's Validate checks the list with core.CheckRoles.
func ExemptRoles[T any](f func(*T) *[]snowflake.ID) Field[T] {
	return Roles("exempt_roles", f, Opts{
		Label:   "Exempt roles",
		Help:    "Members with any of these roles are skipped like staff, without being staff.",
		Section: "Exemptions",
	})
}

// codec converts one kind between its Go value and its document value.
type codec[V any] struct {
	encode func(v V) (json.RawMessage, error)
	decode func(info FieldInfo, raw json.RawMessage) (V, error)
}

type field[T, V any] struct {
	info  FieldInfo
	ptr   func(*T) *V
	codec codec[V]
}

func newField[T, V any](key string, kind Kind, ptr func(*T) *V, o Opts, c codec[V]) field[T, V] {
	return field[T, V]{
		info: FieldInfo{
			Key: key, Label: o.Label, Help: o.Help, Section: o.Section,
			Kind:         kind,
			Optional:     o.Optional,
			MaxLen:       o.MaxLen,
			ChannelTypes: slices.Clone(o.ChannelTypes),
		},
		ptr:   ptr,
		codec: c,
	}
}

func (f field[T, V]) Info() FieldInfo {
	i := f.info
	i.Choices = slices.Clone(i.Choices)
	i.ChannelTypes = slices.Clone(i.ChannelTypes)
	return i
}

func (f field[T, V]) encode(v *T) (json.RawMessage, error) { return f.codec.encode(*f.ptr(v)) }

func (f field[T, V]) decode(v *T, raw json.RawMessage) error {
	x, err := f.codec.decode(f.info, raw)
	if err != nil {
		return err
	}
	*f.ptr(v) = x
	return nil
}

func (f field[T, V]) target(v *T) any { return f.ptr(v) }
