package settings

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hazptr/kei-kun/internal/core"
)

// FormMessage is e as the dashboard's form shows it, one sentence: the setting's label, then
// the message with each core.Ref as the referenced setting's label or its values (an enum's as
// their choice labels), and a period: "Delete history must be above 0 when Action is
// Softban." A group-level message starts with a capital instead. A key or value fields doesn't
// describe shows as it is. The text is English (core.English) until translations exist; the
// CLI's form is e.Error().
func FormMessage(fields []FieldInfo, e core.FieldError) string {
	msg := e.Render(nil, func(r core.Ref) string { return formRef(fields, r) })
	if e.Field != "" {
		msg = label(fields, e.Field) + " " + msg
	}
	if msg == "" {
		return ""
	}
	r, n := utf8.DecodeRuneInString(msg)
	return string(unicode.ToUpper(r)) + msg[n:] + "."
}

func formRef(fields []FieldInfo, r core.Ref) string {
	if len(r.Values) == 0 {
		return label(fields, r.Key)
	}
	i := slices.IndexFunc(fields, func(f FieldInfo) bool { return f.Key == r.Key })
	out := make([]string, len(r.Values))
	for j, v := range r.Values {
		out[j] = v
		if i < 0 {
			continue
		}
		if c := slices.IndexFunc(fields[i].Choices, func(c Choice) bool { return c.Value == v }); c >= 0 {
			out[j] = fields[i].Choices[c].Label
		}
	}
	return strings.Join(out, ", ")
}

// label is the label of the setting key, or key if fields doesn't have it.
func label(fields []FieldInfo, key string) string {
	if i := slices.IndexFunc(fields, func(f FieldInfo) bool { return f.Key == key }); i >= 0 {
		return fields[i].Label
	}
	return key
}
