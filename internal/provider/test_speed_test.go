package provider

import (
	"testing"
	"time"
)

// A probe's speed is what it wrote over the time it wrote it; a write
// too short to time (a buffered stream) is timed over the whole request.
func TestSpeedOf(t *testing.T) {
	for _, c := range []struct {
		name   string
		tokens int
		ttft   time.Duration
		dur    time.Duration
		want   float64
	}{
		{"64 tokens over 300ms", 64, 200 * time.Millisecond, 500 * time.Millisecond, 213.3},
		{"16 tokens in 2ms falls back to the whole request", 16, 300 * time.Millisecond, 302 * time.Millisecond, 53},
		{"19ms write falls back to the whole request", 64, time.Second, time.Second + 19*time.Millisecond, 62.8},
		{"20ms write falls back to the whole request", 64, time.Second, time.Second + 20*time.Millisecond, 62.7},
		{"fast 64 tokens in 60ms falls back to the whole request", 64, time.Second, time.Second + 60*time.Millisecond, 60.4},
		{"40 tokens in 20ms falls back to the whole request", 40, time.Second, time.Second + 20*time.Millisecond, 39.2},
		{"a slow one", 64, time.Second, 3 * time.Second, 32},
		{"4000 a second is no stream", 1000, time.Second, time.Second + 250*time.Millisecond, 0},
		{"a buffered burst of 300 tokens reads at the whole-request speed", 300, 1500 * time.Millisecond, 1520 * time.Millisecond, 197.4},
		{"no tokens", 0, time.Second, 2 * time.Second, 0},
		{"no time", 64, time.Second, 0, 0},
	} {
		if got := speedOf(c.tokens, c.ttft, c.dur); got != c.want {
			t.Errorf("%s: speedOf(%d, %s, %s) = %v, want %v", c.name, c.tokens, c.ttft, c.dur, got, c.want)
		}
	}
}
