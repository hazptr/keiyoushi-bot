package host

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/hazptr/kei-kun/internal/core"
)

// Health returns a row per module, in registration order, then the chain's row (with a
// chain) and the router's. A row holds the module's own report (OK for a module that isn't a
// Reporter, which gets 2 s to answer) and what the host measured. A module that dropped events
// in the last minute is at least Degraded; a call running for 10 s or more is shown as a field.
func (h *Host) Health(ctx context.Context) []core.ModuleHealth {
	now := h.now()
	long := h.running.long(now)
	out := make([]core.ModuleHealth, 0, len(h.mods)+2)
	for _, m := range h.mods {
		flushDrops(&m.c, m.log, now, false)
		mh := core.ModuleHealth{Module: m.name, Host: m.c.stats(m.shards.queued())}
		if r, ok := m.mod.(core.Reporter); ok {
			mh.Health = h.report(ctx, m, r)
		}
		if c, ok := long[m.name]; ok {
			mh.Health.Fields = append(mh.Health.Fields, core.Field{
				Name:  "Running",
				Value: fmt.Sprintf("%s for %d s", c.what, int64(now.Sub(c.since).Seconds())),
			})
		}
		if m.c.dropping(now) {
			degrade(&mh.Health)
		}
		out = append(out, mh)
	}
	if h.chain != nil {
		flushDrops(&h.chain.c, h.chain.log, now, false)
		mh := core.ModuleHealth{Module: chainName, Host: h.chain.c.stats(h.chain.shards.queued())}
		if h.chain.c.dropping(now) {
			degrade(&mh.Health)
		}
		out = append(out, mh)
	}
	out = append(out, core.ModuleHealth{Module: routerName, Health: core.Health{Fields: []core.Field{
		{Name: "Not found", Value: strconv.FormatInt(h.notFound.Load(), 10)},
	}}})
	return out
}

// report calls the module's Health under recover with a short timeout: a panicking report
// is Down, not a crash.
func (h *Host) report(ctx context.Context, m *module, r core.Reporter) (hl core.Health) {
	ctx, cancel := h.withTimeout(ctx, reportTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			m.log.ErrorContext(ctx, "health report panicked", slog.Any("panic", p))
			hl = core.Health{State: core.StateDown, Detail: "health report panicked"}
		}
	}()
	return r.Health(ctx)
}

func degrade(hl *core.Health) {
	hl.State = max(hl.State, core.StateDegraded)
	if hl.Detail == "" {
		hl.Detail = "queue full, dropping events"
	}
}
