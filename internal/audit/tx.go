package audit

import (
	"context"
	"database/sql"
	"database/sql/driver"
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
	return withTx(ctx, pool, func() (*sql.Tx, error) { return pool.BeginTx(ctx, nil) }, fn)
}

// WithTxCommit is WithTx that also reports whether COMMIT was sent. sent is
// false when fn failed, when ctx ended before COMMIT, or when the call joined an
// enclosing transaction: the writes rolled back, or they belong to the outer
// transaction. sent is true once COMMIT was handed to the driver; then err is
// nil, or it is the commit's own error and the outcome is not known, because
// PostgreSQL may have committed a write whose reply was lost.
//
// The connection is taken from pool with ctx, so a caller that ends while
// waiting for a free connection returns at once. The transaction itself is
// begun on that connection without ctx's cancellation. Every statement fn runs
// still uses ctx and stops when ctx ends, and the deferred rollback still ends
// the transaction. Without this, database/sql could roll the transaction back,
// or the driver could abandon COMMIT midway, when ctx ends after the check
// below, and the caller could not tell a rollback from a commit whose reply was
// lost. A COMMIT once sent waits for the server's reply. The connection goes
// back to pool before any OnFinish callback runs, so a callback that needs
// pool can have it even when pool has one connection.
func WithTxCommit(ctx context.Context, pool *sql.DB, fn func(ctx context.Context) error) (sent bool, err error) {
	if Tx(ctx, pool) != nil {
		return false, fn(ctx)
	}
	conn, tx, err := beginDetached(ctx, pool)
	if err != nil {
		return false, err
	}
	var done []func(context.Context)
	defer func() {
		_ = tx.Rollback()
		_ = conn.Close()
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
	// ErrTxDone means the transaction had already ended and COMMIT was not
	// sent. Every other commit error may follow a COMMIT the server applied.
	if errors.Is(err, sql.ErrTxDone) {
		return false, err
	}
	return true, err
}

// beginDetached takes a connection from pool with ctx and begins a transaction
// on it without ctx's cancellation. Like pool.BeginTx it tries a fresh
// connection once when the one it took is broken.
func beginDetached(ctx context.Context, pool *sql.DB) (*sql.Conn, *sql.Tx, error) {
	conn, tx, err := beginOn(ctx, pool)
	if errors.Is(err, driver.ErrBadConn) {
		conn, tx, err = beginOn(ctx, pool)
	}
	return conn, tx, err
}

func beginOn(ctx context.Context, pool *sql.DB) (*sql.Conn, *sql.Tx, error) {
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	// A context that ended while the connection was acquired never begins.
	if err := ctx.Err(); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, tx, nil
}

// beforeCommit runs in WithTxCommit after fn returned and before the
// cancellation check that precedes COMMIT. Tests use it to end the context at
// that boundary. Production leaves it nil.
var beforeCommit func(ctx context.Context)

// WithConnTx is WithTx on conn, a connection the caller took from pool and holds,
// such as one that keeps a session lock across several transactions. Stores that
// read their connection with Conn(ctx, pool) join it the same way.
func WithConnTx(ctx context.Context, pool *sql.DB, conn *sql.Conn, fn func(ctx context.Context) error) error {
	return withTx(ctx, pool, func() (*sql.Tx, error) { return conn.BeginTx(ctx, nil) }, fn)
}

func withTx(ctx context.Context, pool *sql.DB, begin func() (*sql.Tx, error), fn func(ctx context.Context) error) error {
	if Tx(ctx, pool) != nil {
		return fn(ctx)
	}
	tx, err := begin()
	if err != nil {
		return err
	}
	var done []func(context.Context)
	defer func() {
		_ = tx.Rollback()
		for _, f := range done {
			f(context.WithoutCancel(ctx))
		}
	}()
	if err := fn(context.WithValue(ctx, txKey{}, txValue{pool: pool, tx: tx, done: &done})); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return tx.Commit()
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
