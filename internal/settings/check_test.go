package settings

import (
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func TestCheckSpec(t *testing.T) {
	t.Parallel()
	outside := 0
	add := func(f Field[sample]) func(s *Spec[sample]) {
		return func(s *Spec[sample]) { s.Fields = append(s.Fields, f) }
	}
	withDefault := func(modify func(v *sample)) func(s *Spec[sample]) {
		return func(s *Spec[sample]) {
			s.Default = func() sample {
				v := sampleDefault()
				modify(&v)
				return v
			}
		}
	}
	replace := func(key string, f Field[sample]) func(s *Spec[sample]) {
		return func(s *Spec[sample]) {
			for i := range s.Fields {
				if s.Fields[i].Info().Key == key {
					s.Fields[i] = f
				}
			}
		}
	}
	tests := []struct {
		name   string
		modify func(s *Spec[sample])
		want   string // a part of the error; "" means valid
	}{
		{"valid", func(*Spec[sample]) {}, ""},
		{"unlisted struct field", func(s *Spec[sample]) { s.Fields = s.Fields[:len(s.Fields)-1] }, "settings.sample.Inner.Limit has no field"},
		{"unlisted first field", func(s *Spec[sample]) { s.Fields = s.Fields[1:] }, "settings.sample.Shadow has no field"},
		{"shadow default false", withDefault(func(v *sample) { v.Shadow = false }), "shadow must default to true"},
		{"duplicate keys", replace("limit", Int("count", func(s *sample) *int { return &s.Inner.Limit }, Opts{Section: "Main", Label: "L"})), `key "count": listed twice`},
		{"two shadows", replace("on", Shadow(func(s *sample) *bool { return &s.On })), "2 shadow fields, want at most one"},
		{"one leaf, two fields", add(Int("count2", func(s *sample) *int { return &s.Count }, Opts{Section: "Main", Label: "C"})), `keys "count" and "count2" both set Count`},
		{"accessor outside T", add(Int("ext", func(*sample) *int { return &outside }, Opts{Section: "Main", Label: "E"})), `key "ext": accessor doesn't reach a field of settings.sample`},
		{"accessor nil", add(Int("nil", func(*sample) *int { return nil }, Opts{Section: "Main", Label: "N"})), `key "nil": accessor returns nil`},
		{"bad key", replace("on", Bool("On", func(s *sample) *bool { return &s.On }, Opts{Section: "Main", Label: "On"})), `key "On": want [a-z0-9_]+`},
		{"key with dash", replace("on", Bool("o-n", func(s *sample) *bool { return &s.On }, Opts{Section: "Main", Label: "On"})), `key "o-n": want [a-z0-9_]+`},
		{"empty key", replace("on", Bool("", func(s *sample) *bool { return &s.On }, Opts{Section: "Main", Label: "On"})), `key "": want [a-z0-9_]+`},
		{"bad group name", func(s *Spec[sample]) { s.Name = "my_group" }, `group name "my_group"`},
		{"no module", func(s *Spec[sample]) { s.Module = "" }, `module ""`},
		{"no title", func(s *Spec[sample]) { s.Title = "" }, "title is empty"},
		{"no default", func(s *Spec[sample]) { s.Default = nil }, "no default"},
		{"default invalid", withDefault(func(v *sample) { v.Count = -1 }), "default doesn't validate: count: must not be negative"},
		{"default string blank", withDefault(func(v *sample) { v.Name = " " }), "default doesn't decode: name: is blank"},
		{"bad module characters", func(s *Spec[sample]) { s.Module = "sam ple" }, `module "sam ple"`},
		{"module with underscore", func(s *Spec[sample]) { s.Module = "sam_ple" }, `module "sam_ple"`},
		{"channels with channel types", replace("rooms", Channels("rooms", func(s *sample) *[]snowflake.ID { return &s.Rooms }, Opts{
			Section: "Main", Label: "R", ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildForum},
		})), ""},
		{"optional ID is fine", replace("role", Role("role", func(s *sample) *snowflake.ID { return &s.Role }, Opts{Section: "Main", Label: "R", Optional: true})), ""},
		{"default empty list not nil", withDefault(func(v *sample) { v.Rooms = []snowflake.ID{} }), "empty lists must be nil"},
		{"default string too long", withDefault(func(v *sample) { v.Note = "abcd" }), "default doesn't decode: note: must be at most 3 characters"},
		{"no label", replace("on", Bool("on", func(s *sample) *bool { return &s.On }, Opts{Section: "Main"})), `key "on": no label`},
		{"optional int", replace("count", Int("count", func(s *sample) *int { return &s.Count }, Opts{Section: "Main", Label: "C", Optional: true})), "int can't be optional"},
		{"optional bool", replace("on", Bool("on", func(s *sample) *bool { return &s.On }, Opts{Section: "Main", Label: "On", Optional: true})), "bool can't be optional"},
		{"optional duration", replace("wait", Duration("wait", func(s *sample) *time.Duration { return &s.Wait }, Opts{Section: "Main", Label: "W", Optional: true})), "duration can't be optional"},
		{"optional enum", replace("mode", Enum("mode", func(s *sample) *mode { return &s.Mode }, choicesAB(), Opts{Section: "Main", Label: "M", Optional: true})), "enum can't be optional"},
		{"MaxLen on int", replace("count", Int("count", func(s *sample) *int { return &s.Count }, Opts{Section: "Main", Label: "C", MaxLen: 3})), "MaxLen is for strings"},
		{"negative MaxLen", replace("name", String("name", func(s *sample) *string { return &s.Name }, Opts{Section: "Main", Label: "N", MaxLen: -1})), "MaxLen is for strings, and not negative"},
		{"channel types on a role", replace("role", Role("role", func(s *sample) *snowflake.ID { return &s.Role }, Opts{
			Section: "Main", Label: "R", ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText},
		})), "ChannelTypes are for channels"},
		{"enum values repeated", replace("mode", Enum("mode", func(s *sample) *mode { return &s.Mode },
			append(choicesAB(), Choice{Value: "a", Label: "Again"}), Opts{Section: "Main", Label: "M"})), `choice "a" listed twice`},
		{"enum without choices", replace("mode", Enum("mode", func(s *sample) *mode { return &s.Mode }, nil, Opts{Section: "Main", Label: "M"})), "enum has no choices"},
		{"enum with empty value", replace("mode", Enum("mode", func(s *sample) *mode { return &s.Mode },
			append(choicesAB(), Choice{Label: "None"}), Opts{Section: "Main", Label: "M"})), `choice "": value and label must be set`},
		{"enum choice without label", replace("mode", Enum("mode", func(s *sample) *mode { return &s.Mode },
			[]Choice{{Value: "a", Label: "A"}, {Value: "b"}}, Opts{Section: "Main", Label: "M"})), `choice "b": value and label must be set`},
		{"default not a choice", withDefault(func(v *sample) { v.Mode = "c" }), "default doesn't decode: mode: must be one of a, b"},
		{"no section", replace("on", Bool("on", func(s *sample) *bool { return &s.On }, Opts{Label: "On"})), `key "on": no section`},
		{
			"split section", replace("count", Int("count", func(s *sample) *int { return &s.Count }, Opts{Label: "C", Section: "Other"})),
			`key "wait": section "Main" is split; list its fields together`,
		},
		{"section of its own", replace("limit", Int("limit", func(s *sample) *int { return &s.Inner.Limit }, Opts{Label: "L", Section: "Other"})), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := sampleSpec()
			tt.modify(&s)
			err := CheckSpec(s)
			if tt.want == "" {
				if err != nil {
					t.Errorf("CheckSpec = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("CheckSpec = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

type flag bool

func (flag) Validate() error { return nil }

func TestCheckSpecNotAStruct(t *testing.T) {
	t.Parallel()
	s := Spec[flag]{
		Name: "flag", Module: "flag", Title: "Flag",
		Default: func() flag { return true },
		Fields:  []Field[flag]{Bool("on", func(f *flag) *bool { return (*bool)(f) }, Opts{Section: "Main", Label: "On"})},
	}
	if err := CheckSpec(s); err == nil || !strings.Contains(err.Error(), "want a struct") {
		t.Errorf("CheckSpec = %v, want a struct error", err)
	}
}
