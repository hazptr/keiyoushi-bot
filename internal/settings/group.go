package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/db"
)

// Errors of Write and Set callers branch on.
var (
	// ErrConflict: the group changed since the patch's base version. The Doc returned with it is
	// the current one.
	ErrConflict = errors.New("settings changed since read")
	// ErrNotSeeded: the group has no row yet; the bot seeds it on its first start.
	ErrNotSeeded = errors.New("settings not seeded (bot not started yet)")
	// ErrUnknownKey: a patch names a key the group doesn't have.
	ErrUnknownKey = errors.New("unknown setting")
)

// ValidationError is a refused write: the patched document doesn't decode or validate. Fields
// lists every problem of the document, the patched keys and the rest; Field "" is about the
// group as a whole.
type ValidationError struct{ Fields []core.FieldError }

// Error lists the problems.
func (e ValidationError) Error() string {
	msgs := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		msgs[i] = f.Error()
	}
	return "invalid settings: " + strings.Join(msgs, "; ")
}

// Ways a version is written, as the audit table records them.
const (
	ViaSeed      = "seed"      // the bot's first start, from the seed or the defaults
	ViaCLI       = "cli"       // kei-kun settings set
	ViaDashboard = "dashboard" // the web dashboard
)

// Actor is who writes a change.
type Actor struct {
	// UserID is the staff member; 0 for a CLI write that names nobody.
	UserID snowflake.ID
	Via    string // ViaDashboard or ViaCLI
}

// Patch is a change to a group's document.
type Patch struct {
	// BaseVersion is the version the change was made on; another one is ErrConflict.
	BaseVersion int64
	// Values replace their keys. A value of null clears an ID or a list; it is not a reset.
	Values map[string]json.RawMessage
	// Reset removes these keys from the document, so they take their defaults (and follow them
	// when the defaults change). A key no field knows may be reset if the document holds it:
	// that removes it for good.
	Reset []string
}

// Doc is a group's document as stored.
type Doc struct {
	// Exists is false when the group has no row yet; Values are then the defaults.
	Exists    bool
	Version   int64
	Values    map[string]json.RawMessage // every stored key, unknown ones too; read-only
	UpdatedAt time.Time
	UpdatedBy snowflake.ID // 0: the seed, or a CLI write naming nobody
	// Problems are the document's decode and Validate problems, all of them; Field "" is about
	// the group as a whole. A document with problems isn't in use.
	Problems []core.FieldError
	// Restart: the group's module has been down since start, so a valid value applies on the
	// next restart. Only for groups registered with Register.
	Restart bool
}

// Change is one version of a group, from the audit table.
type Change struct {
	Version int64
	// Before is the document this version replaced; nil for the seed (version 1).
	Before, After map[string]json.RawMessage
	ActorID       snowflake.ID // 0: the seed, or a CLI write naming nobody
	Via           string       // ViaSeed, ViaCLI or ViaDashboard
	At            time.Time
}

// maxHistory bounds one History call.
const maxHistory = 1000

// Group is a settings group with its type erased, for editors (the dashboard, the CLI).
type Group struct {
	reg    *Registry
	name   string
	module string
	title  string
	fields []FieldInfo
	impl   groupImpl
	// registered: added by Register, so it has a snapshot and may have a live value. Set
	// before the group is published, never changed.
	registered bool
	// lock is held around a Set's transaction and install, so installs follow commits.
	lock chan struct{}
	snap atomic.Pointer[Doc]
	// beforeInstall, when set (by tests only), runs in Set between the commit and the install.
	beforeInstall func()
}

// groupImpl is the typed side of a group.
type groupImpl interface {
	defaults() (map[string]json.RawMessage, error)
	evaluate(doc map[string]json.RawMessage) evaluation
	hasLive() bool
}

// evaluation is a document decoded and validated.
type evaluation struct {
	problems []core.FieldError
	// encoded is the decoded value encoded again, every field in its canonical form; nil when
	// there are problems.
	encoded map[string]json.RawMessage
	// install makes the decoded value the group's live value; nil when it has problems or the
	// group has no live value.
	install func()
}

type typed[T core.Settings] struct {
	spec Spec[T]
	// live is set by Register before the group is published, and only if the stored value was
	// valid at start; never changed after.
	live *Live[T]
}

func (t *typed[T]) defaults() (map[string]json.RawMessage, error) {
	return encode(t.spec, t.spec.Default())
}

func (t *typed[T]) hasLive() bool { return t.live != nil }

func (t *typed[T]) evaluate(doc map[string]json.RawMessage) evaluation {
	v, _, problems := load(t.spec, doc)
	if len(problems) > 0 {
		return evaluation{problems: problems}
	}
	encoded, err := encode(t.spec, v)
	if err != nil {
		return evaluation{problems: []core.FieldError{core.TextError(err.Error())}}
	}
	ev := evaluation{encoded: encoded}
	if t.live != nil {
		live := t.live
		ev.install = func() { live.install(v) }
	}
	return ev
}

