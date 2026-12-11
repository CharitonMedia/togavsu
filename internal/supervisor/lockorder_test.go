package supervisor

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

// watchLockOrder fails the test on any lock taken out of the fixed order: below a
// lock already held, or the same lock twice (only the module lifecycle lock is shared,
// so a restore's safety backup shares it again). It returns every lock taken, in order.
func watchLockOrder(t *testing.T) func() []lockRank {
	t.Helper()
	var mu sync.Mutex
	var held, seen []lockRank
	lockTraceMu.Lock()
	lockTrace = func(r lockRank, taken bool) {
		mu.Lock()
		defer mu.Unlock()
		if !taken {
			if i := slices.Index(held, r); i >= 0 {
				held = slices.Delete(held, i, i+1)
			}
			return
		}
		seen = append(seen, r)
		if len(held) > 0 {
			top := slices.Max(held)
			if r < top || (r == top && r != rankModules) {
				t.Errorf("took the %s lock while holding the %s lock (held %v)", r, top, held)
			}
		}
		held = append(held, r)
	}
	lockTraceMu.Unlock()
	t.Cleanup(func() {
		lockTraceMu.Lock()
		lockTrace = nil
		lockTraceMu.Unlock()
	})
	return func() []lockRank {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// takeLocks takes locks in the fixed order whatever order they are listed in, and a
// step that fails lets go of what it took.
func TestTakeLocksKeepsTheFixedOrder(t *testing.T) {
	seen := watchLockOrder(t)
	s := testStore(t)
	g := &Gate{}
	held, err := takeLocks(pinsLock(s), scratchLock(s), storeLock(s), gateLock(context.Background(), g))
	if err != nil {
		t.Fatal(err)
	}
	if got := seen(); !slices.Equal(got, []lockRank{rankGate, rankStore, rankScratch, rankPins}) {
		t.Fatalf("order %v", got)
	}
	held.release()
	// The gate is free again, and a busy gate fails without holding the store.
	busy, ok := g.Try()
	if !ok {
		t.Fatal("release left the gate held")
	}
	if _, err := takeLocks(storeLock(s), gateLock(context.Background(), g)); err == nil {
		t.Fatal("a busy gate was taken")
	}
	if !s.mu.TryLock() {
		t.Fatal("a failed takeLocks left the store held")
	}
	s.mu.Unlock()
	busy()
}

// Backups, restores, updates, backup deletes and retention take their locks in the
// fixed order.
func TestOperationsTakeLocksInTheFixedOrder(t *testing.T) {
	ops, _, id, _ := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	seen := watchLockOrder(t)
	ctx := context.Background()
	meta, err := ops.CreateBackup(ctx, reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if got := seen(); !slices.Equal(got[:4], []lockRank{rankGate, rankModules, rankStore, rankScratch}) {
		t.Fatalf("backup took %v", got)
	}
	if rec, err := ops.Restore(ctx, id); err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	_, _ = ops.Update(ctx, false)
	_ = ops.TestRestore(ctx, meta.ID)
	if err := ops.Prune(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := ops.DeleteBackup(ctx, meta.ID); err != nil {
		t.Fatal(err)
	}
	if got := seen(); !slices.Contains(got, rankPins) {
		t.Fatalf("delete never took the pins lock: %v", got)
	}
}

// The core's module changes take the lifecycle lock alone through the lease, and the
// pin and read-back calls under it take only locks that come after it.
func TestLeaseCallsTakeLocksInTheFixedOrder(t *testing.T) {
	srv, _, store := leaseAPI(t)
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	seen := watchLockOrder(t)
	lease, end := takeLease(t, srv.URL)
	if got := leaseCall(t, srv.URL, http.MethodPut, "/v1/backups/"+meta.ID+"/pins/uninstall:docs", lease); got != http.StatusNoContent {
		t.Fatalf("pin under the lease = %d", got)
	}
	if got := leaseCall(t, srv.URL, http.MethodGet, "/v1/backups/"+meta.ID+"/check", lease); got != http.StatusNoContent {
		t.Fatalf("check under the lease = %d", got)
	}
	if got := leaseCall(t, srv.URL, http.MethodDelete, "/v1/backups/"+meta.ID+"/pins/uninstall:docs", lease); got != http.StatusNoContent {
		t.Fatalf("unpin under the lease = %d", got)
	}
	end()
	got := seen()
	if len(got) == 0 || got[0] != rankModules || !slices.Contains(got, rankScratch) || !slices.Contains(got, rankPins) {
		t.Fatalf("lease steps took %v", got)
	}
}
