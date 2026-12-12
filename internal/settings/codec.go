package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// problem is a decode error: a FieldError with message id, whose key fieldError fills in.
func problem(id core.MsgID, args ...any) error { return core.NewFieldError("", id, args...) }

// fieldError is err as a FieldError about key: a FieldError keeps its message, any other
// error's text is a MsgText.
func fieldError(key string, err error) core.FieldError {
	var fe core.FieldError
	if !errors.As(err, &fe) {
		fe = core.TextError(err.Error())
	}
	fe.Field = key
	return fe
}

// encode writes every field of v into a document.
func encode[T core.Settings](s Spec[T], v T) (map[string]json.RawMessage, error) {
	doc := make(map[string]json.RawMessage, len(s.Fields))
	for _, f := range s.Fields {
		raw, err := f.encode(&v)
		if err != nil {
			return nil, fmt.Errorf("encode %s.%s: %w", s.Name, f.Info().Key, err)
		}
		doc[f.Info().Key] = raw
	}
	return doc, nil
}

// decode overlays doc on the defaults: an absent key keeps its default. It returns the keys no
// field knows (sorted) and a FieldError per value that doesn't decode; those fields keep their
// defaults.
func decode[T core.Settings](s Spec[T], doc map[string]json.RawMessage) (v T, unknown []string, problems []core.FieldError) {
	v = s.Default()
	known := make(map[string]bool, len(s.Fields))
	for _, f := range s.Fields {
		key := f.Info().Key
		known[key] = true
		raw, ok := doc[key]
		if !ok {
			continue
		}
		if err := f.decode(&v, raw); err != nil {
			problems = append(problems, fieldError(key, err))
		}
	}
	for key := range doc {
		if !known[key] {
			unknown = append(unknown, key)
		}
	}
	slices.Sort(unknown)
	return v, unknown, problems
}

// load decodes doc and validates the result, so one look shows everything to repair. Fields
// that don't decode keep their defaults for Validate, and its problems about those keys are
// dropped: the decode problem stands for them. v is usable only when problems is empty.
func load[T core.Settings](s Spec[T], doc map[string]json.RawMessage) (v T, unknown []string, problems []core.FieldError) {
	v, unknown, problems = decode(s, doc)
	failed := make(map[string]bool, len(problems))
	for _, p := range problems {
		failed[p.Field] = true
	}
	for _, p := range fieldErrors(s, v.Validate()) {
		if p.Field == "" || !failed[p.Field] {
			problems = append(problems, p)
		}
	}
	return v, unknown, problems
}

// fieldErrors flattens a Validate error into FieldErrors. A FieldError naming a key the spec
// doesn't have, and any other error, become group-level errors (Field "").
func fieldErrors[T core.Settings](s Spec[T], err error) []core.FieldError {
	known := make(map[string]bool, len(s.Fields))
	for _, f := range s.Fields {
		known[f.Info().Key] = true
	}
	var out []core.FieldError
	var walk func(err error)
	walk = func(err error) {
		var joined interface{ Unwrap() []error }
		var fe core.FieldError
		switch {
		case err == nil:
		case errors.As(err, &joined):
			for _, e := range joined.Unwrap() {
				walk(e)
			}
		case errors.As(err, &fe) && known[fe.Field]:
			out = append(out, fe)
		default:
			out = append(out, core.TextError(err.Error()))
		}
	}
	walk(err)
	return out
}

// patch returns doc with the keys of values replaced; every other key, unknown ones included,
// is kept.
func patch(doc, values map[string]json.RawMessage) map[string]json.RawMessage {
	out := maps.Clone(doc)
	if out == nil {
		out = make(map[string]json.RawMessage, len(values))
	}
	maps.Copy(out, values)
	return out
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

func encodeJSON[V any](v V) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode %T: %w", v, err)
	}
	return b, nil
}

// unmarshal reads raw into a V, refusing null (which json.Unmarshal accepts as "no change").
func unmarshal[V any](raw json.RawMessage, bad error) (V, error) {
	var v V
	if isNull(raw) || json.Unmarshal(raw, &v) != nil {
		var zero V
		return zero, bad
	}
	return v, nil
}

func decodeBool(_ FieldInfo, raw json.RawMessage) (bool, error) {
	return unmarshal[bool](raw, problem(core.MsgNotBool))
}

func decodeInt(_ FieldInfo, raw json.RawMessage) (int, error) {
	return unmarshal[int](raw, problem(core.MsgNotInt))
}

