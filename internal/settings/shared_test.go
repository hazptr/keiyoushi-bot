package settings

import (
	"reflect"
	"slices"
	"testing"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// TestSharedSpec checks the spec and pins the stored keys and kinds: changing one needs a
// migration.
func TestSharedSpec(t *testing.T) {
	t.Parallel()
	s := SharedSpec()
	if err := CheckSpec(s); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(s.Fields))
	for _, f := range s.Fields {
		i := f.Info()
		if !i.Optional || i.Shadow {
			t.Errorf("%s: want optional, no shadow", i.Key)
		}
		got = append(got, i.Key+" "+string(i.Kind)+" "+i.Section)
	}
	want := []string{
		"staff_roles roles Staff", "log_messages channel Log channels", "log_members channel Log channels",
		"log_member_updates channel Log channels", "log_mod channel Log channels",
	}
	if !slices.Equal(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
	if s.Name != "shared" || s.Module != "core" {
		t.Errorf("group %q of module %q", s.Name, s.Module)
	}
}

func TestSharedDecode(t *testing.T) {
	t.Parallel()
	doc := parseDoc(t, `{"staff_roles": ["10", "11"], "log_messages": "1", "log_members": "2",
		"log_member_updates": "3", "log_mod": "4"}`)
	got, unknown, problems := load(SharedSpec(), doc)
	want := core.Shared{
		StaffRoles: []snowflake.ID{10, 11},
		Logs:       core.LogChannels{Messages: 1, Members: 2, MemberUpdates: 3, Mod: 4},
	}
	if len(unknown) != 0 || len(problems) != 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("load = %+v, %v, %v; want %+v", got, unknown, problems, want)
	}
	if got, _, _ := load(SharedSpec(), nil); !reflect.DeepEqual(got, core.Shared{}) {
		t.Errorf("defaults = %+v, want nothing set", got)
	}
}

// TestSharedValidateKeys: Validate's errors land on the spec's staff_roles field.
func TestSharedValidateKeys(t *testing.T) {
	t.Parallel()
	_, _, problems := load(SharedSpec(), parseDoc(t, `{"staff_roles": ["5", "5"]}`))
	if len(problems) != 1 || problems[0].Error() != "staff_roles: lists 5 twice" {
		t.Errorf("problems = %v, want staff_roles: lists 5 twice", problems)
	}
	// A zero role can't come from a document (decode refuses it) but can from a value.
	got := fieldErrors(SharedSpec(), core.Shared{StaffRoles: []snowflake.ID{0}}.Validate())
	if want := []core.FieldError{core.NewFieldError("staff_roles", core.MsgText, "contains 0")}; !sameProblems(got, want) {
		t.Errorf("fieldErrors = %v, want %v", got, want)
	}
}
