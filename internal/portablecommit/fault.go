package portablecommit

import "sync/atomic"

// faultBox is the test seam that aborts a commit after its writes are staged
// and before the transaction commits. Production leaves it empty.
type faultBox struct {
	fn func() error
}

var commitFault atomic.Value

func setCommitFault(fn func() error) {
	commitFault.Store(faultBox{fn: fn})
}

func fireCommitFault() error {
	box, _ := commitFault.Load().(faultBox)
	if box.fn == nil {
		return nil
	}
	return box.fn()
}

// beforeWrite runs after the evidence and scope exclusion is held and the
// approval has been rechecked, and before the contact transaction starts.
var beforeWrite atomic.Value

func setBeforeWrite(fn func() error) {
	beforeWrite.Store(faultBox{fn: fn})
}

func fireBeforeWrite() error {
	box, _ := beforeWrite.Load().(faultBox)
	if box.fn == nil {
		return nil
	}
	return box.fn()
}

// visibleBarrier runs after the import has staged its private projection and
// before that projection is committed. Production leaves it empty.
var visibleBarrier atomic.Value

func setVisibleBarrier(fn func() error) {
	visibleBarrier.Store(faultBox{fn: fn})
}

func fireVisibleBarrier() error {
	box, _ := visibleBarrier.Load().(faultBox)
	if box.fn == nil {
		return nil
	}
	return box.fn()
}
