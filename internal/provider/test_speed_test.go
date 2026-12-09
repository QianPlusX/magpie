package provider

import (
	"testing"
	"time"
)

// A probe's speed is what it wrote over the time it wrote it, and a write
// that landed in a few milliseconds is no speed: a probe of a fast model,
// or one behind a relay that held its stream, would otherwise read as
// thousands of tokens a second (a Deepseek probe read 7024 tok/s).
func TestSpeedOf(t *testing.T) {
	for _, c := range []struct {
		name   string
		tokens int
		ttft   time.Duration
		dur    time.Duration
		want   float64
	}{
		{"64 tokens over 300ms", 64, 200 * time.Millisecond, 500 * time.Millisecond, 213.3},
		{"16 tokens over 2ms is no measurement", 16, 300 * time.Millisecond, 302 * time.Millisecond, 0},
		{"just under the floor", 64, time.Second, time.Second + 249*time.Millisecond, 0},
		{"at the floor", 64, time.Second, time.Second + 250*time.Millisecond, 256},
		{"a slow one", 64, time.Second, 3 * time.Second, 32},
		{"4000 a second is no stream", 1000, time.Second, time.Second + 250*time.Millisecond, 0},
		{"no tokens", 0, time.Second, 2 * time.Second, 0},
	} {
		if got := speedOf(c.tokens, c.ttft, c.dur); got != c.want {
			t.Errorf("%s: speedOf(%d, %s, %s) = %v, want %v", c.name, c.tokens, c.ttft, c.dur, got, c.want)
		}
	}
}
