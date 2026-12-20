package files

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrCommitUnknown means COMMIT was sent, its reply was lost, and a lookup
// could not show whether the write is stored. It may have been, so the stored
// bytes are kept and no after-commit notice is sent. A portable original
// settles on retry: a commit that landed replays, and one that did not is
// written again. A commit that landed and was never retried is still found by
// Doc Tender's nightly Sweep. Any other upload may already be in the matter, so
// check before sending it again.
var ErrCommitUnknown = errors.New("files: the commit outcome is unknown; the file may be stored")

// commitBoundaryFault runs as the last step of create's transaction body,
// after every write and callback succeeded and before audit.WithTxCommit
// checks the context and sends COMMIT. Tests use it to cancel at that boundary.
// Production leaves it nil.
var commitBoundaryFault func()

// commitReplyFault replaces the reply of a commit that create's own transaction
// reached. Tests use it to model a commit PostgreSQL made durable whose
// acknowledgement never arrived. Production leaves it nil.
//
// A test that needs PostgreSQL itself to refuse COMMIT does not use it: it
// makes the server answer COMMIT with ROLLBACK or with a serialization failure.
var commitReplyFault func(error) error

// reconcileFault replaces the reconciliation lookup's result with an error.
// Tests use it to model a lookup that cannot run. Production leaves it nil.
var reconcileFault func() error

// commitOutcome is what create knows about its own transaction once that
// transaction returned an error.
type commitOutcome int

const (
	// outcomeRolledBack: the transaction ended without sending COMMIT (a write
	// or a callback failed, or the context ended before COMMIT), or PostgreSQL
	// answered COMMIT with a rollback. Nothing refers to the stored bytes, so
	// they are deleted.
	outcomeRolledBack commitOutcome = iota
	// outcomeCommitted: commit was sent and its reply was lost, and the exact
	// version and its location are stored. The write is durable and the bytes
	// stay.
	outcomeCommitted
	// outcomeUnknown: commit was sent and its reply was lost, and the lookup
	// could not show the version is stored. The bytes stay, because deleting
	// them could destroy a durable original. A retry replays from the stored
	// rows when the commit did land, and an orphaned object costs only space.
	outcomeUnknown
)

// settle decides the outcome of create's own transaction after it returned
// err. sent is audit.WithTxCommit's report that COMMIT reached the driver.
// Without it the transaction rolled back, or create joined an enclosing
// transaction that now rolls back, and nothing was written. With it, err is
// COMMIT's own error: a definite rollback reply from PostgreSQL means nothing
// was written, and any other error is reconciled against the stored rows.
func (s *Service) settle(ctx context.Context, sent bool, err error, v domain.FileVersion, loc location) commitOutcome {
	if !sent || commitRolledBack(err) {
		return outcomeRolledBack
	}
	stored, err := s.versionStored(ctx, v, loc)
	if err != nil || !stored {
		return outcomeUnknown
	}
	return outcomeCommitted
}

// serializationFailure is PostgreSQL's SQLSTATE for a transaction it refused
// to commit because of a concurrent one.
const serializationFailure = "40001"

// commitRolledBack reports whether err is PostgreSQL's own answer that COMMIT
// did not commit. pgx returns ErrTxCommitRollback when the server answered
// COMMIT with ROLLBACK, because the transaction had already failed. The server
// refuses a transaction at COMMIT with SQLSTATE 40001 when it finds a
// serialization conflict there, and rolls the transaction back. Both
// are replies the server sent, so the write is not stored. A lost reply, a
// broken connection, a cancelled wait, or any other error is not classified
// here and stays to be reconciled.
func commitRolledBack(err error) bool {
	if errors.Is(err, pgx.ErrTxCommitRollback) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == serializationFailure
}

// versionStored reports whether the version row and its location row are
// stored exactly as create wrote them. It reads on a fresh connection outside
// any transaction and ignores the caller's cancellation, as dropObject does,
// because the request that lost the reply is often the one that was
// cancelled. A lookup that fails leaves the outcome unknown and the bytes kept.
func (s *Service) versionStored(ctx context.Context, v domain.FileVersion, loc location) (bool, error) {
	ctx = audit.Detach(context.WithoutCancel(ctx))
	if reconcileFault != nil {
		if err := reconcileFault(); err != nil {
			return false, err
		}
	}
	var n int64
	err := s.st.row(ctx, `SELECT count(*) FROM file_versions AS v
		JOIN file_object_locations AS l ON l.object_id = v.id
		WHERE v.id = ? AND v.file_id = ? AND v.number = ? AND v.sha256 = ? AND v.size_bytes = ?
		  AND v.storage_backend_id = ? AND v.storage_key = ?
		  AND l.object_kind = 'version' AND l.storage_backend_id = ? AND l.storage_key = ?`,
		v.ID, v.FileID, v.Number, v.SHA256, v.SizeBytes, v.StorageBackendID, v.StorageKey, loc.Backend, loc.Key,
	).Scan(&n)
	if err != nil {
		return false, err
	}
	return n == zero+1, nil
}
