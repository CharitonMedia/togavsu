package core

import (
	"context"
	"testing"
	"time"
)

// Shutdown waits for a start already asking the supervisor only as long as the
// shutdown deadline, then ends it, so neither the wait nor the final close holds
// the process for the start's own long timeout.
func TestRestoreShutdownWaitEndsWithItsDeadline(t *testing.T) {
	s := &restoreSched{}
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		<-s.quitCtx().Done()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	began := time.Now()
	s.disarm()
	s.wait(ctx)
	s.close()
	if waited := time.Since(began); waited > 5*time.Second {
		t.Fatalf("shutdown waited %s for a start still asking the supervisor", waited)
	}
}

// Closing without the grace wait still ends a stalled start rather than waiting on it.
func TestRestoreCloseEndsAStalledStart(t *testing.T) {
	s := &restoreSched{}
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		<-s.quitCtx().Done()
	}()
	closed := make(chan struct{})
	go func() { s.close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("close waited on a stalled restore start")
	}
}
