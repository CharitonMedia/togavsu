package supervisor

import (
	"context"
	"slices"
	"sync"
)

// lockRank is a supervisor lock's place in the one order every operation takes its
// locks in. Backups, restores, updates, backup deletes and retention, and the core's
// module changes (installs, updates, disables, uninstalls) all take theirs through
// takeLocks, so no two operations ever wait on each other's locks the other way round.
type lockRank int

const (
	// rankGate is the operation gate: one backup, restore, update, delete or
	// retention run at a time.
	rankGate lockRank = iota + 1
	// rankModules is the module lifecycle lock: shared by backups, restores, deletes
	// and retention, held alone by a module change (the core's lease).
	rankModules
	// rankStore is the backup store's lock (Store.mu).
	rankStore
	// rankScratch is the file lock on the store's scratch space for plaintext.
	rankScratch
	// rankPins is the lock on the backups' pin lists.
	rankPins
)

func (r lockRank) String() string {
	switch r {
	case rankGate:
		return "gate"
	case rankModules:
		return "modules"
	case rankStore:
		return "store"
	case rankScratch:
		return "scratch"
	case rankPins:
		return "pins"
	}
	return "unknown"
}

// lockStep is one lock for takeLocks to take. take answers the release, or an error
// (ErrBusy for a lock that doesn't wait).
type lockStep struct {
	rank lockRank
	take func() (func(), error)
}

// lockTrace, when set (by a test), sees each lock as it is taken and let go.
var lockTrace func(rank lockRank, taken bool)

var lockTraceMu sync.Mutex

func traceLock(rank lockRank, taken bool) {
	lockTraceMu.Lock()
	f := lockTrace
	lockTraceMu.Unlock()
	if f != nil {
		f(rank, taken)
	}
}

// heldLocks is what takeLocks took. release lets go of all of them, the last taken
// first; drop lets go of one early.
type heldLocks struct {
	mu    sync.Mutex
	ranks []lockRank
	frees []func()
}

// takeLocks takes the locks an operation needs in the one fixed order, whatever
// order the caller lists them in: the gate, then the module lifecycle lock, then the
// store, then scratch, then pins. A step that fails lets go of what was taken.
func takeLocks(steps ...lockStep) (*heldLocks, error) {
	steps = slices.Clone(steps)
	slices.SortStableFunc(steps, func(a, b lockStep) int { return int(a.rank) - int(b.rank) })
	h := &heldLocks{}
	for _, st := range steps {
		if st.take == nil {
			continue
		}
		free, err := st.take()
		if err != nil {
			h.release()
			return nil, err
		}
		traceLock(st.rank, true)
		h.ranks = append(h.ranks, st.rank)
		h.frees = append(h.frees, free)
	}
	return h, nil
}

func (h *heldLocks) release() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.frees) - 1; i >= 0; i-- {
		h.frees[i]()
		traceLock(h.ranks[i], false)
	}
	h.frees, h.ranks = nil, nil
}

// drop lets go of the lock of rank early (a backup lets the modules run again once
// their files are copied). Releasing never waits, so it may go in any order.
func (h *heldLocks) drop(rank lockRank) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, r := range h.ranks {
		if r == rank {
			h.frees[i]()
			traceLock(r, false)
			h.frees = slices.Delete(h.frees, i, i+1)
			h.ranks = slices.Delete(h.ranks, i, i+1)
			return
		}
	}
}

// gateLock takes the operation gate for ctx (Gate.Acquire), or ErrBusy.
func gateLock(ctx context.Context, g *Gate) lockStep {
	return lockStep{rank: rankGate, take: func() (func(), error) {
		release, ok := g.Acquire(ctx)
		if !ok {
			return nil, ErrBusy
		}
		return release, nil
	}}
}

// modulesShared shares the module lifecycle lock; a nil md has none to share.
func modulesShared(md ModuleData) lockStep {
	if md == nil {
		return lockStep{rank: rankModules}
	}
	return lockStep{rank: rankModules, take: func() (func(), error) { return md.ShareModules(), nil }}
}

// modulesAlone takes the module lifecycle lock alone without waiting, or ErrBusy.
func modulesAlone(try func() (func(), bool)) lockStep {
	return lockStep{rank: rankModules, take: func() (func(), error) {
		done, ok := try()
		if !ok {
			return nil, ErrBusy
		}
		return done, nil
	}}
}

func mutexLock(rank lockRank, mu *sync.Mutex) lockStep {
	return lockStep{rank: rank, take: func() (func(), error) {
		mu.Lock()
		return mu.Unlock, nil
	}}
}

// storeLock takes the backup store's lock.
func storeLock(s *Store) lockStep { return mutexLock(rankStore, &s.mu) }

// scratchLock takes the file lock on the store's scratch space.
func scratchLock(s *Store) lockStep {
	return lockStep{rank: rankScratch, take: s.lockScratch}
}

// pinsLock takes the lock on the backups' pin lists.
func pinsLock(s *Store) lockStep { return mutexLock(rankPins, &s.pinMu) }
