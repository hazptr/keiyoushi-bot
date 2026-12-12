package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/db"
)

// Registry holds the guild's settings groups, stored in guild_settings (one JSON document per
// group, versioned) with every version in guild_settings_audit. Groups are added with Describe
// or Register at start; after that the registry and its groups are safe for concurrent use.
type Registry struct {
	pool  *pgxpool.Pool
	guild snowflake.ID
	log   *slog.Logger

	mu     sync.Mutex
	groups []*Group
}

// NewRegistry returns an empty registry for guild's settings.
func NewRegistry(pool *pgxpool.Pool, guild snowflake.ID, log *slog.Logger) *Registry {
	return &Registry{pool: pool, guild: guild, log: log}
}

// Groups returns the groups in the order they were added.
func (r *Registry) Groups() []*Group {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.groups)
}

// Group returns the group named name.
func (r *Registry) Group(name string) (*Group, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, g := range r.groups {
		if g.name == name {
			return g, true
		}
	}
	return nil, false
}

// Stored reports whether the group named name has a row for the registry's guild, reading the
// database only: the group need not be added. The bot asks before registering, so a start
// whose seeds are invalid stores nothing.
func (r *Registry) Stored(ctx context.Context, name string) (bool, error) {
	_, ok, err := readRow(ctx, r.pool, r.guild, name)
	return ok, err
}

func (r *Registry) add(g *Group) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, other := range r.groups {
		if other.name == g.name {
			return fmt.Errorf("settings group %q added twice", g.name)
		}
	}
	r.groups = append(r.groups, g)
	return nil
}

// Describe adds a spec without touching the database: the CLI's way in. The group has no
// snapshot; use Load and Write.
func Describe[T core.Settings](r *Registry, s Spec[T]) (*Group, error) {
	g, _, err := newGroup(r, s)
	if err != nil {
		return nil, err
	}
	if err := r.add(g); err != nil {
		return nil, err
	}
	return g, nil
}

// Registered is what Register found besides the live value.
type Registered struct {
	// Problems are the stored document's decode and Validate problems; with any, the live
	// value is nil and the group stays editable (Set) for the next start.
	Problems []core.FieldError
	// Seeded: the group had no row and was seeded now.
	Seeded bool
	// Differs lists the keys (spec order) whose value from seed differs from the stored one,
	// when the row existed already and so seed was ignored: the database wins. The seed's
	// value may be a default; the caller warns only for keys its environment set.
	Differs []string
	// SeedErr is seed's error when the row existed already: nothing needed seeding, so it was
	// not fatal and Differs is empty.
	SeedErr error
}

// Register adds the spec as a group the bot runs on: it loads the group's row, first seeding a
// missing one from seed (nil: the defaults) as version 1 with its audit row. When the stored
// document decodes and validates, live holds it; otherwise live is nil and rep.Problems says
// why. err is for the database, a bad spec, a name added twice, or a seed that fails or
// doesn't validate when the row is missing (a ValidationError).
func Register[T core.Settings](ctx context.Context, r *Registry, s Spec[T], seed func() (T, error)) (
	live *Live[T], rep Registered, err error,
) {
	g, impl, err := newGroup(r, s)
	if err != nil {
		return nil, Registered{}, err
	}
	cur, ok, err := readRow(ctx, r.pool, r.guild, s.Name)
	if err != nil {
		return nil, Registered{}, err
	}
	switch {
	case !ok:
		var v T
		cur, v, rep.Seeded, err = seedGroup(ctx, r, s, seed)
		if err != nil {
			return nil, Registered{}, err
		}
		if !rep.Seeded && seed != nil {
			// Another process seeded it first, so this seed lost to the stored row too.
			if rep.Differs, err = differs(s, cur.values, v); err != nil {
				return nil, Registered{}, err
			}
		}
	case seed != nil:
		v, serr := seed()
		if serr != nil {
			rep.SeedErr = fmt.Errorf("seed settings group %s: %w", s.Name, serr)
			break
		}
		if rep.Differs, err = differs(s, cur.values, v); err != nil {
			return nil, Registered{}, err
		}
	}
	v, unknown, problems := load(s, cur.values)
	if len(unknown) > 0 {
		r.log.WarnContext(ctx, "unknown settings keys ignored", slog.String("group", s.Name), slog.Any("keys", unknown))
	}
	rep.Problems = problems
	if len(problems) == 0 {
		live = newLive(v)
		impl.live = live
	}
	g.registered = true
	doc := g.docOf(cur, problems)
	g.snap.Store(&doc)
	if err := r.add(g); err != nil {
		return nil, Registered{}, err
	}
	return live, rep, nil
}

// seedGroup writes version 1 of a group from seed (nil: the defaults) and returns the row and
// the seed's value. If another process seeded it first, the row is that one and seeded false.
// A seed that doesn't decode back from its document or doesn't validate is a ValidationError,
// so a value only the decoder refuses (too long, blank, not a choice) is never stored.
func seedGroup[T core.Settings](ctx context.Context, r *Registry, s Spec[T], seed func() (T, error)) (
	cur row, v T, seeded bool, err error,
) {
	v = s.Default()
	if seed != nil {
		if v, err = seed(); err != nil {
			return row{}, v, false, fmt.Errorf("seed settings group %s: %w", s.Name, err)
		}
	}
	values, err := encode(s, v)
	if err != nil {
		return row{}, v, false, err
	}
	if _, _, problems := load(s, values); len(problems) > 0 {
		return row{}, v, false, fmt.Errorf("seed settings group %s: %w", s.Name, ValidationError{Fields: problems})
	}
	err = db.InTx(ctx, r.pool, func(tx pgx.Tx) error {
		cur, seeded, err = seedRow(ctx, tx, r.guild, s.Name, values)
		if err != nil || !seeded {
			return err
		}
		return insertAudit(ctx, tx, r.guild, s.Name, cur, ViaSeed)
	})
	if err != nil {
		return row{}, v, false, fmt.Errorf("seed settings group %s: %w", s.Name, err)
	}
	if seeded {
		r.log.InfoContext(ctx, "seeded settings group", slog.String("group", s.Name))
		return cur, v, true, nil
	}
	cur, ok, err := readRow(ctx, r.pool, r.guild, s.Name)
	if err != nil {
		return row{}, v, false, err
	}
	if !ok {
		return row{}, v, false, fmt.Errorf("seed settings group %s: row gone after a concurrent seed", s.Name)
	}
	return cur, v, false, nil
}

// differs lists the keys, in spec order, where seed's value isn't the stored one. Both sides
// are compared encoded, so equal values written differently ("60m", "1h0m0s", "1h") match; a key
// absent from the document stands for its default, and one that doesn't decode differs.
func differs[T core.Settings](s Spec[T], stored map[string]json.RawMessage, seed T) ([]string, error) {
	cur, _, problems := decode(s, stored)
	broken := make(map[string]bool, len(problems))
	for _, p := range problems {
		broken[p.Field] = true
	}
	have, err := encode(s, cur)
	if err != nil {
		return nil, err
	}
	want, err := encode(s, seed)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range s.Fields {
		key := f.Info().Key
		if broken[key] || !bytes.Equal(have[key], want[key]) {
			out = append(out, key)
		}
	}
	return out, nil
}
