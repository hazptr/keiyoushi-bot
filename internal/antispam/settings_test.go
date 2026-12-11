package antispam

import (
	"errors"
	"strings"
	"testing"
	"time"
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

// TestSettingsValidate checks each limit on both sides: a broken row gives exactly one error,
// naming the variable.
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
		}, "HONEYPOT_DELETE_MESSAGES"},
		{"history over 7 days", func(s *Settings) { s.HoneypotDeleteSpan = 168*time.Hour + time.Second }, "HONEYPOT_DELETE_MESSAGES"},
		{"history negative", func(s *Settings) { s.HoneypotDeleteSpan = -time.Second }, "HONEYPOT_DELETE_MESSAGES"},
		{"one channel", func(s *Settings) { s.Dup.Channels = 1 }, "DUPLICATE_CHANNELS"},
		{"zero window", func(s *Settings) { s.Dup.Window = 0 }, "DUPLICATE_WINDOW"},
		{"negative window", func(s *Settings) { s.Dup.Window = -time.Second }, "DUPLICATE_WINDOW"},
		{"shortest window", func(s *Settings) { s.Dup.Window = time.Nanosecond }, ""},
		{"zero text length", func(s *Settings) { s.DupMinTextLen = 0 }, "DUPLICATE_MIN_TEXT_LENGTH"},
		{"negative text length", func(s *Settings) { s.DupMinTextLen = -1 }, "DUPLICATE_MIN_TEXT_LENGTH"},
		{"text length 1", func(s *Settings) { s.DupMinTextLen = 1 }, ""},
		{"timeout under 1s", func(s *Settings) { s.DupTimeout = 999 * time.Millisecond }, "DUPLICATE_TIMEOUT"},
		{"shortest timeout", func(s *Settings) { s.DupTimeout = time.Second }, ""},
		{"longest timeout", func(s *Settings) { s.DupTimeout = 28*24*time.Hour - time.Minute }, ""},
		{"timeout of 28 days", func(s *Settings) { s.DupTimeout = 28 * 24 * time.Hour }, "DUPLICATE_TIMEOUT"},
	}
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
			if err == nil || !errors.As(err, &joined) || len(joined.Unwrap()) != 1 || !strings.Contains(err.Error(), tt.key) {
				t.Errorf("Validate = %v, want one error naming %s", err, tt.key)
			}
		})
	}
}
