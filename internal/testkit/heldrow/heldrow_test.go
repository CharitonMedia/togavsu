package heldrow

import (
	"errors"
	"strings"
	"sync"
	"testing"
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
	ready := func() (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return blocked == n, nil
	}
	errs, err := Run(n, holder, ready, func(i int) error {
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
	ready := func() (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return blocked == n, nil
	}
	errs, err := Run(n, holder, ready, func(i int) error {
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
