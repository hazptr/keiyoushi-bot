package settings

import (
	"sync"
	"testing"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

// pair is installed with A == B and IDs == [A], so a torn read shows.
type pair struct {
	A, B int
	IDs  []snowflake.ID
}

func (pair) Validate() error { return nil }

func newPair(n int) pair { return pair{A: n, B: n, IDs: []snowflake.ID{snowflake.ID(n)}} }

func TestLiveInstallOrder(t *testing.T) {
	t.Parallel()
	l := newLive(newPair(1))
	var src core.Source[pair] = l
	if got := src.Current().A; got != 1 {
		t.Fatalf("Current = %d, want 1", got)
	}
	for n := 2; n <= 5; n++ {
		l.install(newPair(n))
		if got := src.Current().A; got != n {
			t.Fatalf("after installing %d, Current = %d", n, got)
		}
	}
}

// TestLiveSnapshotsAreSeparate: a snapshot already read doesn't change with the next install.
func TestLiveSnapshotsAreSeparate(t *testing.T) {
	t.Parallel()
	l := newLive(newPair(1))
	old := l.Current()
	l.install(newPair(2))
	if old.A != 1 || old.IDs[0] != 1 || l.Current().A != 2 {
		t.Errorf("old %+v, current %+v", old, l.Current())
	}
}

// TestLiveConcurrent reads while one writer installs increasing values (run with -race): every
// reader sees whole values, never one older than a value it has already seen.
func TestLiveConcurrent(t *testing.T) {
	t.Parallel()
	const installs, readers = 2000, 8
	l := newLive(newPair(0))
	var wg sync.WaitGroup
	errs := make(chan string, readers)
	for range readers {
		wg.Go(func() {
			last := 0
			for range installs {
				v := l.Current()
				if v.A != v.B || len(v.IDs) != 1 || int(v.IDs[0]) != v.A {
					errs <- "torn value"
					return
				}
				if v.A < last {
					errs <- "went back"
					return
				}
				last = v.A
			}
		})
	}
	wg.Go(func() {
		for n := 1; n <= installs; n++ {
			l.install(newPair(n))
		}
	})
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if got := l.Current().A; got != installs {
		t.Errorf("final = %d, want the last install", got)
	}
}
