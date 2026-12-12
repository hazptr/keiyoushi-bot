package settingscli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/settings"
)

type mode string

// sample is a test group with a field of each kind the CLI formats differently.
type sample struct {
	Shadow bool
	Name   string
	Mode   mode
	Room   snowflake.ID
	Rooms  []snowflake.ID
	Wait   time.Duration
	Count  int
}

// Validate: count at least 1; mode b needs a room (a rule naming room, which may be a default).
func (s sample) Validate() error {
	var errs []error
	if s.Count < 1 {
		errs = append(errs, core.FieldError{Field: "count", Msg: "must be at least 1"})
	}
	if s.Mode == "b" && s.Room == 0 {
		errs = append(errs, core.FieldError{Field: "room", Msg: "must be set with mode b"})
	}
	return errors.Join(errs...)
}

func sampleSpec() settings.Spec[sample] {
	return settings.Spec[sample]{
		Name: "sample", Module: "sample", Title: "Sample",
		Default: func() sample { return sample{Shadow: true, Name: "hello", Mode: "a", Wait: 30 * time.Second, Count: 3} },
		Fields: []settings.Field[sample]{
			settings.Shadow(func(s *sample) *bool { return &s.Shadow }),
			settings.String("name", func(s *sample) *string { return &s.Name }, settings.Opts{Label: "Name"}),
			settings.Enum("mode", func(s *sample) *mode { return &s.Mode },
				[]settings.Choice{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}}, settings.Opts{Label: "Mode"}),
			settings.Channel("room", func(s *sample) *snowflake.ID { return &s.Room }, settings.Opts{Label: "Room"}),
			settings.Channels("rooms", func(s *sample) *[]snowflake.ID { return &s.Rooms }, settings.Opts{Label: "Rooms"}),
			settings.Duration("wait", func(s *sample) *time.Duration { return &s.Wait }, settings.Opts{Label: "Wait"}),
			settings.Int("count", func(s *sample) *int { return &s.Count }, settings.Opts{Label: "Count"}),
		},
	}
}

// fakeEditor is a described sample group whose stored state, history and write result are given.
type fakeEditor struct {
	*settings.Group
	doc         settings.Doc
	hist        []settings.Change
	after       settings.Doc // Write's result
	writeErr    error
	defaultsErr error
	writes      []settings.Patch
	actors      []settings.Actor
}

func newFake(t *testing.T) *fakeEditor {
	t.Helper()
	g, err := settings.Describe(settings.NewRegistry(nil, 1, slog.New(slog.DiscardHandler)), sampleSpec())
	if err != nil {
		t.Fatal(err)
	}
	return &fakeEditor{Group: g}
}

func (f *fakeEditor) Load(context.Context) (settings.Doc, error) { return f.doc, nil }

func (f *fakeEditor) History(_ context.Context, _ int64, limit int) ([]settings.Change, error) {
	return f.hist[:min(limit, len(f.hist))], nil
}

func (f *fakeEditor) Write(_ context.Context, a settings.Actor, p settings.Patch) (settings.Doc, error) {
	f.writes = append(f.writes, p)
	f.actors = append(f.actors, a)
	return f.after, f.writeErr
}

func (f *fakeEditor) Defaults() (map[string]json.RawMessage, error) {
	if f.defaultsErr != nil {
		return nil, f.defaultsErr
	}
	return f.Group.Defaults()
}

