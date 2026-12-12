// Package heldrow runs the race tests' barrier: workers that try to create a row another
// transaction holds uncommitted, so each blocks on it, and the holder commits only once
// every worker waits there. It imports nothing from the core, so a package's in-package
// tests can use it. It is test scaffolding: nothing that serves the core imports it.
package heldrow

import (
	"context"
	"fmt"
	"time"
)

// Holder is the open transaction that holds the row the workers race to create.
type Holder interface {
	Commit() error
	Rollback() error
}

// Run waits until the expected lock state is observed, then commits the holder
// and joins the workers. Both callbacks must honor the supplied context. A
// missed lock state is a test failure, not an unbounded busy loop. Cancellation
// releases the holder and joins workers before the caller cleans up fixtures.
func Run(parent context.Context, timeout, interval time.Duration, n int, holder Holder, ready func(context.Context) (bool, error), work func(context.Context, int) error) ([]error, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	errs := make([]error, n)
	exited := make(chan int, n)
	for i := range n {
		go func() { errs[i] = work(ctx, i); exited <- i }()
	}
	var left int
	wait := func() {
		for ; left < n; left++ {
			<-exited
		}
	}
	fail := func(err error) ([]error, error) {
		cancel()
		_ = holder.Rollback()
		wait()
		return errs, err
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case i := <-exited:
			left++
			// A canceled worker may win the select against ctx.Done().
			// Keep the timeout diagnosis deterministic in either case.
			if ctx.Err() != nil {
				return fail(fmt.Errorf("expected lock state not established: %w", ctx.Err()))
			}
			return fail(fmt.Errorf("worker %d returned before all %d waited on the held row: %v", i, n, errs[i]))
		case <-ctx.Done():
			return fail(fmt.Errorf("expected lock state not established: %w", ctx.Err()))
		case <-tick.C:
		}
		ok, err := ready(ctx)
		if err != nil {
			return fail(fmt.Errorf("check whether the workers wait on the held row: %w", err))
		}
		if ctx.Err() != nil {
			return fail(fmt.Errorf("expected lock state not established: %w", ctx.Err()))
		}
		if ok {
			break
		}
	}
	if err := holder.Commit(); err != nil {
		return fail(fmt.Errorf("commit the held row: %w", err))
	}
	wait()
	return errs, nil
}
