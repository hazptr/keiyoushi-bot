package settings

import (
	"testing"
	"time"

	"github.com/hazptr/kei-kun/internal/core"
)

// TestFormMessage renders one message both ways: keys and values for the CLI (Error), labels
// and choice labels for the dashboard (FormMessage).
func TestFormMessage(t *testing.T) {
	t.Parallel()
	fields := sampleFields()
	tests := []struct {
		name      string
		err       core.FieldError
		cli       string
		dashboard string
	}{
		{
			"cross-field rule", core.NewFieldError("wait", core.MsgAboveZeroWhen, core.KeyRef("mode"), core.ValueRef("mode", "b")),
			"wait: must be above 0 when mode is b", "Wait must be above 0 when Mode is B.",
		},
		{
			"choices", core.NewFieldError("mode", core.MsgNotChoice, core.ValueRef("mode", "a", "b")),
			"mode: must be one of a, b", "Mode must be one of A, B.",
		},
		{
			"plain args", core.NewFieldError("roles", core.MsgListNotID, core.Quoted("x")),
			`roles: contains "x", not an ID`, `Roles contains "x", not an ID.`,
		},
		{
			"value of a field that isn't an enum", core.NewFieldError("count", core.MsgAtLeast, core.ValueRef("limit", "10")),
			"count: must be at least 10", "Count must be at least 10.",
		},
		{
			"unknown key and value", core.NewFieldError("gone", core.MsgAboveZeroWhen, core.KeyRef("old"), core.ValueRef("mode", "z")),
			"gone: must be above 0 when old is z", "Gone must be above 0 when old is z.",
		},
		{"group-level", core.NewFieldError("", core.MsgBetween, core.KeyRef("on"), core.KeyRef("count")), "must be between on and count", "Must be between On and Count."},
		{"duration", core.NewFieldError("wait", core.MsgBetween, time.Second, 28*core.Day-time.Minute), "wait: must be between 1s and 27d23h59m", "Wait must be between 1s and 27d23h59m."},
		{"percent kept", core.TextError("100% wrong"), "100% wrong", "100% wrong."},
		{"empty", core.FieldError{}, "", ""},
	}
	for _, tt := range tests {
		if got := tt.err.Error(); got != tt.cli {
			t.Errorf("%s: Error() = %q, want %q", tt.name, got, tt.cli)
		}
		if got := FormMessage(fields, tt.err); got != tt.dashboard {
			t.Errorf("%s: FormMessage = %q, want %q", tt.name, got, tt.dashboard)
		}
	}
}

// TestFormMessageDecode: decode and parse errors render in both forms too.
func TestFormMessageDecode(t *testing.T) {
	t.Parallel()
	fields := sampleFields()
	info := fields[0]
	for _, f := range fields {
		if f.Key == "mode" {
			info = f
		}
	}
	_, err := ParseText(info, "c")
	fe, ok := err.(core.FieldError) //nolint:errorlint // ParseText returns the FieldError itself
	if !ok {
		t.Fatalf("ParseText = %v, want a FieldError", err)
	}
	if got, want := fe.Error(), "mode: must be one of a, b"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if got, want := FormMessage(fields, fe), "Mode must be one of A, B."; got != want {
		t.Errorf("FormMessage = %q, want %q", got, want)
	}
}

func sampleFields() []FieldInfo {
	s := sampleSpec()
	out := make([]FieldInfo, len(s.Fields))
	for i, f := range s.Fields {
		out[i] = f.Info()
	}
	return out
}
