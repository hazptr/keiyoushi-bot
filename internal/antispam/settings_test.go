package antispam

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/settings"
)

func validSettings() Settings {
	return Settings{
		HoneypotAction:     ActionBan,
		HoneypotDeleteSpan: time.Hour,
		Dup:                DupConfig{Channels: 3, Window: 30 * time.Second},
		DupMinTextLen:      10,
		DupTimeout:         time.Hour,
	}
}

// TestSettingsValidate checks each limit on both sides: a broken row gives exactly one
// FieldError, naming the key of the setting to change.
func TestSettingsValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		modify func(s *Settings)
		key    string // "" means valid
	}{
		{"defaults", func(*Settings) {}, ""},
		{"ban without history", func(s *Settings) { s.HoneypotDeleteSpan = 0 }, ""},
		{"softban with history", func(s *Settings) { s.HoneypotAction = ActionSoftban }, ""},
		{"softban without history", func(s *Settings) {
			s.HoneypotAction, s.HoneypotDeleteSpan = ActionSoftban, 0
		}, "honeypot_delete_messages"},
		{"history over 7 days", func(s *Settings) { s.HoneypotDeleteSpan = core.Week + time.Second }, "honeypot_delete_messages"},
		{"history negative", func(s *Settings) { s.HoneypotDeleteSpan = -time.Second }, "honeypot_delete_messages"},
		{"one channel", func(s *Settings) { s.Dup.Channels = 1 }, "duplicate_channels"},
		{"zero window", func(s *Settings) { s.Dup.Window = 0 }, "duplicate_window"},
		{"negative window", func(s *Settings) { s.Dup.Window = -time.Second }, "duplicate_window"},
		{"shortest window", func(s *Settings) { s.Dup.Window = time.Nanosecond }, ""},
		{"zero text length", func(s *Settings) { s.DupMinTextLen = 0 }, "duplicate_min_text_length"},
		{"negative text length", func(s *Settings) { s.DupMinTextLen = -1 }, "duplicate_min_text_length"},
		{"text length 1", func(s *Settings) { s.DupMinTextLen = 1 }, ""},
		{"timeout under 1s", func(s *Settings) { s.DupTimeout = 999 * time.Millisecond }, "duplicate_timeout"},
		{"shortest timeout", func(s *Settings) { s.DupTimeout = time.Second }, ""},
		{"longest timeout", func(s *Settings) { s.DupTimeout = 28*24*time.Hour - time.Minute }, ""},
		{"timeout of 28 days", func(s *Settings) { s.DupTimeout = 28 * 24 * time.Hour }, "duplicate_timeout"},
		{"exempt roles", func(s *Settings) { s.ExemptRoles = []snowflake.ID{1, 2} }, ""},
		{"zero exempt role", func(s *Settings) { s.ExemptRoles = []snowflake.ID{0} }, "exempt_roles"},
		{"repeated exempt role", func(s *Settings) { s.ExemptRoles = []snowflake.ID{1, 1} }, "exempt_roles"},
	}
	keys := specKeys()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := validSettings()
			tt.modify(&s)
			err := s.Validate()
			if tt.key == "" {
				if err != nil {
					t.Errorf("Validate = %v, want nil", err)
				}
				return
			}
			var joined interface{ Unwrap() []error }
			var fe core.FieldError
			if err == nil || !errors.As(err, &joined) || len(joined.Unwrap()) != 1 || !errors.As(err, &fe) || fe.Field != tt.key {
				t.Errorf("Validate = %v, want one FieldError for %s", err, tt.key)
			}
			if !slices.Contains(keys, tt.key) {
				t.Errorf("%s is not a key of the spec", tt.key)
			}
		})
	}
}

