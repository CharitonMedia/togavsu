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

// beforeHold runs after Revalidate has recovered the approval operation and
// before HoldEvidenceAndScope. Tests replace that seal here. Production
// leaves it empty.
var beforeHold atomic.Value

// SetBeforeHold installs that barrier. A nil function clears it.
func SetBeforeHold(fn func() error) {
	if fn == nil {
		fn = func() error { return nil }
	}
	beforeHold.Store(faultBox{fn: fn})
}

func fireBeforeHold() error {
	box, _ := beforeHold.Load().(faultBox)
	if box.fn == nil {
		return nil
	}
	return box.fn()
}

// authorizationBarrier runs inside the file transaction after the approver
// and folder rows are locked and the staged original still matches, and
// before the commit. Production leaves it empty.
var authorizationBarrier atomic.Value

type barrierFunc func()

// SetAuthorizationBarrier installs that barrier. A nil function clears it.
// Tests start a competing approver, folder, or caller credential change from
// it and observe that an approver or folder change waits for the file
// transaction, and that a caller change does not stop it.
func SetAuthorizationBarrier(fn func()) {
	if fn == nil {
		fn = func() {}
	}
	authorizationBarrier.Store(barrierFunc(fn))
}

func fireAuthorizationBarrier() {
	fn, _ := authorizationBarrier.Load().(barrierFunc)
	if fn != nil {
		fn()
	}
}
