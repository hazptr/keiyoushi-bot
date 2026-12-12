package settings

import (
	"sync/atomic"

	"github.com/hazptr/kei-kun/internal/core"
)

// Live is a group's current value; *Live[T] implements core.Source[T]. Only the registry builds
// one (the zero value has no snapshot and is unusable) and installs values, after decoding,
// Validate and the commit. Each install is a value decoded fresh, so a snapshot shares nothing
// with the next one. Snapshots are read-only: a reader never writes to one, its slices included.
type Live[T core.Settings] struct {
	v atomic.Pointer[T]
}

var _ core.Source[core.Shared] = (*Live[core.Shared])(nil)

func newLive[T core.Settings](v T) *Live[T] {
	l := &Live[T]{}
	l.install(v)
	return l
}

// Current returns the installed snapshot.
func (l *Live[T]) Current() T { return *l.v.Load() }

// install makes v the snapshot Current returns. Callers order installs (the group's mutex in
// the registry), so the last install is the last commit.
func (l *Live[T]) install(v T) { l.v.Store(&v) }
