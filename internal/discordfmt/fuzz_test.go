package discordfmt

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// fence closes (or opens) a code block anywhere in Discord's markdown.
const fence = "```"

func FuzzQuote(f *testing.F) {
	for _, s := range []string{"", "a```b", "````", "``````", "`\u200b``", "x`", "<@123>", "[a](b)"} {
		f.Add(s, 100)
	}
	f.Fuzz(func(t *testing.T, s string, limit int) {
		limit = 9 + abs(limit)%5000
		got := Quote(s, limit)
		if s == "" {
			if got != "*(no text)*" {
				t.Fatalf("Quote(%q) = %q", s, got)
			}
			return
		}
		body, ok := strings.CutPrefix(got, fence+"\n")
		if !ok {
			t.Fatalf("Quote(%q) = %q: no opening fence", s, got)
		}
		body, ok = strings.CutSuffix(body, "\n"+fence)
		if !ok {
			t.Fatalf("Quote(%q) = %q: no closing fence", s, got)
		}
		if strings.Contains(body, fence) {
			t.Fatalf("Quote(%q) = %q: the text closes the code block", s, got)
		}
		if utf8.ValidString(s) && utf8.RuneCountInString(got) > limit {
			t.Fatalf("Quote(%q, %d) is %d runes", s, limit, utf8.RuneCountInString(got))
		}
	})
}

// markdown is every character Escape must neutralise anywhere: each one, unescaped, starts
// formatting or (for "[") a masked link.
const markdown = "\\*_~`|>[]"

// escapable is what may follow an escaping backslash: markdown and the line-start markers.
const escapable = markdown + "#-."

func FuzzEscape(f *testing.F) {
	for _, s := range []string{
		"plain", "[x](https://e.com)", `\[x](y)`, `\\*b*`, "`code`", "> q", "||s||",
		"# h", "-# s", "- l", "1. n", "a\n  ## b\n10.c", "a # b 1. c",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := Escape(s)
		var back strings.Builder
		for i := 0; i < len(got); i++ {
			c := got[i]
			if c == '\\' {
				if i+1 == len(got) || !strings.ContainsRune(escapable, rune(got[i+1])) {
					t.Fatalf("Escape(%q) = %q: stray backslash at %d", s, got, i)
				}
				i++
				back.WriteByte(got[i])
				continue
			}
			if strings.ContainsRune(markdown, rune(c)) {
				t.Fatalf("Escape(%q) = %q: unescaped %q at %d", s, got, c, i)
			}
			back.WriteByte(c)
		}
		if back.String() != s {
			t.Fatalf("Escape(%q) = %q does not read back as the input", s, got)
		}
		for _, line := range strings.Split(got, "\n") {
			if lineMarker(line) {
				t.Fatalf("Escape(%q) = %q: line %q starts with a heading or list marker", s, got, line)
			}
		}
	})
}

// lineMarker reports whether line, after indentation, starts with an unescaped heading,
// subtext or list marker ("#", "-#", "-", "1.").
func lineMarker(line string) bool {
	rest := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(rest, "#") || strings.HasPrefix(rest, "-") {
		return true
	}
	digits := strings.TrimLeft(rest, "0123456789")
	return len(digits) < len(rest) && strings.HasPrefix(digits, ".")
}

func FuzzTruncate(f *testing.F) {
	for _, s := range []string{
		"", "héllo world", "hi <@1215000000000000020> there", "<t:1:R>", "a < b", "<<@1>>",
		"x <a:kei:99> y", "<#1><@&2>", "<@1 2>",
	} {
		f.Add(s, 5)
	}
	f.Fuzz(func(t *testing.T, s string, n int) {
		n %= 1 << 16
		got := Truncate(s, n)
		if got == s && utf8.RuneCountInString(s) <= max(n, 0) {
			return
		}
		if n <= 0 {
			if got != "" {
				t.Fatalf("Truncate(%q, %d) = %q, want empty", s, n, got)
			}
			return
		}
		kept, ok := strings.CutSuffix(got, "…")
		if !ok || !strings.HasPrefix(string([]rune(s)), kept) {
			t.Fatalf("Truncate(%q, %d) = %q: not a marked prefix", s, n, got)
		}
		if utf8.RuneCountInString(got) > n {
			t.Fatalf("Truncate(%q, %d) is %d runes", s, n, utf8.RuneCountInString(got))
		}
		if splitsToken([]rune(s), utf8.RuneCountInString(kept)) {
			t.Fatalf("Truncate(%q, %d) = %q: cut inside a mention, emoji or timestamp", s, n, got)
		}
	})
}

// splitsToken reports whether cutting r at cut leaves part of a token of at most 100 runes:
// "<" then "@", "#", ":", "a:" or "t:", closed by ">" with no whitespace or "<" in between.
func splitsToken(r []rune, cut int) bool {
	for start := range cut {
		if r[start] != '<' {
			continue
		}
		open := string(r[start+1 : min(start+3, len(r))])
		if !strings.HasPrefix(open, "@") && !strings.HasPrefix(open, "#") && !strings.HasPrefix(open, ":") &&
			open != "a:" && open != "t:" {
			continue
		}
		for end := start + 1; end < len(r) && end-start < 100; end++ {
			if r[end] == '>' {
				if end >= cut {
					return true
				}
				break
			}
			if r[end] == '<' || r[end] == ' ' || r[end] == '\n' || r[end] == '\t' {
				break
			}
		}
	}
	return false
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
