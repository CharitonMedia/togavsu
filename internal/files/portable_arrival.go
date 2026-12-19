package files

import (
	"context"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// arrivalLease is how long one delivery holds a pending arrival notice. A
// delivery that stops after its claim (the process ended, or the mark failed)
// leaves the notice to the next replay once the lease has lapsed. The
// subscriber is Doc Tender's enqueue, a single insert, so a live delivery
// finishes well inside it.
const arrivalLease = 5 * time.Minute

// owePortableArrival records, inside the import transaction, that this new
// original owes its arrival notice. The row commits or rolls back with the
// file, so it exists exactly when the file does, including after a commit
// whose reply was lost.
func (s *store) owePortableArrival(ctx context.Context, f fileRow, v domain.FileVersion) error {
	return s.exec(ctx, `INSERT INTO portable_document_arrivals (version_id, file_id, created_at) VALUES (?,?,?)`,
		v.ID, f.ID, us(f.CreatedAt))
}

// deliverPortableArrival sends the arrival notice an approved original still
// owes, once its import has committed or a replay has confirmed it. The claim
// is one conditional update, so of several concurrent callers one sends and
// the rest find it claimed or delivered. A notice already delivered, claimed
// within its lease, or never owed (a lower-level import) sends nothing.
//
// Delivery is at least once and not exactly once: the subscriber runs outside
// any transaction, so a delivery that ends between running it and marking it
// delivered is sent again by a replay after the lease. While the version's
// Doc Tender job is still open, its one-open-job-per-version index absorbs
// that repeat; once the job has published, the repeat queues an edit review.
//
// It ignores the caller's cancellation and transaction, as the after-commit
// subscriber does: the import or replay it follows has already ended.
func (s *Service) deliverPortableArrival(ctx context.Context, fileID, versionID domain.ID) {
	ctx = audit.Detach(context.WithoutCancel(ctx))
	now := s.now()
	claim := us(now.Add(arrivalLease))
	var claimed string
	err := s.st.row(ctx, `UPDATE portable_document_arrivals SET claimed_until = ?
		WHERE version_id = ? AND file_id = ? AND delivered_at = 0 AND claimed_until < ?
		RETURNING version_id`, claim, versionID, fileID, us(now)).Scan(&claimed)
	if err != nil {
		// No row: delivered, claimed by another delivery, or never owed. Any
		// other error leaves the notice pending for the next replay.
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
	_ = s.st.exec(ctx, `UPDATE portable_document_arrivals SET delivered_at = ?
		WHERE version_id = ? AND claimed_until = ? AND delivered_at = 0`, us(s.now()), versionID, claim)
}
