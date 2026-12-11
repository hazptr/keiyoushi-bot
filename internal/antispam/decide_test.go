package antispam

import (
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func TestHoneypotDecision(t *testing.T) {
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

func TestParseHoneypotAction(t *testing.T) {
	for in, want := range map[string]Action{"": ActionBan, "ban": ActionBan, " SoftBan ": ActionSoftban} {
		got, err := ParseHoneypotAction(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	if _, err := ParseHoneypotAction("kick"); err == nil {
		t.Error("kick: want error")
	}
}

func TestIsStaff(t *testing.T) {
	staff := []snowflake.ID{100, 101}
	if !IsStaff([]snowflake.ID{5, 101}, staff, 0) {
		t.Error("staff role not recognised")
	}
	if IsStaff([]snowflake.ID{5}, staff, discord.PermissionSendMessages|discord.PermissionAttachFiles) {
		t.Error("plain member counted as staff")
	}
	if !IsStaff(nil, nil, discord.PermissionManageMessages) {
		t.Error("manage messages should count as staff")
	}
	if !IsStaff(nil, nil, discord.PermissionAdministrator) {
		t.Error("administrator should count as staff")
	}
}

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"  Free   NITRO\n\nhere ": "free nitro here",
		"free​nitro":              "freenitro",
		"ＦＲＥＥ nitro":              "free nitro",
		"discord.gift/abc‍":       "discord.gift/abc",
		"\tline one\r\nline two":  "line one line two",
		"":                        "",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMessageKeys(t *testing.T) {
	img := AttachmentInfo{Size: 1234, Width: 10, Height: 20, ContentType: "image/png", Filename: "a.png", Placeholder: "abc"}
	keys := MessageKeys("Hello  there friend", []AttachmentInfo{img, img}, 10)
	if len(keys) != 2 || keys[0] != "text:hello there friend" || keys[1] != img.Key() {
		t.Fatalf("keys = %q", keys)
	}
	if keys := MessageKeys("hi", nil, 10); len(keys) != 0 {
		t.Errorf("short text should not be a key: %q", keys)
	}
	renamed := img
	renamed.Filename = "b.png"
	if renamed.Key() != img.Key() {
		t.Error("image key should ignore the file name")
	}
	file := AttachmentInfo{Size: 5, ContentType: "application/zip", Filename: "X.zip"}
	if file.Key() != "file:5:application/zip:x.zip" {
		t.Errorf("file key = %q", file.Key())
	}
}

func TestDetectorTriggersOnThirdChannel(t *testing.T) {
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	t0 := time.Unix(1_700_000_000, 0)
	keys := []string{"text:free nitro"}
	post := func(ch, msg snowflake.ID, dt time.Duration) Verdict {
		return d.Observe(Post{UserID: 1, ChannelID: ch, MessageID: msg, Keys: keys, At: t0.Add(dt)})
	}
	if v := post(10, 1, 0); v.Triggered {
		t.Fatal("triggered on first copy")
	}
	if v := post(10, 2, time.Second); v.Triggered {
		t.Fatal("same channel twice must not count as two channels")
	}
	if v := post(11, 3, 2*time.Second); v.Triggered {
		t.Fatal("triggered on second channel")
	}
	v := post(12, 4, 3*time.Second)
	if !v.Triggered {
		t.Fatal("did not trigger on third channel")
	}
	if len(v.Channels) != 3 || len(v.Messages) != 4 || v.Key != keys[0] {
		t.Fatalf("verdict = %+v", v)
	}
	// History is cleared after a trigger.
	if v := post(13, 5, 4*time.Second); v.Triggered {
		t.Fatal("re-triggered right after a trigger")
	}
}

func TestDetectorWindow(t *testing.T) {
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	t0 := time.Unix(1_700_000_000, 0)
	keys := []string{"text:spam spam spam"}
	d.Observe(Post{UserID: 1, ChannelID: 10, MessageID: 1, Keys: keys, At: t0})
	d.Observe(Post{UserID: 1, ChannelID: 11, MessageID: 2, Keys: keys, At: t0.Add(20 * time.Second)})
	if v := d.Observe(Post{UserID: 1, ChannelID: 12, MessageID: 3, Keys: keys, At: t0.Add(31 * time.Second)}); v.Triggered {
		t.Fatal("first copy is outside the window and must not count")
	}
	if v := d.Observe(Post{UserID: 1, ChannelID: 13, MessageID: 4, Keys: keys, At: t0.Add(32 * time.Second)}); !v.Triggered {
		t.Fatal("three channels within the window should trigger")
	}
}

func TestDetectorSeparatesUsersAndKeys(t *testing.T) {
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	t0 := time.Unix(1_700_000_000, 0)
	for i, ch := range []snowflake.ID{10, 11, 12} {
		if v := d.Observe(Post{UserID: snowflake.ID(i + 1), ChannelID: ch, MessageID: snowflake.ID(i), Keys: []string{"text:same"}, At: t0}); v.Triggered {
			t.Fatal("different users must not add up")
		}
	}
	for i, ch := range []snowflake.ID{10, 11, 12} {
		key := []string{"text:different " + string(rune('a'+i))}
		if v := d.Observe(Post{UserID: 9, ChannelID: ch, MessageID: snowflake.ID(100 + i), Keys: key, At: t0}); v.Triggered {
			t.Fatal("different texts must not add up")
		}
	}
}

func TestDetectorAttachmentKey(t *testing.T) {
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	t0 := time.Unix(1_700_000_000, 0)
	img := AttachmentInfo{Size: 99, Width: 1, Height: 1, Placeholder: "p"}
	var v Verdict
	for i, text := range []string{"look at this one", "hey everyone check", "omg wow amazing"} {
		keys := MessageKeys(text, []AttachmentInfo{img}, 10)
		v = d.Observe(Post{UserID: 1, ChannelID: snowflake.ID(10 + i), MessageID: snowflake.ID(i), Keys: keys, At: t0.Add(time.Duration(i) * time.Second)})
	}
	if !v.Triggered || v.Key != img.Key() {
		t.Fatalf("same image with different captions should trigger: %+v", v)
	}
}

func TestDetectorOutOfOrder(t *testing.T) {
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	t0 := time.Unix(1_700_000_000, 0)
	keys := []string{"text:x y z w v u"}
	d.Observe(Post{UserID: 1, ChannelID: 10, MessageID: 2, Keys: keys, At: t0.Add(2 * time.Second)})
	d.Observe(Post{UserID: 1, ChannelID: 11, MessageID: 1, Keys: keys, At: t0})
	if v := d.Observe(Post{UserID: 1, ChannelID: 12, MessageID: 3, Keys: keys, At: t0.Add(time.Second)}); !v.Triggered {
		t.Fatal("out-of-order events within the window should trigger")
	}
}

func TestDetectorSweepsIdleUsers(t *testing.T) {
	d := NewDetector(DupConfig{Channels: 3, Window: 30 * time.Second})
	t0 := time.Unix(1_700_000_000, 0)
	d.Observe(Post{UserID: 1, ChannelID: 10, MessageID: 1, Keys: []string{"text:a"}, At: t0})
	d.Observe(Post{UserID: 2, ChannelID: 10, MessageID: 2, Keys: []string{"text:b"}, At: t0.Add(time.Minute)})
	if _, ok := d.recent[1]; ok {
		t.Fatal("idle user's history should be swept")
	}
}