// TestSettingsMessages renders Validate's messages as each editor shows them: keys and values
// in the CLI, labels and choice labels on the dashboard.
func TestSettingsMessages(t *testing.T) {
	t.Parallel()
	fields := make([]settings.FieldInfo, 0, len(SettingsSpec().Fields))
	for _, f := range SettingsSpec().Fields {
		fields = append(fields, f.Info())
	}
	tests := []struct {
		modify         func(s *Settings)
		cli, dashboard string
	}{
		{
			func(s *Settings) { s.HoneypotAction, s.HoneypotDeleteSpan = ActionSoftban, 0 },
			"honeypot_delete_messages: must be above 0 when honeypot_action is softban",
			"Delete history must be above 0 when Action is Softban.",
		},
		{
			func(s *Settings) { s.HoneypotDeleteSpan = 8 * core.Day },
			"honeypot_delete_messages: must be between 0 and 1w", "Delete history must be between 0 and 1w.",
		},
		{
			func(s *Settings) { s.DupTimeout = 28 * core.Day },
			"duplicate_timeout: must be between 1s and 27d23h59m", "Timeout must be between 1s and 27d23h59m.",
		},
		{
			func(s *Settings) { s.Dup.Channels = 1 },
			"duplicate_channels: must be at least 2", "Channels must be at least 2.",
		},
		{
			func(s *Settings) { s.Dup.Window = 0 },
			"duplicate_window: must be above 0", "Window must be above 0.",
		},
		{
			func(s *Settings) { s.DupMinTextLen = 0 },
			"duplicate_min_text_length: must be at least 1", "Minimum text length must be at least 1.",
		},
		{
			func(s *Settings) { s.ExemptRoles = []snowflake.ID{5, 5} },
			"exempt_roles: lists 5 twice", "Exempt roles lists 5 twice.",
		},
	}
	for _, tt := range tests {
		s := validSettings()
		tt.modify(&s)
		var fe core.FieldError
		if !errors.As(s.Validate(), &fe) {
			t.Fatalf("Validate = %v, want a FieldError", s.Validate())
		}
		if got := fe.Error(); got != tt.cli {
			t.Errorf("Error() = %q, want %q", got, tt.cli)
		}
		if got := settings.FormMessage(fields, fe); got != tt.dashboard {
			t.Errorf("FormMessage = %q, want %q", got, tt.dashboard)
		}
	}
}

func specKeys() []string {
	keys := make([]string, 0, len(SettingsSpec().Fields))
	for _, f := range SettingsSpec().Fields {
		keys = append(keys, f.Info().Key)
	}
	return keys
}

// TestSettingsSpec checks the spec (every field listed once, the default validates and
// round-trips, shadow on) and pins the stored keys and kinds: changing one needs a migration.
func TestSettingsSpec(t *testing.T) {
	t.Parallel()
	if err := settings.CheckSpec(SettingsSpec()); err != nil {
		t.Fatal(err)
	}
	want := []settings.FieldInfo{
		{Key: "shadow", Kind: settings.KindBool, Shadow: true, Section: "Mode"},
		{Key: "honeypot_channel", Kind: settings.KindChannel, Optional: true, Section: "Honeypot"},
		{Key: "honeypot_action", Kind: settings.KindEnum, Section: "Honeypot", Choices: []settings.Choice{{Value: "ban", Label: "Ban"}, {Value: "softban", Label: "Softban"}}},
		{Key: "honeypot_delete_messages", Kind: settings.KindDuration, Section: "Honeypot"},
		{Key: "duplicate_channels", Kind: settings.KindInt, Section: "Duplicate messages"},
		{Key: "duplicate_window", Kind: settings.KindDuration, Section: "Duplicate messages"},
		{Key: "duplicate_min_text_length", Kind: settings.KindInt, Section: "Duplicate messages"},
		{Key: "duplicate_timeout", Kind: settings.KindDuration, Section: "Duplicate messages"},
		{Key: "alert_role", Kind: settings.KindRole, Optional: true, Section: "Alerts"},
		{Key: "exempt_roles", Kind: settings.KindRoles, Optional: true, Section: "Exemptions"},
	}
	fields := SettingsSpec().Fields
	if len(fields) != len(want) {
		t.Fatalf("%d fields, want %d", len(fields), len(want))
	}
	for i, f := range fields {
		got := f.Info()
		w := want[i]
		if got.Key != w.Key || got.Kind != w.Kind || got.Optional != w.Optional || got.Shadow != w.Shadow || got.Section != w.Section ||
			!slices.Equal(got.Choices, w.Choices) {
			t.Errorf("field %d = %+v, want %+v", i, got, w)
		}
	}
	if s := SettingsSpec(); s.Name != "antispam" || s.Module != "antispam" {
		t.Errorf("group %q of module %q", s.Name, s.Module)
	}
}
