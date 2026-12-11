package host

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// Shutdown stops the host within ctx's deadline:
//
//  1. it stops intake (OnEvent ignores what comes after) and cancels the jobs' context;
//  2. it waits for the shards to empty their queues, and for interactions and jobs to return;
//  3. if ctx ends first, it cancels the module contexts, discards what is still queued (counted
//     and logged per module) and returns an error naming the calls still running. With nothing
//     running or queued (ctx ended before the host had anything to drain) it waits instead.
//
// Module contexts are cancelled when Shutdown returns either way, and drops not yet warned
// about are logged.
func (h *Host) Shutdown(ctx context.Context) error {
	h.mu.Lock()
	if !h.started || h.stopping {
		h.stopping = true
		h.mu.Unlock()
		return nil
	}
	h.stopping = true
	for _, m := range h.mods {
		m.shards.close()
	}
	if h.chain != nil {
		h.chain.shards.close()
	}
	h.mu.Unlock()
	h.cancelJobs()

	// Ends when the last call returns; after a missed deadline that is once the stuck calls
	// see their cancelled context.
	done := make(chan struct{})
	go func() {
		h.jobs.Wait()
		h.workers.Wait()
		h.interactions.Wait()
		close(done)
	}()
	defer h.flushAllDrops()
	select {
	case <-done:
		h.cancelBase()
		return nil
	case <-ctx.Done():
	}
	if h.idle() {
		<-done
		h.cancelBase()
		return nil
	}

	h.discardQueued(ctx)
	running := h.running.names()
	if len(running) == 0 {
		running = []string{"none"}
	}
	return fmt.Errorf("shutdown: %w; still running: %s", ctx.Err(), strings.Join(running, ", "))
}

// discardQueued stops the shards running what is still queued and logs what each owner lost.
// Shards that come free discard too, so each log counts the change of the owner's counter.
func (h *Host) discardQueued(ctx context.Context) {
	type owner struct {
		s      *shards
		c      *counters
		log    *slog.Logger
		before int64
	}
	var owners []owner
	for _, m := range h.mods {
		owners = append(owners, owner{s: m.shards, c: &m.c, log: m.log})
	}
	if h.chain != nil {
		owners = append(owners, owner{s: h.chain.shards, c: &h.chain.c, log: h.chain.log})
	}
	for i := range owners {
		owners[i].before = owners[i].c.discarded.Load()
	}
	h.discarding.Store(true)
	h.cancelBase()
	for _, o := range owners {
		o.s.discard()
		if n := o.c.discarded.Load() - o.before; n > 0 {
			o.log.WarnContext(ctx, "shutdown discarded queued events", slog.Int64("discarded", n))
		}
	}
}

// idle reports whether nothing is queued, running or left in a job. Intake has stopped and
// the queues are closed, so once they are empty the active count only falls: checking the
// queues first makes the answer exact.
func (h *Host) idle() bool {
	for _, m := range h.mods {
		if m.shards.queued() > 0 {
			return false
		}
	}
	if h.chain != nil && h.chain.shards.queued() > 0 {
		return false
	}
	return h.active.Load() == 0 && len(h.running.names()) == 0
}

func (h *Host) flushAllDrops() {
	now := h.now()
	for _, m := range h.mods {
		flushDrops(&m.c, m.log, now, true)
	}
	if h.chain != nil {
		flushDrops(&h.chain.c, h.chain.log, now, true)
	}
}
