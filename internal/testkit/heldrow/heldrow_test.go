package heldrow

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHolder stands in for the open transaction: released closes when the holder commits
// or rolls back, which is what frees a worker blocked on the held row.
type fakeHolder struct {
	once       sync.Once
	released   chan struct{}
	committed  bool
	rolledBack bool
}

func newFakeHolder() *fakeHolder { return &fakeHolder{released: make(chan struct{})} }

func (h *fakeHolder) Commit() error {
	h.committed = true
	h.once.Do(func() { close(h.released) })
	return nil
}

func (h *fakeHolder) Rollback() error {
	h.rolledBack = true
	h.once.Do(func() { close(h.released) })
	return nil
}

// One worker fails before it reaches the held row (a connection error, say) while its
// peers block on the row. ready can never report every worker waiting, so before the fix
// the barrier spun forever. Run must instead roll the holder back, which frees the peers,
// and report the early worker's error.
func TestRunReleasesPeersWhenAWorkerExitsEarly(t *testing.T) {
	const n = 4
	holder := newFakeHolder()
	dial := errors.New("synthetic connection refused")
	var mu sync.Mutex
	blocked := 0
	ready := func(context.Context) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return blocked == n, nil
	}
	errs, err := Run(context.Background(), 30*time.Second, 10*time.Millisecond, n, holder, ready, func(_ context.Context, i int) error {
		if i == 2 {
			return dial
		}
		mu.Lock()
		blocked++
		mu.Unlock()
		<-holder.released
		return nil
	})
	if err == nil {
		t.Fatal("Run returned no error after a worker left early")
	}
	if !strings.Contains(err.Error(), "worker 2") || !strings.Contains(err.Error(), dial.Error()) {
		t.Fatalf("Run error %q does not name worker 2 and its error", err)
	}
	if !holder.rolledBack || holder.committed {
		t.Fatalf("holder rolled back %v, committed %v; want a rollback and no commit", holder.rolledBack, holder.committed)
	}
	if !errors.Is(errs[2], dial) {
		t.Fatalf("errs[2] = %v, want %v", errs[2], dial)
	}
}

// When every worker reaches the held row, Run commits the holder and returns each
// worker's result.
func TestRunCommitsOnceAllWorkersWait(t *testing.T) {
	const n = 4
	holder := newFakeHolder()
	var mu sync.Mutex
	blocked := 0
	ready := func(context.Context) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return blocked == n, nil
	}
	errs, err := Run(context.Background(), 30*time.Second, 10*time.Millisecond, n, holder, ready, func(_ context.Context, i int) error {
		mu.Lock()
		blocked++
		mu.Unlock()
		<-holder.released
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !holder.committed || holder.rolledBack {
		t.Fatalf("holder committed %v, rolled back %v; want a commit and no rollback", holder.committed, holder.rolledBack)
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
	}
}

func TestRunCancelsWorkersAndRollsBackWhenLockStateNeverAppears(t *testing.T) {
	holder := newFakeHolder()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	const n = 4
	errs, err := Run(ctx, 30*time.Second, 10*time.Millisecond, n, holder, func(context.Context) (bool, error) { return false, nil }, func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
	if !holder.rolledBack || holder.committed {
		t.Fatal("holder not rolled back")
	}
	for i, e := range errs {
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatalf("worker %d not canceled: %v", i, e)
		}
	}
}

func TestRunCancelsBlockedReadinessQuery(t *testing.T) {
	holder := newFakeHolder()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := Run(ctx, 30*time.Second, 10*time.Millisecond, 1, holder, func(ctx context.Context) (bool, error) { <-ctx.Done(); return false, ctx.Err() }, func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() })
	if !errors.Is(err, context.DeadlineExceeded) || !holder.rolledBack || holder.committed {
		t.Fatalf("readiness did not unwind: %v", err)
	}
}
