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

// Truncate cuts s to at most n runes, marking the cut.
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// Quote renders user text inside a code block, safe against breaking out of it.
func Quote(s string, limit int) string {
	if s == "" {
		return "*(no text)*"
	}
	s = strings.ReplaceAll(s, "```", "`\u200b``")
	return "```\n" + Truncate(s, limit-8) + "\n```"
}

// Escape backslash-escapes Discord's markdown characters in s.
func Escape(s string) string {
	r := strings.NewReplacer("*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, ">", `\>`)
	return r.Replace(s)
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
