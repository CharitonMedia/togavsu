package files

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Only a rollback that PostgreSQL itself answered to COMMIT counts as
// certain. A lost reply, a broken connection, or any other server error stays
// to be reconciled.
func TestCommitRolledBackIsNarrow(t *testing.T) {
	for _, err := range []error{
		pgx.ErrTxCommitRollback,
		fmt.Errorf("commit: %w", pgx.ErrTxCommitRollback),
		&pgconn.PgError{Code: "40001", Message: "could not serialize access"},
		fmt.Errorf("commit: %w", &pgconn.PgError{Code: "40001"}),
	} {
		if !commitRolledBack(err) {
			t.Errorf("%v was not a definite rollback", err)
		}
	}
	for _, err := range []error{
		nil,
		errors.New("synthetic: the commit reply was lost"),
		driver.ErrBadConn,
		&pgconn.PgError{Code: "40P01"},
		&pgconn.PgError{Code: "23505"},
		&pgconn.PgError{Code: "57P01"},
		&pgconn.PgError{Code: "08006"},
	} {
		if commitRolledBack(err) {
			t.Errorf("%v was classified as a definite rollback", err)
		}
	}
}