func values(t *testing.T, s string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

var at = time.Date(2026, 12, 12, 10, 4, 5, 0, time.UTC) //nolint:gochecknoglobals // a test fixture

// runOn runs args on eds and returns the status and both outputs.
func runOn(t *testing.T, args []string, eds ...Editor) (code int, out, errOut string) {
	t.Helper()
	var o, e strings.Builder
	open := func(context.Context) ([]Editor, func(), error) { return eds, func() {}, nil }
	code = Run(t.Context(), args, open, &o, &e)
	return code, o.String(), e.String()
}

func TestParseArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want request
		err  string // "" for none
	}{
		{"show all", []string{"show"}, request{verb: "show", limit: 20}, ""},
		{"show one", []string{"show", "antispam"}, request{verb: "show", group: "antispam", limit: 20}, ""},
		{"set one", []string{"set", "antispam", "shadow", "false"}, request{
			verb: "set", group: "antispam", pairs: []keyValue{{"shadow", "false"}}, keys: []string{"shadow"}, limit: 20,
		}, ""},
		{"set two, by", []string{"set", "--by", "42", "shared", "staff_roles", "1,2", "log_mod", ""}, request{
			verb: "set", group: "shared", pairs: []keyValue{{"staff_roles", "1,2"}, {"log_mod", ""}},
			keys: []string{"staff_roles", "log_mod"}, by: 42, limit: 20,
		}, ""},
		{"by trimmed", []string{"reset", "--by", " 42 ", "antispam", "a"}, request{
			verb: "reset", group: "antispam", keys: []string{"a"}, by: 42, limit: 20,
		}, ""},
		{"set negative value", []string{"set", "antispam", "duplicate_channels", "-1"}, request{
			verb: "set", group: "antispam", pairs: []keyValue{{"duplicate_channels", "-1"}},
			keys: []string{"duplicate_channels"}, limit: 20,
		}, ""},
		{"reset", []string{"reset", "-by=7", "antispam", "a", "b"}, request{
			verb: "reset", group: "antispam", keys: []string{"a", "b"}, by: 7, limit: 20,
		}, ""},
		{"history", []string{"history", "--limit", "5", "modlog"}, request{verb: "history", group: "modlog", limit: 5}, ""},
		{"help", []string{"help"}, request{}, "flag: help requested"},
		{"-h", []string{"set", "-h"}, request{}, "set: flag: help requested"},
		{"nothing", nil, request{}, "missing subcommand"},
		{"unknown subcommand", []string{"get"}, request{}, `unknown subcommand "get"`},
		{"show two groups", []string{"show", "shared", "modlog"}, request{}, "show takes at most a group"},
		{"set without value", []string{"set", "antispam", "shadow"}, request{}, "set takes a group, then a key and a value for each setting"},
		{"set odd", []string{"set", "antispam", "shadow", "false", "x"}, request{}, "set takes a group, then a key and a value for each setting"},
		{"set key twice", []string{"set", "antispam", "shadow", "false", "shadow", "true"}, request{}, `set names "shadow" twice`},
		{"reset key twice", []string{"reset", "antispam", "a", "a"}, request{}, `reset names "a" twice`},
		{"reset nothing", []string{"reset", "antispam"}, request{}, "reset takes a group and at least one key"},
		{"history no group", []string{"history"}, request{}, "history takes one group"},
		{"by not an ID", []string{"set", "--by", "me", "antispam", "shadow", "false"}, request{}, `--by: "me" is not a Discord user ID`},
		{"by empty", []string{"set", "--by", "", "antispam", "shadow", "false"}, request{}, `--by: "" is not a Discord user ID`},
		{"by empty, = form", []string{"reset", "--by=", "antispam", "shadow"}, request{}, `--by: "" is not a Discord user ID`},
		{"by zero", []string{"reset", "--by", "0", "antispam", "shadow"}, request{}, `--by: "0" is not a Discord user ID`},
		{
			"by above BIGINT",
			[]string{"reset", "--by", "9223372036854775808", "antispam", "shadow"},
			request{},
			`--by: "9223372036854775808" is not a Discord user ID`,
		},
		{"by on show", []string{"show", "--by", "1"}, request{}, "show: flag provided but not defined: -by"},
		{"limit zero", []string{"history", "--limit", "0", "modlog"}, request{}, "--limit 0: want 1 to 1000"},
		{"limit too high", []string{"history", "--limit", "1001", "modlog"}, request{}, "--limit 1001: want 1 to 1000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseArgs(tt.args)
			if tt.err != "" {
				if err == nil || err.Error() != tt.err {
					t.Errorf("err = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.verb != tt.want.verb || got.group != tt.want.group || !slices.Equal(got.pairs, tt.want.pairs) ||
				!slices.Equal(got.keys, tt.want.keys) || got.by != tt.want.by || got.limit != tt.want.limit {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestRunBeforeTheGroups: usage and help need no groups; an unknown group is a usage error
// once they are known; a failing open is a failure.
func TestRunBeforeTheGroups(t *testing.T) {
	t.Parallel()
	opened := false
	open := func(context.Context) ([]Editor, func(), error) {
		opened = true
		return nil, nil, errors.New("connect to the database: refused")
	}
	var out, errOut strings.Builder
	if code := Run(t.Context(), []string{"set", "x"}, open, &out, &errOut); code != 2 || opened ||
		errOut.String() != "kei-kun settings: set takes a group, then a key and a value for each setting\n"+Usage {
		t.Errorf("usage = %d, opened %v, %q", code, opened, errOut.String())
	}
	out.Reset()
	if code := Run(t.Context(), []string{"--help"}, open, &out, &errOut); code != 0 || opened || out.String() != Usage {
		t.Errorf("help = %d, %q", code, out.String())
	}
	errOut.Reset()
	if code := Run(t.Context(), []string{"show"}, open, &out, &errOut); code != 1 ||
		errOut.String() != "kei-kun settings: connect to the database: refused\n" {
		t.Errorf("open failing = %d, %q", code, errOut.String())
	}
	code, _, e := runOn(t, []string{"history", "nosuch"}, newFake(t))
	if code != 2 || e != "kei-kun settings: unknown group \"nosuch\"; the groups are sample\n"+Usage {
		t.Errorf("unknown group = %d, %q", code, e)
	}
}

// TestShowOutput is show's output for stored, invalid and unstored groups.
func TestShowOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		doc  settings.Doc
		hist []settings.Change
		want string
	}{
		{"stored", settings.Doc{
			Exists: true, Version: 3, UpdatedAt: at, UpdatedBy: 42,
			Values: values(t, `{"shadow": false, "name": "it's \"x\"\nok", "room": "40", "rooms": ["1","2"], "wait": "1m0s"}`),
		}, []settings.Change{{Version: 3, Via: settings.ViaCLI, ActorID: 42, At: at}}, `sample (Sample): version 3, cli by 42 at 2026-12-12 10:04:05 UTC
  shadow  false             bool
  name    $'it\'s "x"\nok'  string
  mode    a                 a|b       default
  room    40                channel
  rooms   1,2               channels
  wait    1m0s              duration
  count   3                 int       default
`},
		{"invalid", settings.Doc{
			Exists: true, Version: 2, UpdatedAt: at,
			Values: values(t, `{"name": "a b", "mode": "b", "count": "x", "old_key": [1, 2]}`),
			Problems: []core.FieldError{
				{Field: "count", Msg: "want a whole number"}, {Field: "room", Msg: "must be set with mode b"},
			},
		}, []settings.Change{{Version: 1, Via: settings.ViaSeed, At: at}}, `sample (Sample): version 2, at 2026-12-12 10:04:05 UTC
  shadow   true   bool      default
  name     'a b'  string
  mode     b      a|b
  room     ''     channel   invalid
  rooms    ''     channels  default
  wait     30s    duration  default
  count    "x"    int       invalid
  old_key  [1,2]            unknown key
  invalid: the modules using it stay down until it is fixed and the bot restarted
    count: want a whole number
    room: must be set with mode b
`},
		{"not stored", settings.Doc{}, nil, `sample (Sample): not stored yet, the bot stores it on its first start; the defaults:
  shadow  true   bool      default
  name    hello  string    default
  mode    a      a|b       default
  room    ''     channel   default
  rooms   ''     channels  default
  wait    30s    duration  default
  count   3      int       default
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ed := newFake(t)
			ed.doc, ed.hist = tt.doc, tt.hist
			if !ed.doc.Exists {
				d, err := ed.Defaults()
				if err != nil {
					t.Fatal(err)
				}
				ed.doc.Values = d
			}
			code, out, errOut := runOn(t, []string{"show", "sample"}, ed)
			if code != 0 || out != tt.want || errOut != "" {
				t.Errorf("= %d, err %q, out:\n%s\nwant:\n%s", code, errOut, out, tt.want)
			}
		})
	}
}

// TestHistoryOutput is history's output: the seed's values, then each change key by key.
func TestHistoryOutput(t *testing.T) {
	t.Parallel()
	seed := values(t, `{"shadow": true, "mode": "a", "room": null, "name": "hi there"}`)
	v2 := values(t, `{"shadow": false, "mode": "a", "room": "7", "name": "hi there", "old_key": 1}`)
	v3 := values(t, `{"shadow": false, "room": "7", "name": "hi there"}`)
	ed := newFake(t)
	ed.hist = []settings.Change{
		{Version: 3, Before: v2, After: v3, Via: settings.ViaCLI, At: at.Add(time.Hour)},
		{Version: 2, Before: seed, After: v2, Via: settings.ViaDashboard, ActorID: 42, At: at.Add(time.Minute)},
		{Version: 1, After: seed, Via: settings.ViaSeed, At: at},
	}
	want := `version 3, cli at 2026-12-12 11:04:05 UTC
  mode: a -> (default)
  old_key: 1 -> (default)
version 2, dashboard by 42 at 2026-12-12 10:05:05 UTC
  shadow: true -> false
  room: '' -> 7
  old_key: (default) -> 1
version 1, seed at 2026-12-12 10:04:05 UTC
  shadow = true
  name = 'hi there'
  mode = a
  room = ''
`
	if code, out, errOut := runOn(t, []string{"history", "sample"}, ed); code != 0 || out != want {
		t.Errorf("= %d, err %q, out:\n%s\nwant:\n%s", code, errOut, out, want)
	}
	if code, out, _ := runOn(t, []string{"history", "--limit", "1", "sample"}, ed); code != 0 ||
		!strings.HasSuffix(out, "(2 older; --limit shows more)\n") {
		t.Errorf("= %d, out:\n%s", code, out)
	}
}

// TestShowHeaderWithoutVia: a history row of another version (a write between the reads) gives
// no via.
func TestShowHeaderWithoutVia(t *testing.T) {
	t.Parallel()
	ed := newFake(t)
	ed.doc = settings.Doc{Exists: true, Version: 3, UpdatedAt: at, Values: values(t, `{}`)}
	ed.hist = []settings.Change{{Version: 4, Via: settings.ViaDashboard, At: at}}
	if _, out, _ := runOn(t, []string{"show"}, ed); !strings.HasPrefix(out, "sample (Sample): version 3, at 2026-12-12 10:04:05 UTC\n") {
		t.Errorf("out:\n%s", out)
	}
}

// TestSetReportsWhatChanged: set and reset print the keys whose stored value changed, which a
// canonical rewrite can make other than the ones named, and pass --by as the actor.
func TestSetReportsWhatChanged(t *testing.T) {
	t.Parallel()
	ed := newFake(t)
	ed.doc = settings.Doc{Exists: true, Version: 4, Values: values(t, `{"shadow": true, "wait": "60m", "count": 3, "old": 1}`)}
	ed.after = settings.Doc{Exists: true, Version: 5, Values: values(t, `{"shadow": false, "wait": "1h0m0s"}`)}
	code, out, _ := runOn(t, []string{"set", "--by", "9", "sample", "shadow", "false", "count", "3"}, ed)
	want := "sample saved as version 5:\n  shadow = false\n  wait = 1h0m0s\n  count reset to the default (3)\n  old removed\n" +
		RestartHint + "\n"
	if code != 0 || out != want {
		t.Errorf("= %d, out %q, want %q", code, out, want)
	}
	if len(ed.writes) != 1 || ed.writes[0].BaseVersion != 4 || string(ed.writes[0].Values["count"]) != "3" ||
		ed.actors[0] != (settings.Actor{UserID: 9, Via: settings.ViaCLI}) {
		t.Errorf("writes %+v, actors %+v", ed.writes, ed.actors)
	}
}

// TestNothingAfterTheWrite: what the report needs is read before Write, so a failure there
// leaves the database alone.
func TestNothingAfterTheWrite(t *testing.T) {
	t.Parallel()
	ed := newFake(t)
	ed.doc = settings.Doc{Exists: true, Version: 1, Values: values(t, `{}`)}
	ed.defaultsErr = errors.New("broken spec")
	code, _, errOut := runOn(t, []string{"reset", "sample", "count"}, ed)
	if code != 1 || len(ed.writes) != 0 || errOut != "kei-kun settings: defaults of settings group sample: broken spec\n" {
		t.Errorf("= %d, %d writes, %q", code, len(ed.writes), errOut)
	}
}

// TestRefusedBeforeWrite: values that don't parse and unknown keys are all listed, and nothing
// is written.
func TestRefusedBeforeWrite(t *testing.T) {
	t.Parallel()
	ed := newFake(t)
	ed.doc = settings.Doc{Exists: true, Version: 1, Values: values(t, `{}`)}
	code, out, errOut := runOn(t, []string{"set", "sample", "shadow", "false", "count", "x", "nope", "1"}, ed)
	want := "kei-kun settings: refused, sample not changed:\n  count: want a whole number\n" +
		"  unknown setting \"nope\"; the keys are shadow, name, mode, room, rooms, wait, count\n"
	if code != 1 || out != "" || errOut != want || len(ed.writes) != 0 {
		t.Errorf("= %d, %q, %q, %d writes", code, out, errOut, len(ed.writes))
	}
}

func TestWriteFailure(t *testing.T) {
	t.Parallel()
	other := errors.New("connection reset")
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"conflict", settings.ErrConflict, "sample changed since it was read (now version 7); nothing written, run the command again"},
		{
			"not seeded", fmt.Errorf("x: %w", settings.ErrNotSeeded),
			"settings group sample isn't stored yet: start the bot once, it stores the group on its first start",
		},
		{
			"invalid",
			settings.ValidationError{Fields: []core.FieldError{{Field: "count", Msg: "must be at least 1"}, {Msg: "whole"}}},
			"refused, sample not changed:\n  count: must be at least 1\n  whole",
		},
		{
			"unknown keys", errors.Join(fmt.Errorf("%w %q", settings.ErrUnknownKey, "a"), fmt.Errorf("%w %q", settings.ErrUnknownKey, "b")),
			"refused, sample not changed:\n  unknown setting \"a\"\n  unknown setting \"b\"",
		},
		{"other", other, "connection reset"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := writeFailure("sample", tt.err, settings.Doc{Version: 7})
			if got := failureText(err); got != tt.want {
				t.Errorf("= %q, want %q", got, tt.want)
			}
		})
	}
	if err := writeFailure("sample", other, settings.Doc{}); !errors.Is(err, other) {
		t.Errorf("other error not passed on: %v", err)
	}
}

// failingWriter fails every write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// TestOutputFailure: output that can't be written is a failure; after a change, the message
// says the change may have been saved.
func TestOutputFailure(t *testing.T) {
	t.Parallel()
	ed := newFake(t)
	ed.doc = settings.Doc{Exists: true, Version: 1, Values: values(t, `{}`)}
	ed.after = settings.Doc{Exists: true, Version: 2, Values: values(t, `{"count": 4}`)}
	open := func(context.Context) ([]Editor, func(), error) { return []Editor{ed}, func() {}, nil }
	var errOut strings.Builder
	if code := Run(t.Context(), []string{"show"}, open, failingWriter{}, &errOut); code != 1 ||
		errOut.String() != "kei-kun settings: write output: broken pipe\n" {
		t.Errorf("show = %d, %q", code, errOut.String())
	}
	errOut.Reset()
	if code := Run(t.Context(), []string{"set", "sample", "count", "4"}, open, failingWriter{}, &errOut); code != 1 ||
		errOut.String() != "kei-kun settings: write output: broken pipe (the change may have been saved; check with show)\n" {
		t.Errorf("set = %d, %q", code, errOut.String())
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"", "''"},
		{"plain", "plain"},
		{"1,2", "1,2"},
		{"1h0m0s", "1h0m0s"},
		{"ünï", "ünï"},
		{"a b", "'a b'"},
		{"it's", `'it'\''s'`},
		{`back\slash "q" $HOME`, `'back\slash "q" $HOME'`},
		{"two\nlines", `$'two\nlines'`},
		{"tab\t'q' \\", `$'tab\t\'q\' \\'`},
	}
	for _, tt := range tests {
		if got := shellQuote(tt.in); got != tt.want {
			t.Errorf("shellQuote(%q) = %s, want %s", tt.in, got, tt.want)
		}
	}
	// A shell reads each back as the string.
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	for _, tt := range tests {
		out, err := exec.CommandContext(t.Context(), bash, "-c", "printf %s "+shellQuote(tt.in)).Output()
		if err != nil || string(out) != tt.in {
			t.Errorf("bash read %s as %q, %v; want %q", shellQuote(tt.in), out, err, tt.in)
		}
	}
}
