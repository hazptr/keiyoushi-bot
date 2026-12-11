package antispam

import (
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// TestRecentForgets: entries are dropped once expired, so memory stays bounded by the users
// acted on within recentFor.
func TestRecentForgets(t *testing.T) {
	t.Parallel()
	r := newRecent()
	d := NewDetector(DupConfig{Channels: 2, Window: time.Minute})
	reason := func(Verdict) string { return "r" }
	at := t0()
	for i := range 100 {
		u := snowflake.ID(1000 + i)
		if !r.claimHoneypot(u, at) {
			t.Fatalf("first claim of %d refused", u)
		}
		r.observe(d, Post{UserID: u + 500, ChannelID: 1, MessageID: 1, Keys: []string{"k"}, At: at}, at, reason)
		if v, _, _ := r.observe(d, Post{UserID: u + 500, ChannelID: 2, MessageID: 2, Keys: []string{"k"}, At: at}, at, reason); !v.Triggered {
			t.Fatalf("run of %d didn't trigger", u+500)
		}
	}
	if n := len(r.users); n != 200 {
		t.Fatalf("entries = %d, want 200", n)
	}
	if r.claimHoneypot(1000, at.Add(recentFor-time.Second)) {
		t.Error("claim within recentFor allowed")
	}

	later := at.Add(recentFor + time.Second)
	if !r.claimHoneypot(1, later) {
		t.Error("claim of a new user refused")
	}
	if n := len(r.users); n != 1 {
		t.Errorf("entries after expiry = %d, want 1", n)
	}
}
