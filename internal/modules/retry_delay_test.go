package modules

import (
	"testing"
	"time"
)

// TestRetryDelayFillsWindow: the waits between tries double and add up to the window,
// up to the 100 tries api.webhook_attempts allows.
func TestRetryDelayFillsWindow(t *testing.T) {
	window := 24 * time.Hour
	for _, attempts := range []int{2, 8, 64, 65, 100} {
		var total time.Duration
		prev := time.Duration(0)
		for n := 1; n < attempts; n++ {
			d := RetryDelay(n, attempts, window)
			if d < prev || d < 0 {
				t.Fatalf("attempts %d: wait %d is %v after %v", attempts, n, d, prev)
			}
			prev = d
			total += d
		}
		if diff := total - window; diff < -time.Second || diff > time.Second {
			t.Fatalf("attempts %d: waits add up to %v, want %v", attempts, total, window)
		}
	}
}
