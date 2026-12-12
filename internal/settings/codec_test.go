package settings

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

type mode string

// sample has one field of every kind, one nested, and a shadow toggle.
type sample struct {
	Shadow bool
	On     bool
	Count  int
	Wait   time.Duration
	Name   string
	Note   string // optional, at most 3 runes
	Mode   mode
	Room   snowflake.ID
	Rooms  []snowflake.ID
	Role   snowflake.ID
	Roles  []snowflake.ID
	Inner  struct{ Limit int }
}

// Validate: Count 99 is a plain error, 98 a FieldError for a key the spec doesn't have; On with
// the default Name is a cross-field rule naming name.
func (s sample) Validate() error {
	var errs []error
	switch {
	case s.Count < 0:
		errs = append(errs, core.FieldError{Field: "count", Msg: "must not be negative"})
	case s.Count == 99:
		errs = append(errs, errors.New("plain"))
	case s.Count == 98:
		errs = append(errs, core.FieldError{Field: "gone", Msg: "old key"})
	}
	if s.On && s.Name == "x" {
		errs = append(errs, core.FieldError{Field: "name", Msg: "must be changed when on"})
	}
	if s.Inner.Limit > 10 {
		errs = append(errs, core.FieldError{Field: "limit", Msg: "at most 10"})
	}
	return errors.Join(errs...)
}

func sampleDefault() sample {
	return sample{Shadow: true, Count: 3, Wait: 30 * time.Second, Name: "x", Mode: "a"}
}

func sampleSpec() Spec[sample] {
	return Spec[sample]{
		Name: "sample", Module: "sample", Title: "Sample",
		Default: sampleDefault,
		Fields: []Field[sample]{
			Shadow(func(s *sample) *bool { return &s.Shadow }),
			Bool("on", func(s *sample) *bool { return &s.On }, Opts{Label: "On"}),
			Int("count", func(s *sample) *int { return &s.Count }, Opts{Label: "Count"}),
			Duration("wait", func(s *sample) *time.Duration { return &s.Wait }, Opts{Label: "Wait"}),
			String("name", func(s *sample) *string { return &s.Name }, Opts{Label: "Name"}),
			String("note", func(s *sample) *string { return &s.Note }, Opts{Label: "Note", Optional: true, MaxLen: 3}),
			Enum("mode", func(s *sample) *mode { return &s.Mode }, choicesAB(), Opts{Label: "Mode"}),
			Channel("room", func(s *sample) *snowflake.ID { return &s.Room }, Opts{
				Label: "Room", ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText},
			}),
			Channels("rooms", func(s *sample) *[]snowflake.ID { return &s.Rooms }, Opts{
				Label: "Rooms", ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText},
			}),
			Role("role", func(s *sample) *snowflake.ID { return &s.Role }, Opts{Label: "Role"}),
			Roles("roles", func(s *sample) *[]snowflake.ID { return &s.Roles }, Opts{Label: "Roles"}),
			Int("limit", func(s *sample) *int { return &s.Inner.Limit }, Opts{Label: "Limit"}),
		},
	}
}

func choicesAB() []Choice { return []Choice{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}} }

func TestSampleSpec(t *testing.T) {
	t.Parallel()
	if err := CheckSpec(sampleSpec()); err != nil {
		t.Fatal(err)
	}
}