func newGroup[T core.Settings](r *Registry, s Spec[T]) (*Group, *typed[T], error) {
	if err := CheckSpec(s); err != nil {
		return nil, nil, err
	}
	fields := make([]FieldInfo, len(s.Fields))
	for i, f := range s.Fields {
		fields[i] = f.Info()
	}
	impl := &typed[T]{spec: s}
	return &Group{
		reg: r, name: s.Name, module: s.Module, title: s.Title, fields: fields, impl: impl,
		lock: make(chan struct{}, 1),
	}, impl, nil
}

// Name is the group's key.
func (g *Group) Name() string { return g.name }

// Module is the owning module's name; "core" for shared.
func (g *Group) Module() string { return g.module }

// Title is the group's heading.
func (g *Group) Title() string { return g.title }

// Fields describes the group's settings in spec order.
func (g *Group) Fields() []FieldInfo {
	out := slices.Clone(g.fields)
	for i := range out {
		out[i].Choices = slices.Clone(out[i].Choices)
		out[i].ChannelTypes = slices.Clone(out[i].ChannelTypes)
	}
	return out
}

// Defaults is the group's default document, every field in its canonical form.
func (g *Group) Defaults() (map[string]json.RawMessage, error) { return g.impl.defaults() }

// down reports whether the group's module is down since start: registered without a live value.
func (g *Group) down() bool {
	return g.registered && !g.impl.hasLive()
}

// docOf is the Doc of a stored row.
func (g *Group) docOf(r row, problems []core.FieldError) Doc {
	return Doc{
		Exists: true, Version: r.version, Values: r.values, UpdatedAt: r.updatedAt, UpdatedBy: r.updatedBy,
		Problems: problems, Restart: g.down(),
	}
}

// Load reads the group's row without seeding it: the raw document (unknown keys too) with its
// decode and Validate problems. A missing row gives the defaults with Exists false.
func (g *Group) Load(ctx context.Context) (Doc, error) {
	r, ok, err := readRow(ctx, g.reg.pool, g.reg.guild, g.name)
	if err != nil {
		return Doc{}, err
	}
	if !ok {
		values, err := g.impl.defaults()
		if err != nil {
			return Doc{}, err
		}
		return Doc{Values: values, Restart: g.down()}, nil
	}
	return g.docOf(r, g.impl.evaluate(r.values).problems), nil
}

// Write patches the stored document, decodes and validates the result and commits it as the
// next version with an audit row. It never seeds (ErrNotSeeded) and installs nothing: the
// bot's live value changes through Set, or on its next start.
//
// Each field the document holds is stored in its canonical form (a duration as "1h30m", text as
// it decodes), unknown keys as they are. A patch that leaves the document as it is writes
// nothing and returns the current Doc.
//
// A stale p.BaseVersion is ErrConflict, returned with the current Doc. A document that doesn't
// decode or validate is a ValidationError listing all its problems; a key no field has is
// ErrUnknownKey. Other errors are the database's.
func (g *Group) Write(ctx context.Context, a Actor, p Patch) (Doc, error) {
	res, err := g.write(ctx, a, p)
	if errors.Is(err, ErrConflict) {
		return res.doc, err
	}
	if err != nil {
		return Doc{}, err
	}
	return res.doc, nil
}

// writeResult is what a write read and wrote.
type writeResult struct {
	// read: the row was read under its lock; doc and install are what it holds at the end of
	// the write, the new version on success.
	read    bool
	doc     Doc
	install func()
}

func (g *Group) write(ctx context.Context, a Actor, p Patch) (writeResult, error) {
	if a.Via != ViaDashboard && a.Via != ViaCLI {
		return writeResult{}, fmt.Errorf("write settings group %s: unknown actor via %q", g.name, a.Via)
	}
	var res writeResult
	var refused error
	err := db.InTx(ctx, g.reg.pool, func(tx pgx.Tx) error {
		var err error
		res, refused, err = g.writeTx(ctx, tx, a, p)
		return err
	})
	if err != nil {
		return writeResult{}, fmt.Errorf("write settings group %s: %w", g.name, err)
	}
	return res, refused
}

// writeTx is write's transaction. refused is ErrNotSeeded, ErrConflict or a refused patch, with
// nothing written; err is the database's.
func (g *Group) writeTx(ctx context.Context, tx pgx.Tx, a Actor, p Patch) (res writeResult, refused, err error) {
	cur, ok, err := lockRow(ctx, tx, g.reg.guild, g.name)
	if err != nil {
		return writeResult{}, nil, err
	}
	if !ok {
		return writeResult{}, ErrNotSeeded, nil
	}
	ev := g.impl.evaluate(cur.values)
	res = writeResult{read: true, doc: g.docOf(cur, ev.problems), install: ev.install}
	if cur.version != p.BaseVersion {
		return res, ErrConflict, nil
	}
	values, refused := g.applyPatch(cur.values, p)
	if refused != nil {
		return res, refused, nil
	}
	if ev = g.impl.evaluate(values); len(ev.problems) > 0 {
		return res, ValidationError{Fields: ev.problems}, nil
	}
	for key := range values {
		if v, known := ev.encoded[key]; known {
			values[key] = v
		}
	}
	if sameDocument(cur.values, values) {
		return res, nil, nil
	}
	next, ok, err := updateRow(ctx, tx, g.reg.guild, g.name, p.BaseVersion, values, a.UserID)
	if err != nil {
		return writeResult{}, nil, err
	}
	if !ok {
		return res, ErrConflict, nil
	}
	if err := insertAudit(ctx, tx, g.reg.guild, g.name, next, a.Via); err != nil {
		return writeResult{}, nil, err
	}
	return writeResult{read: true, doc: g.docOf(next, nil), install: ev.install}, nil, nil
}

