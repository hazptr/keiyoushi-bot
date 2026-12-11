package antispam

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"golang.org/x/text/unicode/norm"
)

// Action is what anti-spam does to a member.
type Action string

// Actions anti-spam can take; ActionNone means it takes none.
const (
	ActionNone    Action = ""
	ActionBan     Action = "ban"
	ActionSoftban Action = "softban"
	ActionTimeout Action = "timeout"
)

// ParseHoneypotAction validates the HONEYPOT_ACTION setting.
func ParseHoneypotAction(s string) (Action, error) {
	switch Action(strings.ToLower(strings.TrimSpace(s))) {
	case "", ActionBan:
		return ActionBan, nil
	case ActionSoftban:
		return ActionSoftban, nil
	default:
		return ActionNone, fmt.Errorf("honeypot action %q: want ban or softban", s)
	}
}

// Author describes who sent a message, as far as anti-spam cares.
type Author struct {
	Bot     bool // bot account or webhook
	System  bool // Discord system message
	Staff   bool
	IsOwner bool
}

// Exempt reports whether anti-spam must never act on this author.
func (a Author) Exempt() bool { return a.Bot || a.System || a.Staff || a.IsOwner }

// StaffPermissions are the permissions that make a member staff without a staff role.
const StaffPermissions = discord.PermissionAdministrator |
	discord.PermissionManageGuild |
	discord.PermissionBanMembers |
	discord.PermissionKickMembers |
	discord.PermissionModerateMembers |
	discord.PermissionManageMessages

// IsStaff reports whether a member with these roles and guild permissions counts as staff.
func IsStaff(memberRoles, staffRoles []snowflake.ID, perms discord.Permissions) bool {
	if perms.Has(discord.PermissionAdministrator) || perms&StaffPermissions != 0 {
		return true
	}
	for _, r := range memberRoles {
		if slices.Contains(staffRoles, r) {
			return true
		}
	}
	return false
}

// HoneypotDecision returns the action for a message in channelID, or ActionNone.
func HoneypotDecision(honeypotChannel, channelID snowflake.ID, author Author, action Action) Action {
	if honeypotChannel == 0 || channelID != honeypotChannel || author.Exempt() {
		return ActionNone
	}
	return action
}

// Normalize folds text so trivially varied copies compare equal: NFKC, lower case, no
// invisible format characters, whitespace collapsed.
func Normalize(s string) string {
	s = norm.NFKC.String(s)
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Cf, r): // zero-width joiners, directional marks, ...
			continue
		case unicode.IsSpace(r):
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// AttachmentInfo is what identifies an uploaded file without downloading it.
type AttachmentInfo struct {
	Size        int
	Width       int
	Height      int
	ContentType string
	Filename    string
	// Placeholder is Discord's thumbhash of an image; identical uploads share it.
	Placeholder string
}

// Key returns a fingerprint shared by byte-identical uploads.
func (a AttachmentInfo) Key() string {
	if a.Placeholder != "" {
		return fmt.Sprintf("img:%d:%dx%d:%s", a.Size, a.Width, a.Height, a.Placeholder)
	}
	return fmt.Sprintf("file:%d:%s:%s", a.Size, a.ContentType, strings.ToLower(a.Filename))
}

// MessageKeys returns the duplicate-detection keys of a message: its normalised text (when at
// least minTextLen runes long) and one key per attachment.
func MessageKeys(content string, attachments []AttachmentInfo, minTextLen int) []string {
	var keys []string
	if t := Normalize(content); t != "" && len([]rune(t)) >= minTextLen {
		keys = append(keys, "text:"+t)
	}
	for _, a := range attachments {
		k := a.Key()
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// DupConfig tunes the cross-channel duplicate detector.
type DupConfig struct {
	Channels int           // distinct channels needed to trigger
	Window   time.Duration // how far back copies count
}

// Post is one observed message.
type Post struct {
	UserID    snowflake.ID
	ChannelID snowflake.ID
	MessageID snowflake.ID
	Keys      []string
	At        time.Time
}

// MessageRef points at a message to delete.
type MessageRef struct {
	ChannelID snowflake.ID
	MessageID snowflake.ID
}

// Verdict is the detector's answer for one post.
type Verdict struct {
	Triggered bool
	Key       string
	Channels  []snowflake.ID
	Messages  []MessageRef
}

// Detector finds the same content posted by one user in several channels within a window.
// It is safe for concurrent use; time comes from the posts, so tests are deterministic.
type Detector struct {
	cfg       DupConfig
	mu        sync.Mutex
	recent    map[snowflake.ID][]Post
	lastSweep time.Time
}

// NewDetector returns a Detector.
func NewDetector(cfg DupConfig) *Detector {
	return &Detector{cfg: cfg, recent: map[snowflake.ID][]Post{}}
}

// Observe records p and reports whether it completes a duplicate run. On a trigger the user's
// history is cleared so the same run doesn't trigger again.
func (d *Detector) Observe(p Post) Verdict {
	if len(p.Keys) == 0 || d.cfg.Channels < 1 {
		return Verdict{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	cutoff := p.At.Add(-d.cfg.Window)
	if p.At.Sub(d.lastSweep) > d.cfg.Window {
		d.sweep(cutoff)
		d.lastSweep = p.At
	}

	posts := append(prune(d.recent[p.UserID], cutoff), p)
	d.recent[p.UserID] = posts

	for _, key := range p.Keys {
		if channels, msgs := copiesOf(posts, key); len(channels) >= d.cfg.Channels {
			delete(d.recent, p.UserID)
			return Verdict{Triggered: true, Key: key, Channels: channels, Messages: msgs}
		}
	}
	return Verdict{}
}

// sweep drops every user's posts older than cutoff, and users left with none.
func (d *Detector) sweep(cutoff time.Time) {
	for uid, posts := range d.recent {
		if posts = prune(posts, cutoff); len(posts) == 0 {
			delete(d.recent, uid)
		} else {
			d.recent[uid] = posts
		}
	}
}

// copiesOf returns the distinct channels and messages among posts that carry key, in order.
func copiesOf(posts []Post, key string) ([]snowflake.ID, []MessageRef) {
	var (
		channels []snowflake.ID
		msgs     []MessageRef
	)
	for i := range posts {
		q := &posts[i]
		if !slices.Contains(q.Keys, key) {
			continue
		}
		if !slices.Contains(channels, q.ChannelID) {
			channels = append(channels, q.ChannelID)
		}
		ref := MessageRef{ChannelID: q.ChannelID, MessageID: q.MessageID}
		if !slices.Contains(msgs, ref) {
			msgs = append(msgs, ref)
		}
	}
	return channels, msgs
}

// prune drops posts older than cutoff. Events may arrive slightly out of order, so it filters
// rather than cutting a prefix.
func prune(posts []Post, cutoff time.Time) []Post {
	out := posts[:0:0]
	for _, q := range posts {
		if !q.At.Before(cutoff) {
			out = append(out, q)
		}
	}
	return out
}
