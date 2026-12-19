package audit

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

var errSyntheticBody = errors.New("synthetic: the transaction body failed")

func commitProbeRows(t *testing.T, pool *sql.DB) int {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(context.Background(), `SELECT count(*) FROM audit_commit_probe`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// WithTxCommit reports COMMIT as sent only when it was handed to the driver.
// A context that ends after the body finished and before COMMIT is a certain
// rollback, so a caller may delete what only that transaction referred to.
func TestWithTxCommitReportsWhetherCommitWasSent(t *testing.T) {
	pool := openCoreDB(t)
	ctx := context.Background()
	if _, err := pool.ExecContext(ctx, `CREATE TABLE audit_commit_probe (id INT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	insert := func(id int) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := Conn(ctx, pool).ExecContext(ctx, `INSERT INTO audit_commit_probe (id) VALUES ($1)`, id)
			return err
		}
	}

	// Cancelled at the boundary: the body finished, COMMIT was never sent.
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	beforeCommit = func(context.Context) { cancel() }
	t.Cleanup(func() { beforeCommit = nil })
	sent, err := WithTxCommit(cancelled, pool, insert(1))
	beforeCommit = nil
	if sent || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled before commit: sent=%t %v", sent, err)
	}
	if commitProbeRows(t, pool) != 0 {
		t.Fatal("a transaction cancelled before COMMIT stored its row")
	}

	// The body failed: rolled back, not sent.
	sent, err = WithTxCommit(ctx, pool, func(ctx context.Context) error {
		if err := insert(2)(ctx); err != nil {
			return err
		}
		return errSyntheticBody
	})
	if sent || !errors.Is(err, errSyntheticBody) || commitProbeRows(t, pool) != 0 {
		t.Fatalf("failed body: sent=%t %v", sent, err)
	}

	// Joined an enclosing transaction: the outer one commits, not this call.
	err = WithTx(ctx, pool, func(ctx context.Context) error {
		sent, err := WithTxCommit(ctx, pool, insert(3))
		if sent || err != nil {
			t.Errorf("joined: sent=%t %v", sent, err)
		}
		return nil
	})
	if err != nil || commitProbeRows(t, pool) != 1 {
		t.Fatalf("joined transaction: %v", err)
	}

	// Committed: sent, and the row is stored.
	sent, err = WithTxCommit(ctx, pool, insert(4))
	if !sent || err != nil || commitProbeRows(t, pool) != 2 {
		t.Fatalf("commit: sent=%t %v", sent, err)
	}
}

// WithTxCommit takes its connection with the caller's context. On a pool with
// one connection that another holder keeps, a caller cancelled while it waits
// returns at once with nothing begun, before the holder lets go. The holder is
// released only after the cancelled call has returned.
func TestWithTxCommitCancelledWhileWaitingForAConnection(t *testing.T) {
	pool := openCoreDB(t)
	ctx := context.Background()
	if _, err := pool.ExecContext(ctx, `CREATE TABLE audit_commit_probe (id INT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	held, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = held.Close()
		}
	}
	t.Cleanup(release)

	waitsBefore := pool.Stats().WaitCount
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	ran := make(chan struct{}, 1)
	type outcome struct {
		sent bool
		err  error
	}
	result := make(chan outcome, 1)
	go func() {
		sent, err := WithTxCommit(cancelled, pool, func(ctx context.Context) error {
			ran <- struct{}{}
			_, err := Conn(ctx, pool).ExecContext(ctx, `INSERT INTO audit_commit_probe (id) VALUES (1)`)
			return err
		})
		result <- outcome{sent, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for pool.Stats().WaitCount == waitsBefore {
		if time.Now().After(deadline) {
			t.Fatal("WithTxCommit did not wait for the held connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case got := <-result:
		if got.sent || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("cancelled while waiting: sent=%t %v", got.sent, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a call cancelled while waiting for a connection did not return before the connection was released")
	}
	select {
	case <-ran:
		t.Fatal("the transaction body ran after the caller was cancelled")
	default:
	}
	release()
	if commitProbeRows(t, pool) != 0 {
		t.Fatal("a cancelled call stored its row")
	}

	// The pool still has its one connection, and a finish callback that needs
	// it gets it: the transaction's connection is back before callbacks run.
	var finishErr error
	finished := false
	sent, err := WithTxCommit(ctx, pool, func(ctx context.Context) error {
		tx := Tx(ctx, pool)
		if !OnFinish(ctx, tx, func(fctx context.Context) {
			fctx, stop := context.WithTimeout(fctx, 5*time.Second)
			defer stop()
			var n int
			finishErr = pool.QueryRowContext(fctx, `SELECT count(*) FROM audit_commit_probe`).Scan(&n)
			finished = n == 1
		}) {
			return errors.New("OnFinish refused the transaction")
		}
		_, err := Conn(ctx, pool).ExecContext(ctx, `INSERT INTO audit_commit_probe (id) VALUES (2)`)
		return err
	})
	if !sent || err != nil {
		t.Fatalf("commit on the one-connection pool: sent=%t %v", sent, err)
	}
	if finishErr != nil || !finished {
		t.Fatalf("finish callback on the one-connection pool: saw commit=%t %v", finished, finishErr)
	}

	// A body that fails still rolls back on the one connection and releases it.
	sent, err = WithTxCommit(ctx, pool, func(ctx context.Context) error {
		if _, err := Conn(ctx, pool).ExecContext(ctx, `INSERT INTO audit_commit_probe (id) VALUES (3)`); err != nil {
			return err
		}
		return errSyntheticBody
	})
	if sent || !errors.Is(err, errSyntheticBody) || commitProbeRows(t, pool) != 1 {
		t.Fatalf("failed body on the one-connection pool: sent=%t %v", sent, err)
	}
}