// encodeDuration writes core.FormatDuration's text ("1d", "1h30m").
func encodeDuration(d time.Duration) (json.RawMessage, error) {
	return encodeJSON(core.FormatDuration(d))
}

// decodeDuration reads core.ParseDuration's syntax, so Go's form ("1h0m0s"), which documents
// written before the d and w units hold, reads too.
func decodeDuration(_ FieldInfo, raw json.RawMessage) (time.Duration, error) {
	s, err := unmarshal[string](raw, problem(core.MsgNotDuration))
	if err != nil {
		return 0, err
	}
	d, err := core.ParseDuration(s)
	if err != nil {
		return 0, problem(core.MsgNotDuration)
	}
	return d, nil
}

func decodeString(info FieldInfo, raw json.RawMessage) (string, error) {
	s, err := unmarshal[string](raw, problem(core.MsgNotString))
	if err != nil {
		return "", err
	}
	if err := checkString(info, s); err != nil {
		return "", err
	}
	return s, nil
}

// checkString applies a string field's Optional and MaxLen, and refuses control characters
// (JSONB can't store NUL) except newline and tab, which a message text may need, and whitespace
// at either end, which ParseText trims: every stored string reads back from its text unchanged.
func checkString(info FieldInfo, s string) error {
	switch {
	case s == "" && info.Optional:
		return nil
	case s == "":
		return problem(core.MsgUnset)
	case strings.TrimSpace(s) == "":
		return problem(core.MsgBlank)
	}
	if info.MaxLen > 0 && utf8.RuneCountInString(s) > info.MaxLen {
		return problem(core.MsgTooLong, info.MaxLen)
	}
	if strings.ContainsFunc(s, func(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\t' }) {
		return problem(core.MsgControl)
	}
	if strings.TrimSpace(s) != s {
		return problem(core.MsgPadded)
	}
	return nil
}

func encodeEnum[E ~string](v E) (json.RawMessage, error) { return encodeJSON(string(v)) }

func decodeEnum[E ~string](info FieldInfo, raw json.RawMessage) (E, error) {
	s, err := unmarshal[string](raw, problem(core.MsgNotString))
	if err != nil {
		return "", err
	}
	if err := checkEnum(info, s); err != nil {
		return "", err
	}
	return E(s), nil
}

// checkEnum accepts one of the field's choices; the error lists them as a ValueRef, so the
// dashboard shows their labels.
func checkEnum(info FieldInfo, s string) error {
	values := make([]string, len(info.Choices))
	for i, c := range info.Choices {
		values[i] = c.Value
	}
	if slices.Contains(values, s) {
		return nil
	}
	return problem(core.MsgNotChoice, core.ValueRef(info.Key, values...))
}

func encodeID(id snowflake.ID) (json.RawMessage, error) {
	if id == 0 {
		return json.RawMessage("null"), nil
	}
	return encodeJSON(id.String())
}

func decodeID(_ FieldInfo, raw json.RawMessage) (snowflake.ID, error) {
	if isNull(raw) {
		return 0, nil
	}
	s, err := unmarshal[string](raw, problem(core.MsgNotIDOrNull))
	if err != nil {
		return 0, err
	}
	return parseID(s, false)
}

func encodeIDs(ids []snowflake.ID) (json.RawMessage, error) {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return encodeJSON(out)
}

// decodeIDs reads a list; an empty one or null is nil (unset), so snapshots compare equal to
// defaults and null clears a list as it clears an ID.
func decodeIDs(_ FieldInfo, raw json.RawMessage) ([]snowflake.ID, error) {
	if isNull(raw) {
		return nil, nil
	}
	ss, err := unmarshal[[]string](raw, problem(core.MsgNotIDList))
	if err != nil || len(ss) == 0 {
		return nil, err
	}
	ids := make([]snowflake.ID, len(ss))
	for i, s := range ss {
		if ids[i], err = parseID(s, true); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// parseID reads a decimal ID, one of a list when inList. 0 isn't one (unset is null, or a
// shorter list), nor is anything above math.MaxInt64, which the database's BIGINT can't hold.
func parseID(s string, inList bool) (snowflake.ID, error) {
	n, err := strconv.ParseUint(s, 10, 64)
	if err == nil && n > 0 && n <= math.MaxInt64 {
		return snowflake.ID(n), nil
	}
	if inList {
		return 0, problem(core.MsgListNotID, core.Quoted(s))
	}
	return 0, problem(core.MsgNotID, core.Quoted(s))
}
