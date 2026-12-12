package settings

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// ParseText turns a text value (a CLI argument, form input) into a document value by kind: IDs
// decimal, lists comma- or space-separated, durations as core.ParseDuration reads them ("90s",
// "1h30m", "1w2d"), bools as strconv.ParseBool reads them, enums one of the values, strings as
// they are. The text is trimmed first, strings included (a stored string never starts or ends
// with whitespace). "" unsets an ID, a list or an Optional string, and is an error for any
// other kind. Errors are core.FieldErrors naming f.Key.
func ParseText(f FieldInfo, s string) (json.RawMessage, error) {
	raw, err := parseText(f, s)
	if err != nil {
		return nil, fieldError(f.Key, err)
	}
	return raw, nil
}

func parseText(f FieldInfo, s string) (json.RawMessage, error) {
	s = strings.TrimSpace(s)
	switch f.Kind {
	case KindBool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return nil, problem(core.MsgNotBool)
		}
		return encodeJSON(b)
	case KindInt:
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, problem(core.MsgNotInt)
		}
		return encodeJSON(n)
	case KindDuration:
		d, err := core.ParseDuration(s)
		if err != nil {
			return nil, problem(core.MsgNotDuration)
		}
		return encodeDuration(d)
	case KindString:
		if err := checkString(f, s); err != nil {
			return nil, err
		}
		return encodeJSON(s)
	case KindEnum:
		if err := checkEnum(f, s); err != nil {
			return nil, err
		}
		return encodeJSON(s)
	case KindChannel, KindRole:
		return parseIDText(s)
	case KindChannels, KindRoles:
		return parseIDsText(s)
	default:
		return nil, fmt.Errorf("unknown kind %q", f.Kind)
	}
}

func parseIDText(s string) (json.RawMessage, error) {
	if s == "" {
		return encodeID(0)
	}
	id, err := parseID(s, false)
	if err != nil {
		return nil, err
	}
	return encodeID(id)
}

func parseIDsText(s string) (json.RawMessage, error) {
	parts := strings.FieldsFunc(s, func(c rune) bool { return c == ',' || unicode.IsSpace(c) })
	ids := make([]snowflake.ID, len(parts))
	for i, p := range parts {
		id, err := parseID(p, true)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	return encodeIDs(ids)
}

// FormatText is ParseText's inverse: a document value as the text ParseText reads back to the
// same value. IDs are decimal, lists comma-separated without spaces, durations as
// core.FormatDuration writes them ("1d", "1h30m"), bools "true" or "false", strings as they are
// (quotes, backslashes, newlines and tabs included); an unset ID or list and an empty string
// are "". Quoting the text for a shell is the caller's. A value that doesn't decode for f is a
// core.FieldError naming f.Key, as decoding the document reports it.
func FormatText(f FieldInfo, raw json.RawMessage) (string, error) {
	s, err := formatText(f, raw)
	if err != nil {
		return "", fieldError(f.Key, err)
	}
	return s, nil
}

func formatText(f FieldInfo, raw json.RawMessage) (string, error) {
	switch f.Kind {
	case KindBool:
		b, err := decodeBool(f, raw)
		return strconv.FormatBool(b), err
	case KindInt:
		n, err := decodeInt(f, raw)
		return strconv.Itoa(n), err
	case KindDuration:
		d, err := decodeDuration(f, raw)
		return core.FormatDuration(d), err
	case KindString:
		return decodeString(f, raw)
	case KindEnum:
		s, err := decodeEnum[string](f, raw)
		return s, err
	case KindChannel, KindRole:
		id, err := decodeID(f, raw)
		if err != nil || id == 0 {
			return "", err
		}
		return id.String(), nil
	case KindChannels, KindRoles:
		ids, err := decodeIDs(f, raw)
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = id.String()
		}
		return strings.Join(parts, ","), err
	default:
		return "", fmt.Errorf("unknown kind %q", f.Kind)
	}
}
