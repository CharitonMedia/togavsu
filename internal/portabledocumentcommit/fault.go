package portabledocumentcommit

import "sync/atomic"

// faultBox is the test seam that runs after the evidence and scope exclusion
// is held and the approval has been rechecked, and before the file transaction
// starts. Production leaves it empty.
type faultBox struct {
	fn func() error
}

var beforeWrite atomic.Value

// SetBeforeWrite installs the barrier that runs after the staging exclusion is
// held and before the file transaction starts. A nil function clears it.
// Tests use it to observe that exclusion. Production leaves it unset.
func SetBeforeWrite(fn func() error) {
	if fn == nil {
		fn = func() error { return nil }
	}
	beforeWrite.Store(faultBox{fn: fn})
}

func fireBeforeWrite() error {
	box, _ := beforeWrite.Load().(faultBox)
	if box.fn == nil {
		return nil
	}
	return box.fn()
}
