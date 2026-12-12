package core_test

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/hazptr/kei-kun/internal/core"
)

func TestParseDuration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want time.Duration
	}{
		{"0", 0},
		{"-0", 0},
		{"30s", 30 * time.Second},
		{"1h30m", 90 * time.Minute},
		{"1.5h", 90 * time.Minute},
		{".5m", 30 * time.Second},
		{"1d", core.Day},
		{"1w", core.Week},
		{"1w2d", 9 * core.Day},
		{"1d12h", 36 * time.Hour},
		{"2w1h30m", 2*core.Week + 90*time.Minute},
		{"1.5d", 36 * time.Hour},
		{"+1d", core.Day},
		{"-1d", -core.Day},
		{"1h1h", 2 * time.Hour},
		{"1ms500us", 1500 * time.Microsecond},
		{"1µs", time.Microsecond},
		{"15250w1d23h47m16s854ms775us807ns", math.MaxInt64},
		{"-15250w1d23h47m16s854ms775us808ns", math.MinInt64},
	}
	for _, tt := range tests {
		if got, err := core.ParseDuration(tt.in); err != nil || got != tt.want {
			t.Errorf("core.ParseDuration(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
		}
	}
	for _, in := range []string{
		"", "-", "d", "1", "00", "1y", "1 d", "1d ", "1D", "1W", "--1d", "+-1d", "1d-1h", ".d", "1..5d",
		"15250w2d", "15250w1d23h47m16s854ms775us808ns", "9223372036854775808ns", "99999999999999999999w",
	} {
		if got, err := core.ParseDuration(in); err == nil {
			t.Errorf("core.ParseDuration(%q) = %v, want an error", in, got)
		}
	}
}

// TestParseDurationGoSyntax: every duration time.ParseDuration reads, ParseDuration reads the
// same, so stored and env values written in Go's form keep their meaning.
func TestParseDurationGoSyntax(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"0", "0s", "1ns", "1us", "1μs", "1ms", "1.5s", "90s", "2m0s", "1h0m0s", "168h0m0s",
		"671h59m0s", "-1.5h", "1h2m3.004005006s", "2562047h47m16.854775807s",
	} {
		want, err := time.ParseDuration(in)
		if err != nil {
			t.Fatalf("time.ParseDuration(%q): %v", in, err)
		}
		if got, err := core.ParseDuration(in); err != nil || got != want {
			t.Errorf("core.ParseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "0"},
		{30 * time.Second, "30s"},
		{90 * time.Minute, "1h30m"},
		{time.Hour, "1h"},
		{24 * time.Hour, "1d"},
		{36 * time.Hour, "1d12h"},
		{core.Week, "1w"},
		{8 * core.Day, "8d"},
		{2*core.Week + time.Hour, "2w1h"},
		{28*core.Day - time.Minute, "27d23h59m"},
		{1500 * time.Millisecond, "1s500ms"},
		{time.Nanosecond, "1ns"},
		{-90 * time.Minute, "-1h30m"},
		{math.MaxInt64, "106751d23h47m16s854ms775us807ns"},
		{math.MinInt64, "-106751d23h47m16s854ms775us808ns"},
	}
	for _, tt := range tests {
		if got := core.FormatDuration(tt.d); got != tt.want {
			t.Errorf("core.FormatDuration(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

// TestFormatDurationRoundTrip: ParseDuration reads FormatDuration's text back exactly.
func TestFormatDurationRoundTrip(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2))
	for range 10000 {
		d := time.Duration(r.Int64())
		if r.IntN(2) == 0 {
			d = -d
		}
		// Whole units too, where weeks and days show.
		for _, v := range []time.Duration{d, d.Truncate(time.Hour), d.Truncate(core.Day), d % core.Week} {
			text := core.FormatDuration(v)
			if got, err := core.ParseDuration(text); err != nil || got != v {
				t.Fatalf("%v -> %q -> %v, %v", v, text, got, err)
			}
		}
	}
}
