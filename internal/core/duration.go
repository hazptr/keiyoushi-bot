package core

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Day and Week are the units ParseDuration adds to Go's.
const (
	Day  = 24 * time.Hour
	Week = 7 * Day
)

// ParseDuration reads a duration in Go syntax (time.ParseDuration: "90s", "1h30m", "1.5h") with
// two more units, d (24h) and w (7d), in any combination ("1w2d", "1d12h"). Every duration text
// goes through it: stored settings, CLI and form input, and environment seeds.
func ParseDuration(s string) (time.Duration, error) {
	d, ok := parseDuration(s)
	if !ok {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return d, nil
}

func parseDuration(s string) (time.Duration, bool) {
	rest, neg := strings.CutPrefix(s, "-")
	if !neg {
		rest = strings.TrimPrefix(rest, "+")
	}
	if rest == "0" {
		return 0, true
	}
	if rest == "" {
		return 0, false
	}
	// The sum in uint64, so a negative duration reaches math.MinInt64 as Go's does.
	limit := uint64(math.MaxInt64)
	if neg {
		limit++
	}
	var total uint64
	for rest != "" {
		part, unit, tail, ok := nextComponent(rest)
		if !ok {
			return 0, false
		}
		d, ok := componentValue(part, unit)
		if !ok {
			return 0, false
		}
		if total > limit-d {
			return 0, false
		}
		total += d
		rest = tail
	}
	if neg {
		return time.Duration(-total), true //nolint:gosec // two's complement: -2^63 is math.MinInt64
	}
	return time.Duration(total), true
}

// nextComponent splits s into its first "<number><unit>" (number as written, with its fraction)
// and the rest.
func nextComponent(s string) (number, unit, rest string, ok bool) {
	i := strings.IndexFunc(s, func(c rune) bool { return (c < '0' || c > '9') && c != '.' })
	if i <= 0 {
		return "", "", "", false
	}
	number, s = s[:i], s[i:]
	j := strings.IndexFunc(s, func(c rune) bool { return (c >= '0' && c <= '9') || c == '.' })
	if j < 0 {
		j = len(s)
	}
	return number, s[:j], s[j:], s[:j] != ""
}

// componentValue is one component, at most math.MaxInt64: d and w as that many hours times 24
// or 168, the rest as time.ParseDuration reads them.
func componentValue(number, unit string) (uint64, bool) {
	mul := time.Duration(1)
	switch unit {
	case "d":
		unit, mul = "h", 24
	case "w":
		unit, mul = "h", 7*24
	default:
	}
	d, err := time.ParseDuration(number + unit)
	if err != nil || d < 0 || d > math.MaxInt64/mul {
		return 0, false
	}
	return uint64(d * mul), true //nolint:gosec // 0 <= d*mul <= math.MaxInt64, checked above
}

// FormatDuration is d as ParseDuration reads it back exactly: whole units largest first, each
// below the next ("1d", "1h30m", "27d23h59m", "1s500ms"); the days as weeks when they are whole
// weeks ("1w", "2w12h"); "0" for zero. Stored settings, their text and messages use it.
func FormatDuration(d time.Duration) string {
	if d == 0 {
		return "0"
	}
	var b strings.Builder
	n := uint64(d) //nolint:gosec // two's complement: negated below for a negative d
	if d < 0 {
		b.WriteByte('-')
		n = -n
	}
	// Largest first; weeks are days that make whole weeks.
	units := [...]struct {
		name string
		size uint64
	}{
		{"d", uint64(Day)},
		{"h", uint64(time.Hour)},
		{"m", uint64(time.Minute)},
		{"s", uint64(time.Second)},
		{"ms", uint64(time.Millisecond)},
		{"us", uint64(time.Microsecond)},
		{"ns", uint64(time.Nanosecond)},
	}
	for _, u := range units {
		q := n / u.size
		n %= u.size
		switch {
		case q == 0:
		case u.name == "d" && q%7 == 0:
			b.WriteString(strconv.FormatUint(q/7, 10) + "w")
		default:
			b.WriteString(strconv.FormatUint(q, 10) + u.name)
		}
	}
	return b.String()
}
