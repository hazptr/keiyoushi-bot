package settings

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/hazptr/kei-kun/internal/core"
)

// CheckSpec checks a spec: names and keys valid and unique, each field's options fitting its
// kind, every field in a section and each section's fields listed together, every leaf of T reached by exactly one field (by reflection, here only), at most one
// Shadow field and its default true, and a default that validates and survives encoding and
// decoding unchanged (checked once the fields are sound). Each group's tests call it.
func CheckSpec[T core.Settings](s Spec[T]) error {
	var errs []error
	if !validName(s.Name, '-') {
		errs = append(errs, fmt.Errorf("group name %q: want [a-z0-9-]+", s.Name))
	}
	if !validName(s.Module, '-') {
		errs = append(errs, fmt.Errorf("module %q: want [a-z0-9-]+", s.Module))
	}
	if s.Title == "" {
		errs = append(errs, errors.New("title is empty"))
	}
	fieldErrs := append(checkFields(s.Fields), checkLeaves(s.Fields)...)
	errs = append(errs, fieldErrs...)
	switch {
	case s.Default == nil:
		errs = append(errs, errors.New("no default"))
	case len(fieldErrs) == 0:
		// The default is checked through the fields, so only once they are sound.
		errs = append(errs, checkDefault(s)...)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("settings group %q: %w", s.Name, err)
	}
	return nil
}

// validName reports whether s is non-empty and only [a-z0-9] and sep.
func validName(s string, sep rune) bool {
	return s != "" && strings.IndexFunc(s, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != sep
	}) < 0
}

func checkFields[T any](fields []Field[T]) []error {
	var errs []error
	seen := make(map[string]bool, len(fields))
	sections := make(map[string]bool)
	shadows := 0
	prev := ""
	for _, f := range fields {
		i := f.Info()
		if i.Section != prev && sections[i.Section] {
			errs = append(errs, fmt.Errorf("key %q: section %q is split; list its fields together", i.Key, i.Section))
		}
		sections[i.Section] = true
		prev = i.Section
		if !validName(i.Key, '_') {
			errs = append(errs, fmt.Errorf("key %q: want [a-z0-9_]+", i.Key))
		}
		if seen[i.Key] {
			errs = append(errs, fmt.Errorf("key %q: listed twice", i.Key))
		}
		seen[i.Key] = true
		if i.Shadow {
			shadows++
		}
		for _, err := range checkOpts(i) {
			errs = append(errs, fmt.Errorf("key %q: %w", i.Key, err))
		}
	}
	if shadows > 1 {
		errs = append(errs, fmt.Errorf("%d shadow fields, want at most one", shadows))
	}
	return errs
}

// checkOpts refuses options the field's kind has no use for, so none is set in vain.
func checkOpts(i FieldInfo) []error {
	var errs []error
	if i.Label == "" {
		errs = append(errs, errors.New("no label"))
	}
	if i.Section == "" {
		errs = append(errs, errors.New("no section"))
	}
	switch i.Kind {
	case KindBool, KindInt, KindDuration, KindEnum:
		if i.Optional {
			errs = append(errs, fmt.Errorf("%s can't be optional", i.Kind))
		}
	default:
	}
	if i.Kind == KindEnum {
		errs = append(errs, checkChoices(i.Choices)...)
	}
	if i.MaxLen != 0 && (i.Kind != KindString || i.MaxLen < 0) {
		errs = append(errs, errors.New("MaxLen is for strings, and not negative"))
	}
	if len(i.ChannelTypes) > 0 && i.Kind != KindChannel && i.Kind != KindChannels {
		errs = append(errs, errors.New("ChannelTypes are for channels"))
	}
	return errs
}

func checkChoices(choices []Choice) []error {
	if len(choices) == 0 {
		return []error{errors.New("enum has no choices")}
	}
	var errs []error
	seen := make(map[string]bool, len(choices))
	for _, c := range choices {
		switch {
		case c.Value == "" || c.Label == "":
			errs = append(errs, fmt.Errorf("choice %q: value and label must be set", c.Value))
		case seen[c.Value]:
			errs = append(errs, fmt.Errorf("choice %q listed twice", c.Value))
		}
		seen[c.Value] = true
	}
	return errs
}

// leaf is a non-struct field of the settings type, nested structs flattened.
type leaf struct {
	path   string
	offset uintptr
	typ    reflect.Type
}

func leaves(t reflect.Type, offset uintptr, prefix string, out []leaf) []leaf {
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Type.Kind() == reflect.Struct {
			out = leaves(f.Type, offset+f.Offset, prefix+f.Name+".", out)
			continue
		}
		out = append(out, leaf{path: prefix + f.Name, offset: offset + f.Offset, typ: f.Type})
	}
	return out
}

// checkLeaves matches each field's accessor to a leaf of T by the address it returns within one
// value of T: every leaf must be reached by exactly one field.
func checkLeaves[T any](fields []Field[T]) []error {
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct {
		return []error{fmt.Errorf("settings type %s: want a struct", t)}
	}
	all := leaves(t, 0, "", nil)
	by := make(map[string]string, len(all)) // leaf path -> key
	v := new(T)
	base := reflect.ValueOf(v).Pointer()
	var errs []error
	for _, f := range fields {
		key := f.Info().Key
		p := reflect.ValueOf(f.target(v))
		if p.IsNil() {
			errs = append(errs, fmt.Errorf("key %q: accessor returns nil", key))
			continue
		}
		addr := p.Pointer()
		i := slices.IndexFunc(all, func(l leaf) bool {
			return addr-base == l.offset && l.typ == p.Type().Elem() // below base wraps around
		})
		if i < 0 {
			errs = append(errs, fmt.Errorf("key %q: accessor doesn't reach a field of %s", key, t))
			continue
		}
		if other, ok := by[all[i].path]; ok {
			errs = append(errs, fmt.Errorf("keys %q and %q both set %s", other, key, all[i].path))
		}
		by[all[i].path] = key
	}
	for _, l := range all {
		if _, ok := by[l.path]; !ok {
			errs = append(errs, fmt.Errorf("%s.%s has no field", t, l.path))
		}
	}
	return errs
}

// checkDefault validates the default, round-trips it through a document and checks the shadow
// toggle starts on.
func checkDefault[T core.Settings](s Spec[T]) []error {
	def := s.Default()
	var errs []error
	if err := def.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("default doesn't validate: %w", err))
	}
	doc, err := encode(s, def)
	if err != nil {
		return append(errs, err)
	}
	got, _, problems := decode(s, doc)
	for _, p := range problems {
		errs = append(errs, fmt.Errorf("default doesn't decode: %w", p))
	}
	if len(problems) == 0 && !reflect.DeepEqual(got, def) {
		errs = append(errs, fmt.Errorf("default decodes as %+v, want %+v (empty lists must be nil)", got, def))
	}
	for _, f := range s.Fields {
		if f.Info().Shadow && string(doc[f.Info().Key]) != "true" {
			errs = append(errs, errors.New("shadow must default to true"))
		}
	}
	return errs
}