// TestRoundTrip encodes a value per kind, checks the stored form, and decodes it back.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		modify func(s *sample)
		key    string
		stored string
	}{
		{"bool true", func(s *sample) { s.On = true }, "on", `true`},
		{"bool false", func(s *sample) { s.On = false }, "on", `false`},
		{"shadow off", func(s *sample) { s.Shadow = false }, "shadow", `false`},
		{"int", func(s *sample) { s.Count = -42 }, "count", `-42`},
		{"duration", func(s *sample) { s.Wait = 90 * time.Minute }, "wait", `"1h30m0s"`},
		{"duration zero", func(s *sample) { s.Wait = 0 }, "wait", `"0s"`},
		{"duration sub-second", func(s *sample) { s.Wait = 1500 * time.Microsecond }, "wait", `"1.5ms"`},
		{"string", func(s *sample) { s.Name = `quote " and ünïcode` }, "name", `"quote \" and ünïcode"`},
		{"string with newline and tab", func(s *sample) { s.Name = "a\n\tb" }, "name", `"a\n\tb"`},
		{"optional string unset", func(s *sample) { s.Note = "" }, "note", `""`},
		{"string at max length", func(s *sample) { s.Note = "äöü" }, "note", `"äöü"`},
		{"enum", func(s *sample) { s.Mode = "b" }, "mode", `"b"`},
		{"channel", func(s *sample) { s.Room = 1234567890123456789 }, "room", `"1234567890123456789"`},
		{"channel max", func(s *sample) { s.Room = math.MaxInt64 }, "room", `"9223372036854775807"`},
		{"channel unset", func(s *sample) { s.Room = 0 }, "room", `null`},
		{"channels", func(s *sample) { s.Rooms = []snowflake.ID{1, 2} }, "rooms", `["1","2"]`},
		{"channels empty", func(s *sample) { s.Rooms = nil }, "rooms", `[]`},
		{"role", func(s *sample) { s.Role = 7 }, "role", `"7"`},
		{"role unset", func(s *sample) { s.Role = 0 }, "role", `null`},
		{"roles", func(s *sample) { s.Roles = []snowflake.ID{9, 8, 7} }, "roles", `["9","8","7"]`},
		{"nested", func(s *sample) { s.Inner.Limit = 4 }, "limit", `4`},
	}
	s := sampleSpec()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			v := sampleDefault()
			tt.modify(&v)
			doc, err := encode(s, v)
			if err != nil {
				t.Fatal(err)
			}
			if len(doc) != len(s.Fields) {
				t.Errorf("document has %d keys, want %d", len(doc), len(s.Fields))
			}
			if got := string(doc[tt.key]); got != tt.stored {
				t.Errorf("stored %s = %s, want %s", tt.key, got, tt.stored)
			}
			got, unknown, problems := decode(s, roundTripJSON(t, doc))
			if len(unknown) != 0 || len(problems) != 0 {
				t.Fatalf("unknown %v, problems %v", unknown, problems)
			}
			if !reflect.DeepEqual(got, v) {
				t.Errorf("decoded %+v, want %+v", got, v)
			}
		})
	}
}

// roundTripJSON passes doc through its JSON text, as the database does.
func roundTripJSON(tb testing.TB, doc map[string]json.RawMessage) map[string]json.RawMessage {
	tb.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		tb.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(b, &out); err != nil {
		tb.Fatal(err)
	}
	return out
}

func TestDecodeOverlaysDefaults(t *testing.T) {
	t.Parallel()
	s := sampleSpec()
	tests := []struct {
		name string
		doc  string
		want func(s *sample)
	}{
		{"empty document is the defaults", `{}`, func(*sample) {}},
		{"absent keys keep defaults", `{"count": 7}`, func(s *sample) { s.Count = 7 }},
		{"ID null is unset", `{"role": null}`, func(*sample) {}},
		{"list null is unset", `{"rooms": null}`, func(*sample) {}},
		{"list empty is nil", `{"rooms": []}`, func(*sample) {}},
		{"ID set", `{"room": "3"}`, func(s *sample) { s.Room = 3 }},
		{"optional string empty", `{"note": ""}`, func(*sample) {}},
		{"duration in any Go form", `{"wait": "1m30s"}`, func(s *sample) { s.Wait = 90 * time.Second }},
		{"ID with leading zeros", `{"room": "007"}`, func(s *sample) { s.Room = 7 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, unknown, problems := decode(s, parseDoc(t, tt.doc))
			want := sampleDefault()
			tt.want(&want)
			if len(unknown) != 0 || len(problems) != 0 || !reflect.DeepEqual(got, want) {
				t.Errorf("decode = %+v, %v, %v; want %+v", got, unknown, problems, want)
			}
		})
	}
}

func parseDoc(tb testing.TB, s string) map[string]json.RawMessage {
	tb.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &doc); err != nil {
		tb.Fatal(err)
	}
	return doc
}

func TestDecodeErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, key, raw, msg string
	}{
		{"bool null", "on", `null`, "want true or false"},
		{"bool as string", "on", `"true"`, "want true or false"},
		{"int fraction", "count", `1.5`, "want a whole number"},
		{"int written as float", "count", `5.0`, "want a whole number"},
		{"int as string", "count", `"3"`, "want a whole number"},
		{"int null", "count", `null`, "want a whole number"},
		{"duration number", "wait", `30`, `want a duration such as "30s"`},
		{"duration without unit", "wait", `"30"`, `want a duration such as "30s"`},
		{"duration in days", "wait", `"7d"`, `want a duration such as "30s"`},
		{"string null", "name", `null`, "want a string"},
		{"required string empty", "name", `""`, "must be set"},
		{"required string blank", "name", `" \t"`, "is blank"},
		{"optional string blank", "note", `"  "`, "is blank"},
		{"string with NUL", "name", `"a\u0000b"`, "contains a control character other than newline or tab"},
		{"string with escape", "name", `"\u001b[0m"`, "contains a control character other than newline or tab"},
		{"string with DEL", "note", `"a\u007f"`, "contains a control character other than newline or tab"},
		{"string with C1 control", "note", `"a\u0085"`, "contains a control character other than newline or tab"},
		{"string with leading space", "name", `" a"`, "starts or ends with whitespace"},
		{"string with trailing newline", "note", `"a\n"`, "starts or ends with whitespace"},
		{"string too long", "note", `"abcd"`, "longer than 3 characters"},
		{"string too long in runes", "note", `"äöüß"`, "longer than 3 characters"},
		{"enum unknown", "mode", `"c"`, "want one of a, b"},
		{"enum empty", "mode", `""`, "want one of a, b"},
		{"enum case", "mode", `"A"`, "want one of a, b"},
		{"ID as number", "room", `5`, "want an ID as a decimal string, or null"},
		{"ID zero", "room", `"0"`, "0 is not an ID"},
		{"ID negative", "role", `"-1"`, `"-1" is not an ID`},
		{"ID overflow", "role", `"18446744073709551616"`, `"18446744073709551616" is not an ID`},
		{"ID above BIGINT", "role", `"9223372036854775808"`, `"9223372036854775808" is not an ID`},
		{"ID not a number", "role", `"<@&1>"`, `"<@&1>" is not an ID`},
		{"list of numbers", "rooms", `[1]`, "want a list of IDs as decimal strings"},
		{"list with zero", "roles", `["1","0"]`, "0 is not an ID"},
		{"list as string", "roles", `"1,2"`, "want a list of IDs as decimal strings"},
	}
	s := sampleSpec()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, _, problems := decode(s, map[string]json.RawMessage{tt.key: json.RawMessage(tt.raw)})
			want := []core.FieldError{{Field: tt.key, Msg: tt.msg}}
			if !slices.Equal(problems, want) {
				t.Errorf("problems = %v, want %v", problems, want)
			}
			if !reflect.DeepEqual(got, sampleDefault()) {
				t.Errorf("a field that doesn't decode must keep its default: %+v", got)
			}
		})
	}
}

func TestDecodeUnknownKeys(t *testing.T) {
	t.Parallel()
	got, unknown, problems := decode(sampleSpec(), parseDoc(t, `{"zeta": 1, "count": 4, "mid": [], "alpha": null, "beta": "x"}`))
	if !slices.Equal(unknown, []string{"alpha", "beta", "mid", "zeta"}) || len(problems) != 0 || got.Count != 4 {
		t.Errorf("decode = %+v, unknown %v, problems %v", got, unknown, problems)
	}
}

