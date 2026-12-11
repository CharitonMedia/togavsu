// Package heldrow runs the race tests' barrier: workers that try to create a row another
// transaction holds uncommitted, so each blocks on it, and the holder commits only once
// every worker waits there. It imports nothing from the core, so a package's in-package
// tests can use it. It is test scaffolding: nothing that serves the core imports it.
package heldrow

import "fmt"

// Holder is the open transaction that holds the row the workers race to create.
type Holder interface {
	Commit() error
	Rollback() error
}

// Run starts work(i) on its own goroutine for every i below n while holder keeps its
// transaction open. It calls ready until ready reports that the workers wait on the held
// row, then commits holder, waits for every worker, and returns each worker's error.
// ready runs back to back, so its own query sets the cadence.
//
// A worker that returns before ready reports true left the race early (a connection
// error, say), so the rest may never all wait. Run then rolls holder back, which releases
// any peer blocked on the held row, waits for every worker, and returns an error naming
// the worker that left and what it returned. A failing ready or commit also rolls back
// and waits. Run waits only on worker exits and ready, never on a clock.
func Run(n int, holder Holder, ready func() (bool, error), work func(i int) error) ([]error, error) {
	errs := make([]error, n)
	exited := make(chan int, n)
	for i := range n {
		go func() {
			errs[i] = work(i)
			exited <- i
		}()
	}
	// left counts the workers already received from exited, so wait drains the rest.
	var left int
	wait := func() {
		for ; left < n; left++ {
			<-exited
		}
	}
	for {
		select {
		case i := <-exited:
			left++
			_ = holder.Rollback()
			wait()
			return errs, fmt.Errorf("worker %d returned before all %d waited on the held row: %v (all workers: %v)", i, n, errs[i], errs)
		default:
		}
		ok, err := ready()
		if err != nil {
			_ = holder.Rollback()
			wait()
			return errs, fmt.Errorf("check whether the workers wait on the held row: %w", err)
		}
		if ok {
			break
		}
	}
	if err := holder.Commit(); err != nil {
		wait()
		return errs, fmt.Errorf("commit the held row: %w", err)
	}
	wait()
	return errs, nil
}
