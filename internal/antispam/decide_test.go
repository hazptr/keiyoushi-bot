package antispam

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func TestParseHoneypotAction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		in      string
		want    Action
		wantErr bool
	}{
		{"empty is the default", "", ActionBan, false},
		{"ban", "ban", ActionBan, false},
		{"upper case", "BAN", ActionBan, false},
		{"surrounding whitespace", "\tsoftban\n", ActionSoftban, false},
		{"mixed case", "SoftBan", ActionSoftban, false},
		{"kick is not an action", "kick", ActionNone, true},
		{"timeout is not a honeypot action", "timeout", ActionNone, true},
		{"inner space", "soft ban", ActionNone, true},
	}
	for _, c := range cases {
		got, err := ParseHoneypotAction(c.in)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s: ParseHoneypotAction(%q) = %q, %v; want %q, error %v", c.name, c.in, got, err, c.want, c.wantErr)
		}
	}
}

func TestAuthorExempt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		author Author
		want   bool
	}{
		{"member", Author{}, false},
		{"bot", Author{Bot: true}, true},
		{"system", Author{System: true}, true},
		{"staff", Author{Staff: true}, true},
		{"owner", Author{IsOwner: true}, true},
	}
	for _, c := range cases {
		if got := c.author.Exempt(); got != c.want {
			t.Errorf("%s: Exempt() = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIsStaff(t *testing.T) {
	t.Parallel()
	staffRoles := []snowflake.ID{100, 101}
	plain := discord.PermissionSendMessages | discord.PermissionAttachFiles | discord.PermissionViewChannel
	cases := []struct {
		name       string
		roles      []snowflake.ID
		staffRoles []snowflake.ID
		perms      discord.Permissions
		want       bool
	}{
		{"staff role", []snowflake.ID{5, 101}, staffRoles, 0, true},
		{"plain member", []snowflake.ID{5}, staffRoles, plain, false},
		{"no roles, no perms", nil, staffRoles, 0, false},
		{"no staff roles configured", []snowflake.ID{100}, nil, plain, false},
		{"administrator", nil, nil, discord.PermissionAdministrator, true},
		{"manage server", nil, nil, discord.PermissionManageGuild, true},
		{"ban members", nil, nil, discord.PermissionBanMembers, true},
		{"kick members", nil, nil, discord.PermissionKickMembers, true},
		{"moderate members", nil, nil, discord.PermissionModerateMembers, true},
		{"manage messages", nil, nil, discord.PermissionManageMessages, true},
		{"manage channels is not staff", nil, nil, discord.PermissionManageChannels, false},
		{"manage roles is not staff", nil, nil, discord.PermissionManageRoles, false},
	}
	for _, c := range cases {
		if got := IsStaff(c.roles, c.staffRoles, c.perms); got != c.want {
			t.Errorf("%s: IsStaff = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestHoneypotDecision(t *testing.T) {
	t.Parallel()
	const pot, other = snowflake.ID(10), snowflake.ID(11)
	cases := []struct {
		name    string
		pot     snowflake.ID
		channel snowflake.ID
		author  Author
		action  Action
		want    Action
	}{
		{"member in pot bans", pot, pot, Author{}, ActionBan, ActionBan},
		{"member in pot softbans", pot, pot, Author{}, ActionSoftban, ActionSoftban},
		{"other channel", pot, other, Author{}, ActionBan, ActionNone},
		{"no pot configured", 0, pot, Author{}, ActionBan, ActionNone},
		{"no pot, zero channel", 0, 0, Author{}, ActionBan, ActionNone},
		{"staff exempt", pot, pot, Author{Staff: true}, ActionBan, ActionNone},
		{"bot exempt", pot, pot, Author{Bot: true}, ActionBan, ActionNone},
		{"system exempt", pot, pot, Author{System: true}, ActionBan, ActionNone},
		{"owner exempt", pot, pot, Author{IsOwner: true}, ActionBan, ActionNone},
	}
	for _, c := range cases {
		if got := HoneypotDecision(c.pot, c.channel, c.author, c.action); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestNormalize(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"only whitespace", "   \n\t ", ""},
		{"case and runs of whitespace", "  Free   NITRO\n\nhere ", "free nitro here"},
		{"tabs and CRLF", "\tline one\r\nline two", "line one line two"},
		{"zero-width space", "free\u200bnitro", "freenitro"},
		{"zero-width joiner", "discord.gift/abc\u200d", "discord.gift/abc"},
		{"BOM and word joiner", "\ufefffree nitro\u2060", "free nitro"},
		{"right-to-left override", "\u202efree nitro", "free nitro"},
		{"only invisible characters", "\u200b\u200d", ""},
		{"full-width letters", "ＦＲＥＥ nitro", "free nitro"},
		{"no-break space", "free\u00a0nitro", "free nitro"},
		{"ideographic space", "free\u3000nitro", "free nitro"},
		{"fi ligature", "\ufb01ve", "five"},
		{"combining accent composes", "cafe\u0301", "café"},
		{"non-Latin case folding", "ÄÖÜ ΣΑΣ", "äöü σασ"},
		{"mathematical bold", "𝐟𝐫𝐞𝐞", "free"},
	}
	for _, c := range cases {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("%s: Normalize(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestAttachmentKey(t *testing.T) {
	t.Parallel()
	img := AttachmentInfo{Size: 1234, Width: 10, Height: 20, ContentType: "image/png", Filename: "a.png", Placeholder: "abc"}
	renamed := img
	renamed.Filename, renamed.ContentType = "b.jpg", "image/jpeg"
	resized := img
	resized.Width = 11
	file := AttachmentInfo{Size: 5, ContentType: "application/zip", Filename: "X.zip"}
	fileLower := file
	fileLower.Filename = "x.zip"
	fileOtherSize := file
	fileOtherSize.Size = 6

	if got := img.Key(); got != "img:1234:10x20:abc" {
		t.Errorf("image key = %q", got)
	}
	if got := file.Key(); got != "file:5:application/zip:x.zip" {
		t.Errorf("file key = %q", got)
	}
	same := []struct {
		name string
		a, b AttachmentInfo
	}{
		{"image key ignores file name and type", img, renamed},
		{"file key ignores file name case", file, fileLower},
	}
	for _, c := range same {
		if c.a.Key() != c.b.Key() {
			t.Errorf("%s: %q != %q", c.name, c.a.Key(), c.b.Key())
		}
	}
	differ := []struct {
		name string
		a, b AttachmentInfo
	}{
		{"image dimensions", img, resized},
		{"file size", file, fileOtherSize},
	}
	for _, c := range differ {
		if c.a.Key() == c.b.Key() {
			t.Errorf("%s: keys should differ, both %q", c.name, c.a.Key())
		}
	}
}

func TestMessageKeys(t *testing.T) {
	t.Parallel()
	img := AttachmentInfo{Size: 1234, Width: 10, Height: 20, Placeholder: "abc"}
	zip := AttachmentInfo{Size: 5, ContentType: "application/zip", Filename: "x.zip"}
	cases := []struct {
		name    string
		content string
		atts    []AttachmentInfo
		minLen  int
		want    []string
	}{
		{"text only", "Hello  there friend", nil, 10, []string{"text:hello there friend"}},
		{"short text ignored", "hi", nil, 10, nil},
		{"length counted after normalising", "  a  b  c  ", nil, 6, nil},
		{"exactly the minimum", "abcde", nil, 5, []string{"text:abcde"}},
		{"minimum counts runes, not bytes", "ééééé", nil, 5, []string{"text:ééééé"}},
		{"one rune short", "éééé", nil, 5, nil},
		{"empty text never a key", "", nil, 0, nil},
		{"whitespace text never a key", " \n ", nil, 0, nil},
		{"attachments always count", "", []AttachmentInfo{img}, 10, []string{img.Key()}},
		{"short caption, attachment kept", "hi", []AttachmentInfo{img}, 10, []string{img.Key()}},
		{
			"text first, then attachments", "spam spam spam",
			[]AttachmentInfo{img, zip},
			10,
			[]string{"text:spam spam spam", img.Key(), zip.Key()},
		},
		{"identical attachments once", "", []AttachmentInfo{img, img, zip, img}, 10, []string{img.Key(), zip.Key()}},
	}
	for _, c := range cases {
		if got := MessageKeys(c.content, c.atts, c.minLen); !slices.Equal(got, c.want) {
			t.Errorf("%s: MessageKeys = %q, want %q", c.name, got, c.want)
		}
	}
}

// t0 is the base time of detector test posts.
func t0() time.Time { return time.Unix(1_700_000_000, 0) }

func observe(d *Detector, user, ch, msg snowflake.ID, dt time.Duration, keys ...string) Verdict {
	return d.Observe(Post{UserID: user, ChannelID: ch, MessageID: msg, Keys: keys, At: t0().Add(dt)})
}

func TestDetectorTriggersOnThirdChannel(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	key := "text:free nitro"
	if v := observe(d, 1, 10, 1, 0, key); v.Triggered {
		t.Fatal("triggered on first copy")
	}
	if v := observe(d, 1, 10, 2, time.Second, key); v.Triggered {
		t.Fatal("same channel twice must not count as two channels")
	}
	if v := observe(d, 1, 11, 3, 2*time.Second, key); v.Triggered {
		t.Fatal("triggered on second channel")
	}
	v := observe(d, 1, 12, 4, 3*time.Second, key)
	if !v.Triggered {
		t.Fatal("did not trigger on third channel")
	}
	wantMsgs := []MessageRef{{10, 1}, {10, 2}, {11, 3}, {12, 4}}
	if v.Key != key || !slices.Equal(v.Channels, []snowflake.ID{10, 11, 12}) || !slices.Equal(v.Messages, wantMsgs) {
		t.Fatalf("verdict = %+v", v)
	}
	// History is cleared after a trigger.
	if v := observe(d, 1, 13, 5, 4*time.Second, key); v.Triggered {
		t.Fatal("re-triggered right after a trigger")
	}
}

func TestDetectorTriggerClearsOtherKeysToo(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 2, Window: time.Minute})
	observe(d, 1, 10, 1, 0, "text:other")
	observe(d, 1, 10, 2, time.Second, "text:spam")
	if v := observe(d, 1, 11, 3, 2*time.Second, "text:spam"); !v.Triggered {
		t.Fatal("spam should trigger")
	}
	if v := observe(d, 1, 11, 4, 3*time.Second, "text:other"); v.Triggered {
		t.Fatal("history of the other key should have been cleared by the trigger")
	}
}

func TestDetectorWindow(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	key := "text:spam spam spam"
	observe(d, 1, 10, 1, 0, key)
	observe(d, 1, 11, 2, 20*time.Second, key)
	if v := observe(d, 1, 12, 3, 31*time.Second, key); v.Triggered {
		t.Fatal("first copy is outside the window and must not count")
	}
	if v := observe(d, 1, 13, 4, 32*time.Second, key); !v.Triggered {
		t.Fatal("three channels within the window should trigger")
	}
}

func TestDetectorWindowBoundaryIsInclusive(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	key := "text:boundary case"
	observe(d, 1, 10, 1, 0, key)
	observe(d, 1, 11, 2, 10*time.Second, key)
	if v := observe(d, 1, 12, 3, 30*time.Second, key); !v.Triggered {
		t.Fatal("a copy exactly one window old still counts")
	}
}

func TestDetectorSeparatesUsersAndKeys(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	for i, ch := range []snowflake.ID{10, 11, 12} {
		if v := observe(d, snowflake.ID(i+1), ch, snowflake.ID(i), 0, "text:same"); v.Triggered {
			t.Fatal("different users must not add up")
		}
	}
	for i, ch := range []snowflake.ID{10, 11, 12} {
		if v := observe(d, 9, ch, snowflake.ID(100+i), 0, "text:different "+string(rune('a'+i))); v.Triggered {
			t.Fatal("different texts must not add up")
		}
	}
}

func TestDetectorAttachmentKey(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	img := AttachmentInfo{Size: 99, Width: 1, Height: 1, Placeholder: "p"}
	var v Verdict
	for i, text := range []string{"look at this one", "hey everyone check", "omg wow amazing"} {
		v = observe(d, 1, snowflake.ID(10+i), snowflake.ID(i), time.Duration(i)*time.Second,
			MessageKeys(text, []AttachmentInfo{img}, 10)...)
	}
	if !v.Triggered || v.Key != img.Key() {
		t.Fatalf("same image with different captions should trigger: %+v", v)
	}
}

func TestDetectorOutOfOrder(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	key := "text:x y z w v u"
	observe(d, 1, 10, 2, 2*time.Second, key)
	observe(d, 1, 11, 1, 0, key)
	if v := observe(d, 1, 12, 3, time.Second, key); !v.Triggered {
		t.Fatal("out-of-order events within the window should trigger")
	}
}

func TestDetectorConfigEdges(t *testing.T) {
	t.Parallel()
	t.Run("one channel triggers on the first post", func(t *testing.T) {
		t.Parallel()
		d := NewDetector(DupConfig{Channels: 1, Window: time.Minute})
		if v := observe(d, 1, 10, 1, 0, "text:k"); !v.Triggered {
			t.Fatal("want trigger")
		}
	})
	t.Run("zero channels never triggers", func(t *testing.T) {
		t.Parallel()
		d := NewDetector(DupConfig{Channels: 0, Window: time.Minute})
		if v := observe(d, 1, 10, 1, 0, "text:k"); v.Triggered {
			t.Fatal("want no trigger")
		}
		if len(d.recent) != 0 {
			t.Fatal("a disabled detector should keep nothing")
		}
	})
	t.Run("posts without keys are not recorded", func(t *testing.T) {
		t.Parallel()
		d := NewDetector(DupConfig{Channels: 2, Window: time.Minute})
		if v := observe(d, 1, 10, 1, 0); v.Triggered {
			t.Fatal("want no trigger")
		}
		if len(d.recent) != 0 {
			t.Fatal("keyless post was recorded")
		}
	})
}

func TestDetectorSweepsIdleUsers(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	observe(d, 1, 10, 1, 0, "text:a")
	observe(d, 2, 10, 2, time.Minute, "text:b")
	if _, ok := d.recent[1]; ok {
		t.Fatal("idle user's history should be swept")
	}
	if _, ok := d.recent[2]; !ok {
		t.Fatal("active user's history should be kept")
	}
}

func TestDetectorConcurrentUse(t *testing.T) {
	t.Parallel()
	d := NewDetector(DupConfig{Channels: 3, Window: time.Minute})
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		triggers int
	)
	for u := range 8 {
		for ch := range 3 {
			wg.Go(func() {
				v := observe(d, snowflake.ID(u+1), snowflake.ID(10+ch), snowflake.ID(u*10+ch), time.Duration(ch)*time.Millisecond, "text:same spam")
				if v.Triggered {
					mu.Lock()
					triggers++
					mu.Unlock()
				}
			})
		}
	}
	wg.Wait()
	if triggers != 8 {
		t.Fatalf("got %d triggers, want one per user (8)", triggers)
	}
}