func TestPatchKeepsOtherKeys(t *testing.T) {
	t.Parallel()
	doc := parseDoc(t, `{"count": 1, "zeta": "kept", "wait": "1s"}`)
	got := patch(doc, parseDoc(t, `{"count": 2, "role": "9"}`))
	want := parseDoc(t, `{"count": 2, "zeta": "kept", "wait": "1s", "role": "9"}`)
	if len(got) != len(want) {
		t.Fatalf("patched = %v, want %v", got, want)
	}
	for k, v := range want {
		if string(got[k]) != string(v) {
			t.Errorf("%s = %s, want %s", k, got[k], v)
		}
	}
	if string(doc["count"]) != "1" || len(doc) != 3 {
		t.Errorf("patch changed its input: %v", doc)
	}
	if got := patch(nil, parseDoc(t, `{"on": true}`)); string(got["on"]) != "true" {
		t.Errorf("patch of no document = %v", got)
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		doc  string
		want []core.FieldError
	}{
		{"valid", `{"count": 1}`, nil},
		{"field error", `{"count": -1}`, []core.FieldError{{Field: "count", Msg: "must not be negative"}}},
		{"nested field", `{"limit": 11}`, []core.FieldError{{Field: "limit", Msg: "at most 10"}}},
		{"two fields", `{"count": -1, "limit": 11}`, []core.FieldError{
			{Field: "count", Msg: "must not be negative"}, {Field: "limit", Msg: "at most 10"},
		}},
		{"plain error is group-level", `{"count": 99}`, []core.FieldError{{Msg: "plain"}}},
		{"unknown key is group-level", `{"count": 98}`, []core.FieldError{{Msg: "gone: old key"}}},
		{"decode and Validate problems together", `{"count": -1, "on": 1}`, []core.FieldError{
			{Field: "on", Msg: "want true or false"}, {Field: "count", Msg: "must not be negative"},
		}},
		{"cross-field rule", `{"on": true}`, []core.FieldError{{Field: "name", Msg: "must be changed when on"}}},
		{"Validate on a key that didn't decode is dropped", `{"on": true, "name": 5, "count": -1}`, []core.FieldError{
			{Field: "name", Msg: "want a string"}, {Field: "count", Msg: "must not be negative"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, problems := load(sampleSpec(), parseDoc(t, tt.doc))
			if !slices.Equal(problems, tt.want) {
				t.Errorf("problems = %v, want %v", problems, tt.want)
			}
		})
	}
}

func TestFieldErrorsWrapped(t *testing.T) {
	t.Parallel()
	fe := core.FieldError{Field: "count", Msg: "bad"}
	got := fieldErrors(sampleSpec(), errors.Join(fe, errors.Join(fe, nil)))
	if want := []core.FieldError{fe, fe}; !slices.Equal(got, want) {
		t.Errorf("fieldErrors = %v, want %v", got, want)
	}
	if got := fieldErrors(sampleSpec(), nil); got != nil {
		t.Errorf("fieldErrors(nil) = %v", got)
	}
}

func TestInfo(t *testing.T) {
	t.Parallel()
	choices := choicesAB()
	f := Enum("mode", func(s *sample) *mode { return &s.Mode }, choices, Opts{
		Label: "Mode", Help: "h", Section: "S",
	})
	choices[0].Label = "changed"
	i := f.Info()
	i.Choices[1].Value = "changed"
	want := FieldInfo{Key: "mode", Label: "Mode", Help: "h", Section: "S", Kind: KindEnum, Choices: choicesAB()}
	if got := f.Info(); !reflect.DeepEqual(got, want) {
		t.Errorf("Info = %+v, want %+v (and callers can't change it)", got, want)
	}
	types := []discord.ChannelType{discord.ChannelTypeGuildText}
	c := Channel("room", func(s *sample) *snowflake.ID { return &s.Room }, Opts{Label: "Room", ChannelTypes: types})
	types[0] = discord.ChannelTypeGuildVoice
	ci := c.Info()
	ci.ChannelTypes[0] = discord.ChannelTypeGuildVoice
	if got := c.Info(); got.ChannelTypes[0] != discord.ChannelTypeGuildText || !got.Optional {
		t.Errorf("channel Info = %+v, want its own text-channel filter, optional", got)
	}
	sh := Shadow(func(s *sample) *bool { return &s.Shadow }).Info()
	if sh.Key != "shadow" || !sh.Shadow || sh.Kind != KindBool || sh.Label == "" || sh.Help == "" {
		t.Errorf("Shadow info = %+v", sh)
	}
}
