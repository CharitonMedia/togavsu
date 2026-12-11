package core

import (
	"context"
	"testing"
	"time"
)

// Shutdown waits for a start already asking the supervisor only as long as the
// shutdown deadline, never for the start's own long timeout.
func TestRestoreShutdownWaitEndsWithItsDeadline(t *testing.T) {
	s := &restoreSched{}
	s.inflight.Add(1)
	defer s.inflight.Done()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	began := time.Now()
	s.disarm()
	s.wait(ctx)
	if waited := time.Since(began); waited > 5*time.Second {
		t.Fatalf("shutdown waited %s for a start still asking the supervisor", waited)
	}
}
