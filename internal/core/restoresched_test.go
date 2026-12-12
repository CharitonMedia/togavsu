package core

import (
	"context"
	"errors"
	"net"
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

// A slow durable-answer write must never expose or start the restore, even
// when it takes longer than the entire configured warning.
func TestRestoreArmWaitsForDurableAnswer(t *testing.T) {
	for _, mode := range []string{"failure", "slow success", "shutdown", "success"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
			b := &backups{now: func() time.Time { return now }}
			s := newRestoreSched(b)
			armed := 0
			s.after = func(d time.Duration, _ func()) func() bool {
				armed++
				if d != time.Minute {
					t.Fatalf("warning duration = %v", d)
				}
				return func() bool { return true }
			}
			p := &pendingRestore{warning: 1}
			if err := s.reserve(p); err != nil {
				t.Fatal(err)
			}
			err := s.arm(p, func() error {
				if s.waiting != nil || armed != 0 {
					t.Fatal("countdown armed before durable answer")
				}
				if err := s.vacant(); err == nil {
					t.Fatal("slot released during answer persistence")
				}
				switch mode {
				case "failure":
					now = now.Add(2 * time.Minute)
					return errors.New("synthetic disk failure")
				case "slow success":
					now = now.Add(2 * time.Minute)
				case "shutdown":
					s.disarm()
				}
				return nil
			})
			if mode == "success" {
				if err != nil || armed != 1 || s.waiting != p {
					t.Fatalf("durable countdown not armed: %v, timers %d", err, armed)
				}
			} else if err == nil || armed != 0 || s.waiting != nil || s.reserved != nil {
				t.Fatalf("unsafe countdown: %v, timers %d, waiting %v, reserved %v", err, armed, s.waiting, s.reserved)
			}
		})
	}
}

func TestRestoreDialFailureIsNotAnUncertainSubmission(t *testing.T) {
	if admitUnsure(&net.OpError{Op: "dial", Err: errors.New("refused")}) {
		t.Fatal("dial failure held the restore slot")
	}
	if !admitUnsure(&net.OpError{Op: "read", Err: errors.New("lost response")}) {
		t.Fatal("read failure released the slot")
	}
}
