package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/hazptr/kei-kun/internal/antispam"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/modlog"
	"github.com/hazptr/kei-kun/internal/settings"
)

// botSettings are the settings groups as the modules take them.
type botSettings struct {
	shared   group[core.Shared]
	antispam group[antispam.Settings]
	modlog   group[modlog.Settings]
}

// group is one settings group: its live value, or the problems of its stored document that
// keep the modules using it down until it is fixed and the bot restarted.
type group[T core.Settings] struct {
	src core.Source[T] // nil when the stored document is invalid
	// problems name their fields group.key ("shared.staff_roles"), or the group alone for a
	// problem with the whole group: keys repeat across groups, and a module may use two.
	problems []core.FieldError
}

// settingsGroup is one entry of the settings list, its type erased.
type settingsGroup interface {
	name() string
	// checkSeed runs the group's seed on get's variables without storing anything.
	checkSeed(get func(string) string) error
	// register registers the group, seeded from get's variables, into its botSettings field.
	register(ctx context.Context, reg *settings.Registry, get func(string) string, log *slog.Logger) error
	// describe adds the group to reg without touching the database: the CLI's way in.
	describe(reg *settings.Registry) error
}

// settingsList is every settings group the bot has, in registration order, with its seed (nil
// for a group added after ADR 0004: the defaults) and the field of s it fills. A new module's
// group is one line here and a field in botSettings; the CLI (settingscli.go) describes the same
// list, so it needs nothing more.
func settingsList(s *botSettings) []settingsGroup {
	return []settingsGroup{
		&entry[core.Shared]{spec: settings.SharedSpec(), seed: seedShared, dst: &s.shared},
		&entry[antispam.Settings]{spec: antispam.SettingsSpec(), seed: seedAntispam, dst: &s.antispam},
		&entry[modlog.Settings]{spec: modlog.SettingsSpec(), seed: seedModlog, dst: &s.modlog},
	}
}

// entry is a settingsGroup of type T.
type entry[T core.Settings] struct {
	spec settings.Spec[T]
	seed func(get func(string) string) (T, error) // nil: the defaults
	dst  *group[T]
}

func (e *entry[T]) name() string { return e.spec.Name }

func (e *entry[T]) describe(reg *settings.Registry) error {
	if _, err := settings.Describe(reg, e.spec); err != nil {
		return fmt.Errorf("describe settings group %s: %w", e.spec.Name, err)
	}
	return nil
}

func (e *entry[T]) checkSeed(get func(string) string) error {
	if e.seed == nil {
		return nil
	}
	_, err := e.seed(get)
	return err
}

