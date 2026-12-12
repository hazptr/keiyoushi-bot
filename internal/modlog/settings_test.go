package modlog

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/settings"
)

func TestSettingsMessage(t *testing.T) {
	t.Parallel()
	var fe core.FieldError
	if !errors.As(Settings{}.Validate(), &fe) {
		t.Fatal("Validate: want a FieldError")
	}
	fields := make([]settings.FieldInfo, 0, len(SettingsSpec().Fields))
	for _, f := range SettingsSpec().Fields {
		fields = append(fields, f.Info())
	}
	if got, want := fe.Error(), "message_cache_ttl: must be above 0"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if got, want := settings.FormMessage(fields, fe), "Message cache must be above 0."; got != want {
		t.Errorf("FormMessage = %q, want %q", got, want)
	}
}

func TestSettingsValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		ttl  time.Duration
		want bool // valid
	}{{time.Nanosecond, true}, {7 * 24 * time.Hour, true}, {0, false}, {-time.Hour, false}}
	for _, tt := range tests {
		err := Settings{CacheTTL: tt.ttl}.Validate()
		if (err == nil) != tt.want {
			t.Errorf("Validate with TTL %v = %v, want valid %v", tt.ttl, err, tt.want)
		}
		var fe core.FieldError
		if err != nil && (!errors.As(err, &fe) || fe.Field != "message_cache_ttl") {
			t.Errorf("Validate = %v, want a FieldError for message_cache_ttl", err)
		}
	}
}

// TestSettingsSpec checks the spec and pins the stored keys and kinds: changing one needs a
// migration.
func TestSettingsSpec(t *testing.T) {
	t.Parallel()
	s := SettingsSpec()
	if err := settings.CheckSpec(s); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(s.Fields))
	for _, f := range s.Fields {
		i := f.Info()
		got = append(got, i.Key+" "+string(i.Kind)+" "+i.Section)
		if i.Shadow {
			t.Errorf("%s: modlog only observes, it has no shadow mode", i.Key)
		}
	}
	want := []string{"ignored_channels channels Message logging", "message_cache_ttl duration Message logging"}
	if !slices.Equal(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
	if s.Name != "modlog" || s.Module != "modlog" {
		t.Errorf("group %q of module %q", s.Name, s.Module)
	}
}
