package files

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// owePortableArrival records, inside the import transaction, that this new
// original owes its arrival notice. The row commits or rolls back with the
// file, so it exists exactly when the file does, including after a commit
// whose reply was lost.
func (s *store) owePortableArrival(ctx context.Context, f fileRow, v domain.FileVersion) error {
	return s.exec(ctx, `INSERT INTO portable_document_arrivals (version_id, file_id, created_at) VALUES (?,?,?)`,
		v.ID, f.ID, us(f.CreatedAt))
}

// deliverPortableArrival sends the arrival notice an approved original still
// owes, once its import has committed or a replay has confirmed it. A notice
// already delivered, or never owed (a lower-level import), sends nothing.
//
// The delivery holds the owed row locked in its own transaction while the
// subscriber runs, and marks it delivered in that transaction. A concurrent
// delivery skips the locked row instead of waiting, so of several concurrent
// replays one sends. A delivery that stops part way (the process ended, or
// the mark failed) releases the lock with the row still owed, and the next
// replay sends it. The subscriber and the file reads use other pool
// connections while the lock's connection stays open.
//
// Delivery is at least once and not exactly once: the subscriber runs outside
// that transaction, so a delivery that ends after running it and before its
// mark commits is sent again by the next replay. While the version's Doc
// Tender job is still open, its one-open-job-per-version index absorbs that
// repeat; once the job has published, the repeat queues an edit review.
//
// It ignores the caller's cancellation and transaction, as the after-commit
// subscriber does: the import or replay it follows has already ended.
func (s *Service) deliverPortableArrival(ctx context.Context, fileID, versionID domain.ID) {
	ctx = audit.Detach(context.WithoutCancel(ctx))
	tx, err := s.st.pool.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	var owed string
	err = tx.QueryRowContext(ctx, db.Rebind(`SELECT version_id FROM portable_document_arrivals
		WHERE version_id = ? AND file_id = ? AND delivered_at = 0
		FOR UPDATE SKIP LOCKED`, s.st.dialect), string(versionID), string(fileID)).Scan(&owed)
	if err != nil {
		// No row: delivered, being delivered, or never owed. Any other error
		// leaves the notice owed for the next replay.
		return
	}
	f, err := s.loadFile(ctx, fileID)
	if err != nil {
		return
	}
	v, err := s.st.getVersion(ctx, versionID)
	if err != nil || v.FileID != f.ID {
		return
	}
	s.versionCreated(ctx, f, v)
	if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE portable_document_arrivals SET delivered_at = ? WHERE version_id = ?`, s.st.dialect),
		us(s.now()), string(versionID)); err != nil {
		return
	}
	_ = tx.Commit()
}
