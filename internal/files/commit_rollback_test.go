package files

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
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

// An approved source system or dataset name may have inner spaces, as
// registration allows. Everything else the writer refused is still refused.
func TestSourceLabelAcceptsInnerSpaces(t *testing.T) {
	for _, ok := range []string{"Legacy DMS", "Smith & Jones 2019 export", "verified-system-9f3c2a7b", strings.Repeat("a", maxSourceLabel)} {
		if !sourceLabel(ok) {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []string{"", ".", "..", " Legacy DMS", "Legacy DMS ", "Legacy\tDMS", "Legacy\nDMS", "Legacy/DMS", `Legacy\DMS`, "Legacy\x00DMS", strings.Repeat("a", maxSourceLabel+1)} {
		if sourceLabel(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	// Source file and version ids keep their stricter rule.
	if portableToken("file 1") {
		t.Error("a source id with a space was accepted")
	}
}
