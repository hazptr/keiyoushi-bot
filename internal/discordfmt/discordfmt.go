// Package discordfmt formats text for Discord messages and embeds: escaping, code blocks,
// truncation, user lines, timestamps and the colours every log uses.
package discordfmt

import (
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// Embed colours.
const (
	ColorRed    = 0xE74C3C
	ColorOrange = 0xE67E22
	ColorYellow = 0xF1C40F
	ColorGreen  = 0x2ECC71
	ColorBlue   = 0x3498DB
	ColorGrey   = 0x95A5A6
)

// Truncate cuts s to at most n runes, marking the cut; n <= 0 gives "". A cut never splits a
// user, role or channel mention, custom emoji or timestamp (<@id>, <@!id>, <@&id>, <#id>,
// <:name:id>, <a:name:id>, <t:unix:R>) of up to 100 runes: it moves to before it, so the text
// never shows half an ID.
func Truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := n - 1
	if start, ok := tokenAround(r, cut); ok {
		cut = start
	}
	return string(r[:cut]) + "…"
}

// maxToken bounds how far a markup token (<@id>, <t:unix:R>, <a:name:id>, ...) can reach.
const maxToken = 100

// tokenAround reports whether cut falls inside a markup token of r, and where it starts. A
// token is "<" followed by "@", "#", ":", "a:" or "t:" and closed by ">" with no whitespace or
// "<" in between.
func tokenAround(r []rune, cut int) (int, bool) {
	for start := cut - 1; start >= 0 && cut-start < maxToken; start-- {
		switch r[start] {
		case '>', ' ', '\n', '\t':
			return 0, false
		case '<':
			if !tokenOpens(r[start+1:]) {
				return 0, false
			}
			for end := cut; end < len(r) && end-start < maxToken; end++ {
				switch r[end] {
				case '>':
					return start, true
				case '<', ' ', '\n', '\t':
					return 0, false
				}
			}
			return 0, false
		}
	}
	return 0, false
}

func tokenOpens(r []rune) bool {
	if len(r) == 0 {
		return false
	}
	switch r[0] {
	case '@', '#', ':':
		return true
	case 'a', 't':
		return len(r) > 1 && r[1] == ':'
	}
	return false
}

// Quote renders user text inside a code block, safe against breaking out of it: no run of
// three backticks survives, so the text can't close the block.
func Quote(s string, limit int) string {
	if s == "" {
		return "*(no text)*"
	}
	// One pass leaves a run where a broken fence meets the next backtick ("````" becomes
	// "`\u200b```"), so repeat until none is left.
	for strings.Contains(s, "```") {
		s = strings.ReplaceAll(s, "```", "`\u200b``")
	}
	return "```\n" + Truncate(s, limit-8) + "\n```"
}

// Escape backslash-escapes Discord's markdown characters in s, the backslash itself and the
// brackets of a masked link included, and the markers that only count at the start of a line
// (headings "#", subtext "-#", lists "-" and "1."), so s shows as typed.
func Escape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, ">", `\>`,
		"[", `\[`, "]", `\]`)
	lines := strings.Split(r.Replace(s), "\n")
	for i, l := range lines {
		lines[i] = escapeLineStart(l)
	}
	return strings.Join(lines, "\n")
}

// escapeLineStart escapes a heading, subtext or list marker at the start of line, after any
// indentation.
func escapeLineStart(line string) string {
	rest := strings.TrimLeft(line, " \t")
	indent := line[:len(line)-len(rest)]
	if strings.HasPrefix(rest, "#") || strings.HasPrefix(rest, "-") {
		return indent + `\` + rest
	}
	digits := len(rest) - len(strings.TrimLeft(rest, "0123456789"))
	if digits > 0 && strings.HasPrefix(rest[digits:], ".") {
		return indent + rest[:digits] + `\` + rest[digits:]
	}
	return line
}

// UserLine is a user's mention, escaped name (if known) and ID.
func UserLine(id snowflake.ID, name string) string {
	if name == "" {
		return fmt.Sprintf("<@%d> (`%d`)", id, id)
	}
	return fmt.Sprintf("<@%d> %s (`%d`)", id, Escape(name), id)
}

// Relative is Discord's relative timestamp markup.
func Relative(t time.Time) string { return fmt.Sprintf("<t:%d:R>", t.Unix()) }

// Full is Discord's long date-time markup.
func Full(t time.Time) string { return fmt.Sprintf("<t:%d:f>", t.Unix()) }