// sameDocument reports whether a and b hold the same keys with the same JSON values, whitespace
// aside.
func sameDocument(a, b map[string]json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for key, av := range a {
		bv, ok := b[key]
		if !ok || !bytes.Equal(compact(av), compact(bv)) {
			return false
		}
	}
	return true
}

// compact is raw without insignificant whitespace; raw itself if it isn't valid JSON.
func compact(raw json.RawMessage) []byte {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return raw
	}
	return b.Bytes()
}

// applyPatch returns doc with p applied: Values replace their keys, Reset keys are removed. A
// key in Values must be a field's; a key in Reset a field's or one doc holds.
func (g *Group) applyPatch(doc map[string]json.RawMessage, p Patch) (map[string]json.RawMessage, error) {
	known := make(map[string]bool, len(g.fields))
	for i := range g.fields {
		known[g.fields[i].Key] = true
	}
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(p.Values)) {
		if !known[key] {
			errs = append(errs, fmt.Errorf("%w %q", ErrUnknownKey, key))
		}
	}
	for _, key := range p.Reset {
		_, stored := doc[key]
		_, set := p.Values[key]
		switch {
		case set:
			errs = append(errs, fmt.Errorf("setting %q both set and reset", key))
		case !known[key] && !stored:
			errs = append(errs, fmt.Errorf("%w %q", ErrUnknownKey, key))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	out := patch(doc, p.Values)
	for _, key := range p.Reset {
		delete(out, key)
	}
	return out, nil
}

// History reads up to limit versions of the group from the audit table, newest first: all of
// them when before is 0, else those below version before. limit is 1 to 1000.
func (g *Group) History(ctx context.Context, before int64, limit int) ([]Change, error) {
	if limit < 1 || limit > maxHistory {
		return nil, fmt.Errorf("history of settings group %s: limit %d, want 1 to %d", g.name, limit, maxHistory)
	}
	return listAudit(ctx, g.reg.pool, g.reg.guild, g.name, before, int32(limit))
}

// Snapshot is the group's installed document, valid or not: what Register loaded and each Set
// left. A group added with Describe has none (a zero Doc).
func (g *Group) Snapshot() Doc {
	d := g.snap.Load()
	if d == nil {
		return Doc{}
	}
	out := *d
	out.Values = maps.Clone(d.Values)
	out.Problems = slices.Clone(d.Problems)
	return out
}

// Check applies p to the snapshot and returns the result's decode and Validate problems,
// writing nothing; a patch naming an unknown key is a group-level problem. It ignores
// p.BaseVersion.
func (g *Group) Check(p Patch) []core.FieldError {
	values, err := g.applyPatch(g.Snapshot().Values, p)
	if err != nil {
		return []core.FieldError{core.TextError(err.Error())}
	}
	return g.impl.evaluate(values).problems
}

// Set is Write, then the install of the row it read: a group registered with Register only.
// On success the new value becomes the snapshot and, if the module runs, its live value; on
// ErrConflict or a refused patch the row's current value does, so the snapshot is never
// staler than the database. A module down since start gets the value on the next restart
// (Doc.Restart). Concurrent Sets of a group take turns, so installs follow commit order; a
// Set waiting for its turn gives up when ctx ends. If the commit fails in a way that leaves its
// outcome unknown (the connection broke), Set returns the error and installs nothing; the
// next Set then conflicts if it landed and installs what the row holds.
func (g *Group) Set(ctx context.Context, a Actor, p Patch) (Doc, error) {
	if !g.registered {
		return Doc{}, fmt.Errorf("set settings group %s: not registered", g.name)
	}
	select {
	case g.lock <- struct{}{}:
	case <-ctx.Done():
		return Doc{}, fmt.Errorf("set settings group %s: %w", g.name, ctx.Err())
	}
	defer func() { <-g.lock }()
	res, err := g.write(ctx, a, p)
	if g.beforeInstall != nil {
		g.beforeInstall()
	}
	if res.read {
		snap := res.doc
		snap.Values = maps.Clone(res.doc.Values)
		g.snap.Store(&snap)
		if res.install != nil {
			res.install()
		}
	}
	switch {
	case errors.Is(err, ErrConflict):
		return res.doc, err
	case err != nil:
		return Doc{}, err
	}
	return res.doc, nil
}
