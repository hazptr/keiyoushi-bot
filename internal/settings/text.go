package settings

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// ParseText turns a text value (a CLI argument, form input) into a document value by kind: IDs
// decimal, lists comma- or space-separated, durations in Go syntax ("90s", "1h30m"), bools as
// strconv.ParseBool reads them, enums one of the values. The text is trimmed first. "" unsets an
// ID, a list or an Optional string, and is an error for any other kind. Errors are
// core.FieldErrors naming f.Key.
func ParseText(f FieldInfo, s string) (json.RawMessage, error) {
	raw, err := parseText(f, s)
	if err != nil {
		return nil, core.FieldError{Field: f.Key, Msg: err.Error()}
	}
	return raw, nil
}

func parseText(f FieldInfo, s string) (json.RawMessage, error) {
	s = strings.TrimSpace(s)
	switch f.Kind {
	case KindBool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return nil, errBool
		}
		return encodeJSON(b)
	case KindInt:
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, errInt
		}
		return encodeJSON(n)
	case KindDuration:
		d, err := time.ParseDuration(s)
		if err != nil {
			return nil, errDuration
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
	id, err := parseID(s)
	if err != nil {
		return nil, err
	}
	return encodeID(id)
}

func parseIDsText(s string) (json.RawMessage, error) {
	parts := strings.FieldsFunc(s, func(c rune) bool { return c == ',' || unicode.IsSpace(c) })
	ids := make([]snowflake.ID, len(parts))
	for i, p := range parts {
		id, err := parseID(p)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	return encodeIDs(ids)
}