// loadSettings registers every settings group of settingsList, seeding a group that has no row
// yet from its variables (seed.go). Seeds are checked first: if one fails for a group with no
// row, every such failure is returned and nothing is stored. (Register checks a seed against
// the decoder too, which refuses nothing the seeds can produce: they bound IDs, and the groups
// have no strings.) Other errors are the database's. A stored group that is invalid is no
// error; its group carries the problems instead.
func loadSettings(ctx context.Context, reg *settings.Registry, get func(string) string, log *slog.Logger,
) (botSettings, error) {
	var s botSettings
	list := settingsList(&s)
	var errs []error
	for _, g := range list {
		seedErr := g.checkSeed(get)
		if seedErr == nil {
			continue
		}
		stored, err := reg.Stored(ctx, g.name())
		if err != nil {
			return botSettings{}, fmt.Errorf("settings group %s: %w", g.name(), err)
		}
		if !stored {
			errs = append(errs, fmt.Errorf("seed settings group %s: %w", g.name(), seedErr))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return botSettings{}, err
	}
	for _, g := range list {
		if err := g.register(ctx, reg, get, log); err != nil {
			return botSettings{}, err
		}
	}
	return s, nil
}

// register registers the group and logs what the environment can no longer change: a variable
// set to something other than the stored value, or invalid variables of a group stored
// already. Both are ignored, not fatal. Then one record says what was loaded.
func (e *entry[T]) register(ctx context.Context, reg *settings.Registry, get func(string) string, log *slog.Logger,
) error {
	var fromEnv func() (T, error)
	if e.seed != nil {
		fromEnv = func() (T, error) { return e.seed(get) }
	}
	spec := e.spec
	live, rep, err := settings.Register(ctx, reg, spec, fromEnv)
	if err != nil {
		return fmt.Errorf("register settings: %w", err)
	}
	if rep.SeedErr != nil {
		log.WarnContext(ctx, "invalid settings variables ignored: the group is stored already",
			slog.String("group", spec.Name), slog.Any("err", rep.SeedErr), slog.String("fix", fix(spec, "<key>")))
	}
	for _, key := range rep.Differs {
		v := envVariable(get, spec.Name, key)
		if v == "" {
			continue // the seed's value was the default, not the environment's
		}
		log.WarnContext(ctx, "settings variable differs from the stored value and is ignored",
			slog.String("variable", v), slog.String("group", spec.Name), slog.String("key", key),
			slog.String("fix", fix(spec, key)))
	}
	g, ok := reg.Group(spec.Name)
	if !ok {
		return fmt.Errorf("settings group %s: not found after Register", spec.Name)
	}
	snap := g.Snapshot()
	attrs := []slog.Attr{
		slog.String("group", spec.Name), slog.Int64("version", snap.Version), slog.Bool("seeded", rep.Seeded),
	}
	if live == nil {
		if len(rep.Problems) == 0 {
			return fmt.Errorf("settings group %s: registered without a value or problems", spec.Name)
		}
		problems := qualify(spec.Name, rep.Problems)
		log.ErrorContext(ctx, "stored settings invalid; their modules stay down until fixed and restarted",
			slog.String("group", spec.Name), slog.String("problems", joinProblems(problems)),
			slog.String("fix", fix(spec, "<key>")))
		*e.dst = group[T]{problems: problems}
		log.LogAttrs(ctx, slog.LevelInfo, "settings loaded", append(attrs, slog.Bool("valid", false))...)
		return nil
	}
	if a, ok := shadowAttr(g, snap); ok {
		attrs = append(attrs, a)
	}
	*e.dst = group[T]{src: live}
	log.LogAttrs(ctx, slog.LevelInfo, "settings loaded", append(attrs, slog.Bool("valid", true))...)
	return nil
}

// shadowAttr is the valid document snap's shadow mode, if g has one: its stored value, or the
// default (always on, settings.CheckSpec) when the key isn't stored.
func shadowAttr(g *settings.Group, snap settings.Doc) (slog.Attr, bool) {
	fields := g.Fields()
	for i := range fields {
		f := &fields[i]
		if !f.Shadow {
			continue
		}
		on := true
		if raw, ok := snap.Values[f.Key]; ok {
			if err := json.Unmarshal(raw, &on); err != nil {
				return slog.Any("shadow", err), true
			}
		}
		return slog.Bool("shadow", on), true
	}
	return slog.Attr{}, false
}

// fix tells how to change one of spec's settings now that the database holds them.
func fix[T core.Settings](spec settings.Spec[T], key string) string {
	return fmt.Sprintf("change it on the dashboard's %s page or with: kei-kun settings set %s %s <value>",
		spec.Title, spec.Name, key)
}

// qualify names each problem's field by group and key.
func qualify(group string, problems []core.FieldError) []core.FieldError {
	out := make([]core.FieldError, len(problems))
	for i, p := range problems {
		out[i] = core.FieldError{Field: group, Msg: p.Msg}
		if p.Field != "" {
			out[i].Field = group + "." + p.Field
		}
	}
	return out
}

func joinProblems(problems []core.FieldError) string {
	msgs := make([]string, len(problems))
	for i, p := range problems {
		msgs[i] = p.Error()
	}
	return strings.Join(msgs, "; ")
}
