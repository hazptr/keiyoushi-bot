package discordfmt

import (
	"strings"
	"testing"
	"time"
)

func runes(s string) int { return len([]rune(s)) }

func TestTruncate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"empty", "", 5, ""},
		{"shorter", "héllo", 10, "héllo"},
		{"exactly n runes", "héllo", 5, "héllo"},
		{"cut, counting runes", "héllo world", 5, "héll…"},
		{"only the mark fits", "héllo", 1, "…"},
		{"wide characters", "日本語のテキスト", 4, "日本語…"},
		{"zero", "héllo", 0, ""},
		{"negative", "héllo", -3, ""},
		{"zero, empty", "", 0, ""},
		{"user mention not cut", "hi <@1215000000000000020> there", 10, "hi …"},
		{"nickname mention not cut", "hi <@!1215000000000000020>", 6, "hi …"},
		{"role mention not cut", "<@&1215000000000000061> <@&1215000000000000062>", 30, "<@&1215000000000000061> …"},
		{"channel mention not cut", "in <#1215000000000000041>!", 12, "in …"},
		{"timestamp not cut", "at <t:1750000000:R> ok", 10, "at …"},
		{"emoji not cut", "x <:kei:1215000000000000099> y", 8, "x …"},
		{"cut right after a mention", "<@42> <@43>", 6, "<@42>…"},
		{"cut at the mention's start", "ab <@42>", 4, "ab …"},
		{"a lone < is text", "a < b and more", 6, "a < b…"},
	}
	for _, c := range cases {
		got := Truncate(c.in, c.n)
		if got != c.want {
			t.Errorf("%s: Truncate(%q, %d) = %q, want %q", c.name, c.in, c.n, got, c.want)
		}
		if runes(got) > max(c.n, 0) {
			t.Errorf("%s: Truncate(%q, %d) is %d runes", c.name, c.in, c.n, runes(got))
		}
	}
}

func TestQuote(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		in    string
		limit int
		want  string
	}{
		{"empty", "", 100, "*(no text)*"},
		{"plain", "hi", 100, "```\nhi\n```"},
		{"inner fence broken", "a```b", 100, "```\na`\u200b``b\n```"},
		{"run of four", "a````b", 100, "```\na`\u200b`\u200b``b\n```"},
		{"run of six", "``````", 100, "```\n`\u200b`\u200b``\u200b``\n```"},
		{"limit below the fences", "hello", 3, "```\n\n```"},
		{"fits exactly", strings.Repeat("x", 12), 20, "```\n" + strings.Repeat("x", 12) + "\n```"},
		{"one over", strings.Repeat("x", 13), 20, "```\n" + strings.Repeat("x", 11) + "…\n```"},
	}
	for _, c := range cases {
		if got := Quote(c.in, c.limit); got != c.want {
			t.Errorf("%s: Quote = %q, want %q", c.name, got, c.want)
		}
	}
	for _, limit := range []int{9, 100, 1024, 4096 - 200} {
		if n := runes(Quote(strings.Repeat("y", 5000), limit)); n > limit {
			t.Errorf("Quote at limit %d is %d runes", limit, n)
		}
	}
}

func TestEscape(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in, want string }{
		{"plain", "plain", "plain"},
		{"underscore", "a_b", `a\_b`},
		{"bold and underline", "*bold* __u__", `\*bold\* \_\_u\_\_`},
		{"strike and spoiler", "~~s~~ ||spoiler||", `\~\~s\~\~ \|\|spoiler\|\|`},
		{"code", "`code`", "\\`code\\`"},
		{"quote", "> quote", `\> quote`},
		{"masked link", "[x](https://example.com)", `\[x\](https://example.com)`},
		{"backslash before a marker", `\*bold*`, `\\\*bold\*`},
		{"heading", "# big", `\# big`},
		{"subtext", "-# small", `\-# small`},
		{"list", "- item", `\- item`},
		{"numbered list", "12. item", `12\. item`},
		{"markers after a newline, indented", "a\n  # b\n-c\n3.d", "a\n  \\# b\n\\-c\n3\\.d"},
		{"markers mid-line stay", "a # b - c 1. d", "a # b - c 1. d"},
	}
	for _, c := range cases {
		if got := Escape(c.in); got != c.want {
			t.Errorf("%s: Escape(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestUserLine(t *testing.T) {
	t.Parallel()
	if got := UserLine(42, ""); got != "<@42> (`42`)" {
		t.Errorf("no name: %q", got)
	}
	if got := UserLine(42, "a_b"); got != "<@42> a\\_b (`42`)" {
		t.Errorf("escaped name: %q", got)
	}
}

func TestTimestamps(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_750_000_000, 0)
	if got := Relative(at); got != "<t:1750000000:R>" {
		t.Errorf("Relative = %q", got)
	}
	if got := Full(at); got != "<t:1750000000:f>" {
		t.Errorf("Full = %q", got)
	}
}
