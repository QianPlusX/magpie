package provider

import (
	"testing"
	"time"
)

// A probe's speed is what it wrote over the time it wrote it. A write too
// short to time is taken at the floor (20ms), and roundTps drops absurd
// speeds (over 2000 tok/s) from a buffered relay read.
func TestSpeedOf(t *testing.T) {
	for _, c := range []struct {
		name   string
		tokens int
		ttft   time.Duration
		dur    time.Duration
		want   float64
	}{
		{"64 tokens over 300ms", 64, 200 * time.Millisecond, 500 * time.Millisecond, 213.3},
		{"16 tokens in 2ms is timed at the 20ms floor", 16, 300 * time.Millisecond, 302 * time.Millisecond, 800},
		{"just under the floor is capped as too fast", 64, time.Second, time.Second + 19*time.Millisecond, 0},
		{"at the floor, 3200 tok/s is too fast", 64, time.Second, time.Second + 20*time.Millisecond, 0},
		{"fast 64 tokens in 60ms", 64, time.Second, time.Second + 60*time.Millisecond, 1066.7},
		{"at the top", 40, time.Second, time.Second + 20*time.Millisecond, 2000},
		{"a slow one", 64, time.Second, 3 * time.Second, 32},
		{"4000 a second is no stream", 1000, time.Second, time.Second + 250*time.Millisecond, 0},
		{"no tokens", 0, time.Second, 2 * time.Second, 0},
	} {
		if got := speedOf(c.tokens, c.ttft, c.dur); got != c.want {
			t.Errorf("%s: speedOf(%d, %s, %s) = %v, want %v", c.name, c.tokens, c.ttft, c.dur, got, c.want)
		}
	}
}
