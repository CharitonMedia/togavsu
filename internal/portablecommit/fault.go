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
