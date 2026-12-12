package core

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FieldError is a problem with one setting, by its key in the settings group; a cross-field
// rule names the field to change. Validate returns them by value (not pointer), alone or joined
// with errors.Join; decoding and text parsing report theirs the same way.
//
// The message is a catalog ID and typed arguments, so it is written once and each editor
// renders it: Error (the CLI, logs) in English with keys and values ("honeypot_delete_messages:
// must be above 0 when honeypot_action is softban"), the dashboard with labels and choice labels
// ("Delete history must be above 0 when Action is Softban."). Build it with NewFieldError.
type FieldError struct {
	Field string // the setting's key; "" for the group as a whole
	ID    MsgID
	// Args fill the message's %s verbs in order: a Ref (another setting, or values of one), a
	// Quoted (text from input), a time.Duration, a number. A string arg is text as it is, for
	// MsgText only. Read-only once built: copies of a FieldError share them.
	Args []any
}

// NewFieldError is a FieldError about the setting key ("" for the group) with message id and
// its args.
func NewFieldError(key string, id MsgID, args ...any) FieldError {
	return FieldError{Field: key, ID: id, Args: args}
}

// TextError is a group-level FieldError whose message is text as it is (MsgText): an error
// from outside the catalog, passed on.
func TextError(text string) FieldError { return NewFieldError("", MsgText, text) }

// Error is the key and the English message as Msg gives it.
func (e FieldError) Error() string {
	if e.Field == "" {
		return e.Msg()
	}
	return e.Field + ": " + e.Msg()
}

// Msg is the English message with each Ref as its key or values: the CLI's and the logs' form.
func (e FieldError) Msg() string { return e.Render(English, Ref.String) }

// Render is the message as catalog has it for e.ID (English's text when catalog is nil or
// doesn't have it), each %s filled with an arg: a Ref as ref renders it, the rest as ArgText
// does.
func (e FieldError) Render(catalog func(MsgID) string, ref func(Ref) string) string {
	var format string
	if catalog != nil {
		format = catalog(e.ID)
	}
	if format == "" {
		format = English(e.ID)
	}
	args := make([]any, len(e.Args))
	for i, a := range e.Args {
		if r, ok := a.(Ref); ok {
			args[i] = ref(r)
			continue
		}
		args[i] = ArgText(a)
	}
	return fmt.Sprintf(format, args...)
}

// ArgText is an argument other than a Ref as text: a Quoted in Go quotes, a duration as
// FormatDuration writes it, a number in decimal, a string as it is.
func ArgText(a any) string {
	switch v := a.(type) {
	case Quoted:
		return strconv.Quote(string(v))
	case time.Duration:
		return FormatDuration(v)
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

// Quoted is a FieldError argument holding text from input, shown quoted.
type Quoted string

// Ref is a FieldError argument naming a setting of the same group (KeyRef) or values of one
// (ValueRef), so each editor names it its own way.
type Ref struct {
	Key    string
	Values []string // none: the setting itself
}

// KeyRef names the setting key.
func KeyRef(key string) Ref { return Ref{Key: key} }

// ValueRef names values of the setting key: one, or a list ("one of %s").
func ValueRef(key string, values ...string) Ref { return Ref{Key: key, Values: values} }

// String is the key, or the values joined with ", ".
func (r Ref) String() string {
	if len(r.Values) == 0 {
		return r.Key
	}
	return strings.Join(r.Values, ", ")
}

// MsgID identifies a FieldError message. IDs are stable: a translation catalog is keyed by
// them, so a changed meaning gets a new ID, while the English text may be reworded.
type MsgID string

// The messages, generic so every group's rules share them. Each follows the setting's name
// ("Window must be above 0"): lowercase, terse, no final period. A new rule reuses one or adds
// an ID here and its text to englishCatalog.
const (
	MsgText          MsgID = "text"  // %s: text as it is, not translated
	MsgUnset         MsgID = "unset" // the value must be set
	MsgNotBool       MsgID = "not_bool"
	MsgNotInt        MsgID = "not_int"
	MsgNotDuration   MsgID = "not_duration"
	MsgNotString     MsgID = "not_string"
	MsgNotIDOrNull   MsgID = "not_id_or_null" // a stored ID of the wrong type
	MsgNotIDList     MsgID = "not_id_list"    // a stored list of the wrong type
	MsgBlank         MsgID = "blank"
	MsgPadded        MsgID = "padded"
	MsgControl       MsgID = "control"
	MsgTooLong       MsgID = "too_long"      // %s: the most characters
	MsgNotChoice     MsgID = "not_choice"    // %s: ValueRef of the choices
	MsgNotID         MsgID = "not_id"        // %s: Quoted input
	MsgListNotID     MsgID = "list_not_id"   // %s: Quoted entry
	MsgContainsZero  MsgID = "contains_zero" // a list holds ID 0
	MsgListedTwice   MsgID = "listed_twice"  // %s: the ID
	MsgAboveZero     MsgID = "above_zero"
	MsgAtLeast       MsgID = "at_least"        // %s: the least
	MsgBetween       MsgID = "between"         // %s, %s: the bounds
	MsgAboveZeroWhen MsgID = "above_zero_when" // %s is %s: KeyRef, ValueRef
)

// English is the English text of id, "" for an ID the catalog doesn't have.
func English(id MsgID) string { return englishCatalog()[id] }

// EnglishCatalog is every message's English text by ID, each %s an argument in order.
func EnglishCatalog() map[MsgID]string { return englishCatalog() }

func englishCatalog() map[MsgID]string {
	return map[MsgID]string{
		MsgText:          "%s",
		MsgUnset:         "must be set",
		MsgNotBool:       "must be true or false",
		MsgNotInt:        "must be a whole number",
		MsgNotDuration:   "must be a duration (30s, 1h30m, 7d)",
		MsgNotString:     "must be a string",
		MsgNotIDOrNull:   "must be an ID as a decimal string, or null",
		MsgNotIDList:     "must be a list of IDs as decimal strings",
		MsgBlank:         "is blank",
		MsgPadded:        "starts or ends with whitespace",
		MsgControl:       "contains a control character other than newline or tab",
		MsgTooLong:       "must be at most %s characters",
		MsgNotChoice:     "must be one of %s",
		MsgNotID:         "must be an ID, not %s",
		MsgListNotID:     "contains %s, not an ID",
		MsgContainsZero:  "contains 0",
		MsgListedTwice:   "lists %s twice",
		MsgAboveZero:     "must be above 0",
		MsgAtLeast:       "must be at least %s",
		MsgBetween:       "must be between %s and %s",
		MsgAboveZeroWhen: "must be above 0 when %s is %s",
	}
}
