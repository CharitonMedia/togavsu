package audit

import (
	"context"
	"database/sql"
	"errors"
	"testing"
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
