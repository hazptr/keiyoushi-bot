package antispam

import (
	"slices"
	"sync"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// recentFor is how long anti-spam remembers acting on a user. Messages already sent when the
// action landed (the rest of a burst, copies still on their way) arrive well within it and get
// no second ban, timeout, case or alert.
const recentFor = 10 * time.Minute

// recent remembers whom anti-spam acted on lately: honeypot actions, and duplicate runs with
// the key that triggered them. It is safe for concurrent use: a user's messages are ordered by
// the chain, but an app's message attributed to them runs on the app's key. Time is a parameter.
type recent struct {
	mu        sync.Mutex
	users     map[snowflake.ID]*recentUser
	lastSweep time.Time
}

type recentUser struct {
	honeypotUntil time.Time
	run           dupRun // zero when no run is remembered
}

// dupRun is a duplicate run anti-spam acted on: later copies carrying its key are deleted
// with its reason.
type dupRun struct {
	until  time.Time
	key    string
	reason string
}

func newRecent() *recent { return &recent{users: map[snowflake.ID]*recentUser{}} }

// entry returns id's entry, adding an empty one if create is set (nil otherwise), after
// dropping expired entries now and then. r.mu must be held.
func (r *recent) entry(id snowflake.ID, now time.Time, create bool) *recentUser {
	if now.Sub(r.lastSweep) > recentFor {
		for uid, u := range r.users {
			if !now.Before(u.honeypotUntil) && !now.Before(u.run.until) {
				delete(r.users, uid)
			}
		}
		r.lastSweep = now
	}
	u := r.users[id]
	if u == nil && create {
		u = &recentUser{}
		r.users[id] = u
	}
	return u
}

// claimHoneypot reports whether a honeypot action on user may go ahead at now: true unless one
// was claimed less than recentFor ago. A claim marks the user for recentFor, whatever the action's outcome.
func (r *recent) claimHoneypot(user snowflake.ID, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := r.entry(user, now, true)
	if now.Before(u.honeypotUntil) {
		return false
	}
	u.honeypotUntil = now.Add(recentFor)
	return true
}

// observe feeds p to d unless it is a late copy: a post carrying the key of a run its user
// triggered less than recentFor ago, which it returns instead. A run p triggers is remembered,
// with reason. Check and record are one step, so two copies can't both start a new run.
func (r *recent) observe(d *Detector, p Post, now time.Time, reason func(Verdict) string) (Verdict, dupRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if u := r.entry(p.UserID, now, false); u != nil && now.Before(u.run.until) && slices.Contains(p.Keys, u.run.key) {
		return Verdict{}, u.run, true
	}
	v := d.Observe(p)
	if v.Triggered {
		r.entry(p.UserID, now, true).run = dupRun{until: now.Add(recentFor), key: v.Key, reason: reason(v)}
	}
	return v, dupRun{}, false
}
