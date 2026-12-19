package audit

import (
	"context"
	"database/sql"
	"errors"
)

// Querier is the part of *sql.DB and *sql.Tx that stores use.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type txKey struct{}

type txValue struct {
	pool *sql.DB
	tx   *sql.Tx
	// done holds what OnFinish registered, run once the transaction has committed or
	// rolled back.
	done *[]func(context.Context)
}

// WithTx runs fn in one transaction on pool. Audit appends and the store writes they
// record join it, so a change and its history row commit together.
//
// WithTx runs fn in one transaction on pool. A store that reads its connection with
// Conn(ctx, pool) joins it, so every write fn makes commits or rolls back together.
// A call inside another WithTx on the same pool joins the outer transaction.
func WithTx(ctx context.Context, pool *sql.DB, fn func(ctx context.Context) error) error {
	_, err := withTx(ctx, pool, func() (*sql.Tx, error) { return pool.BeginTx(ctx, nil) }, fn)
	return err
}

// WithTxCommit is WithTx that also reports whether COMMIT may have reached the
// server. sent is false when fn failed, when ctx ended before COMMIT, when the
// transaction was already rolled back, or when the call joined an enclosing
// transaction: the writes are rolled back or belong to the outer transaction.
// sent is true when COMMIT was handed to the driver. Then err is nil, or err is
// the commit's own error and the outcome is not known: PostgreSQL may have
// committed a write whose reply was lost.
func WithTxCommit(ctx context.Context, pool *sql.DB, fn func(ctx context.Context) error) (sent bool, err error) {
	return withTx(ctx, pool, func() (*sql.Tx, error) { return pool.BeginTx(ctx, nil) }, fn)
}

// WithConnTx is WithTx on conn, a connection the caller took from pool and holds,
// such as one that keeps a session lock across several transactions. Stores that
// read their connection with Conn(ctx, pool) join it the same way.
func WithConnTx(ctx context.Context, pool *sql.DB, conn *sql.Conn, fn func(ctx context.Context) error) error {
	_, err := withTx(ctx, pool, func() (*sql.Tx, error) { return conn.BeginTx(ctx, nil) }, fn)
	return err
}

// beforeCommit runs after fn returned and before the cancellation check that
// precedes COMMIT. Tests use it to end the context at that boundary.
// Production leaves it nil.
var beforeCommit func(ctx context.Context)

func withTx(ctx context.Context, pool *sql.DB, begin func() (*sql.Tx, error), fn func(ctx context.Context) error) (bool, error) {
	if Tx(ctx, pool) != nil {
		return false, fn(ctx)
	}
	tx, err := begin()
	if err != nil {
		return false, err
	}
	var done []func(context.Context)
	defer func() {
		_ = tx.Rollback()
		for _, f := range done {
			f(context.WithoutCancel(ctx))
		}
	}()
	if err := fn(context.WithValue(ctx, txKey{}, txValue{pool: pool, tx: tx, done: &done})); err != nil {
		return false, err
	}
	if beforeCommit != nil {
		beforeCommit(ctx)
	}
	// A context that ended here never sends COMMIT: the deferred Rollback ends
	// the transaction, so the caller knows nothing was written.
	if err := ctx.Err(); err != nil {
		return false, err
	}
	err = tx.Commit()
	// database/sql returns ErrTxDone, without sending COMMIT, when the
	// transaction already ended: its context was cancelled after the check
	// above and database/sql rolled it back. Every other commit error may
	// follow a COMMIT the server applied.
	if errors.Is(err, sql.ErrTxDone) {
		return false, err
	}
	return true, err
}

// OnFinish registers f to run once the WithTx transaction tx has committed or rolled
// back, whichever happened, after WithTx has finished with it. It reports false, and
// registers nothing, when ctx holds no WithTx transaction or holds another one than tx.
// A change that spans another session's prepared transaction uses it to commit or roll
// back that part as the core's transaction did.
func OnFinish(ctx context.Context, tx *sql.Tx, f func(context.Context)) bool {
	v, ok := ctx.Value(txKey{}).(txValue)
	if !ok || v.tx == nil || v.tx != tx || v.done == nil {
		return false
	}
	*v.done = append(*v.done, f)
	return true
}

// Tx returns the transaction WithTx opened on pool, or nil outside one.
func Tx(ctx context.Context, pool *sql.DB) *sql.Tx {
	v, ok := ctx.Value(txKey{}).(txValue)
	if !ok || v.pool != pool {
		return nil
	}
	return v.tx
}

// Conn returns the open transaction on pool, or pool itself.
func Conn(ctx context.Context, pool *sql.DB) Querier {
	if tx := Tx(ctx, pool); tx != nil {
		return tx
	}
	return pool
}

// Detach returns ctx without the transaction WithTx opened, so the writes made with it
// commit on their own: a record of a call to an outside service that must stay even when
// the caller's transaction rolls back.
func Detach(ctx context.Context) context.Context {
	return context.WithValue(ctx, txKey{}, txValue{})
}

// RowScanner is shared by sql.Row and sql.Rows.
type RowScanner interface{ Scan(...any) error }

// QueryRows reads a list using the caller's connection or transaction.
// An empty result returns a nil slice.
func QueryRows[T any](ctx context.Context, conn Querier, scan func(RowScanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		a, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
