package portableimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	fileContactApproval        = "contact-approval"
	fileContactApprovalPending = "contact-approval.pending"
	fileContactApprovalAudited = "contact-approval.audited"

	// ApprovalPhaseIntent is recorded before the contact approval seal is published.
	ApprovalPhaseIntent = AssociationPhaseIntent
	// ApprovalPhaseOutcome is recorded only after that seal is durable.
	ApprovalPhaseOutcome = AssociationPhaseOutcome
	// ApprovalPhaseAbandoned is a terminal row for a pending approval whose
	// evidence revision is no longer current. It is not a publication.
	ApprovalPhaseAbandoned = AssociationPhaseAbandoned
)

// ErrApprovalConflict means a stored contact approval differs from the one
// being written. The stored bytes are left unchanged.
var ErrApprovalConflict = errors.New("portable import contact approval conflicts")

// ErrApprovalAuditPending means cancellation must wait for audit recovery.
var ErrApprovalAuditPending = errors.New("portable import contact approval audit is pending")

// SetContactApprovalAbandon installs the terminal audit step for a pending
// contact approval removed by cancellation or retention cleanup.
func (r *Repository) SetContactApprovalAbandon(abandon func(context.Context, ContactApproval) error) {
	r.abandonContact = abandon
}

// ContactApproval is the sealed record of one explicit contacts approval.
// It carries digests and source ids, not contact projections.
type ContactApproval struct {
	Revision          string            `json:"revision"`
	ArchiveDigest     string            `json:"archive_digest"`
	FirmID            string            `json:"firm_id"`
	JobID             string            `json:"job_id"`
	ProfileID         string            `json:"profile_id"`
	Namespace         string            `json:"namespace"`
	SourceSystem      string            `json:"source_system"`
	DatasetID         string            `json:"dataset_id"`
	EvidenceReference string            `json:"evidence_reference"`
	EvidenceRevision  string            `json:"evidence_revision"`
	AdministratorID   string            `json:"administrator_id"`
	OperationID       string            `json:"operation_id"`
	IntentAuditID     string            `json:"intent_audit_id"`
	OutcomeAuditID    string            `json:"outcome_audit_id"`
	FormatVersion     string            `json:"format_version"`
	SchemaSHA256      string            `json:"schema_sha256"`
	TableVersion      string            `json:"table_version"`
	Sensitive         bool              `json:"sensitive"`
	Contacts          []ApprovedContact `json:"contacts"`
}

// ApprovedContact is one ready contact bound into the approval. ProjectionSHA256
// identifies the sealed projection without copying it.
type ApprovedContact struct {
	SourceID         string   `json:"source_id"`
	ProjectionSHA256 string   `json:"projection_sha256"`
	Disposition      string   `json:"disposition"`
	ExportIDs        []string `json:"export_ids"`
}

// beforeContactApprovalPublish runs while the evidence and scope locks are
// held, after the intent phase and before the approval seal is published.
// Tests stop between those steps. Production leaves it unset.
var beforeContactApprovalPublish = func() error { return nil }

// SetContactApprovalBarrier installs that test seam. A nil function is a no-op.
func SetContactApprovalBarrier(publish func() error) {
	if publish == nil {
		publish = func() error { return nil }
	}
	beforeContactApprovalPublish = publish
}

const (
	// ContactApprovalNone means this scope has no contact-approval seal.
	ContactApprovalNone = "none"
	// ContactApprovalPending means a seal was started and has not been published.
	ContactApprovalPending = "pending"
	// ContactApprovalPublished means the contact-approval seal is durable.
	ContactApprovalPublished = "published"
)

// ContactApproval reads the published contact approval. ok is false when this
// scope has none. A cancelled scope fails closed. The preview seal is not
// rewritten, and CommitAllowed is not a field of this record.
func (r *Repository) ContactApproval(ctx context.Context, scope Scope) (ContactApproval, bool, error) {
	return r.contactApproval(ctx, scope, nil)
}

// ReadContactApprovalState reports the durable seal, or a pending seal when
// publication has not finished. It does not write the seal or a contact.
// A cancelled scope fails closed. None returns a zero approval.
func (r *Repository) ReadContactApprovalState(ctx context.Context, scope Scope) (ContactApproval, string, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return ContactApproval{}, "", err
	}
	return r.ContactApprovalForDigest(ctx, scope, body.SnapshotDigest)
}

// ContactApprovalForDigest reports the seal for a digest already taken from
// the staged job. It does not decrypt that job again. A cancelled scope fails
// closed. None returns a zero approval.
func (r *Repository) ContactApprovalForDigest(ctx context.Context, scope Scope, digest string) (ContactApproval, string, error) {
	if err := r.available(); err != nil {
		return ContactApproval{}, "", err
	}
	if err := ctx.Err(); err != nil {
		return ContactApproval{}, "", err
	}
	if err := checkScope(scope); err != nil {
		return ContactApproval{}, "", err
	}
	unlock, err := r.lockScope(scope, false)
	if err != nil {
		return ContactApproval{}, "", err
	}
	defer unlock()
	if r.cancelled(scope) {
		return ContactApproval{}, "", ErrCancelled
	}
	published, ok, err := r.readContactApproval(scope, digest, fileContactApproval)
	if err != nil {
		return ContactApproval{}, "", err
	}
	if ok {
		if published.ArchiveDigest != digest || published.FirmID != scope.Owner || published.JobID != scope.Job {
			return ContactApproval{}, "", ErrCorrupt
		}
		return published, ContactApprovalPublished, nil
	}
	pending, ok, err := r.readContactApproval(scope, digest, fileContactApprovalPending)
	if err != nil {
		return ContactApproval{}, "", err
	}
	if ok {
		if pending.ArchiveDigest != digest || pending.FirmID != scope.Owner || pending.JobID != scope.Job {
			return ContactApproval{}, "", ErrCorrupt
		}
		return pending, ContactApprovalPending, nil
	}
	return ContactApproval{}, ContactApprovalNone, nil
}

// RecoverContactApprovalOutcome records publication under the staging scope lock.
func (r *Repository) RecoverContactApprovalOutcome(ctx context.Context, scope Scope, phase func(string, ContactApproval) error) (ContactApproval, bool, error) {
	if phase == nil {
		return ContactApproval{}, false, ErrScope
	}
	return r.contactApproval(ctx, scope, phase)
}

func (r *Repository) contactApproval(ctx context.Context, scope Scope, phase func(string, ContactApproval) error) (ContactApproval, bool, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return ContactApproval{}, false, err
	}
	unlock, err := r.lockScope(scope, false)
	if err != nil {
		return ContactApproval{}, false, err
	}
	defer unlock()
	if r.cancelled(scope) {
		return ContactApproval{}, false, ErrCancelled
	}
	approval, ok, err := r.readContactApproval(scope, body.SnapshotDigest, fileContactApproval)
	if err != nil || !ok {
		return ContactApproval{}, false, err
	}
	if approval.ArchiveDigest != body.SnapshotDigest || approval.FirmID != scope.Owner || approval.JobID != scope.Job {
		return ContactApproval{}, false, ErrCorrupt
	}
	if err := persistDir(r.scopePath(scope)); err != nil {
		return ContactApproval{}, false, err
	}
	if phase != nil {
		if err := r.recordContactApprovalOutcome(scope, approval, phase); err != nil {
			return ContactApproval{}, false, err
		}
	}
	return approval, true, nil
}

// PublishContactApproval stores approval after checking that its evidence
// revision is still current. Lock order matches association publication:
// repository root, then the evidence reference, then the scope. phase runs
// without the root lock. A published approval is live while its evidence
// revision is still current and its destination contract matches the request.
// A different live approval is left in place. A changed destination contract,
// or evidence that is no longer current, can replace the seal only after that
// seal's publication outcome has been appended. A failed append leaves the
// seal in place. A pending seal
// for a revision that is no longer current is abandoned and removed. authorize
// runs before the pending seal is written and again after
// beforeContactApprovalPublish. A different administrator may abandon an
// unpublished approval only when canAbandon confirms the original actor lost
// authority. The replacement gets its own operation and audit identity.
func (r *Repository) PublishContactApproval(ctx context.Context, scope Scope, approval ContactApproval, phase func(string, ContactApproval) error, authorize func() error, canAbandon func(ContactApproval) (bool, error), historical ...func(ContactApproval) (bool, error)) (ContactApproval, error) {
	if err := r.available(); err != nil {
		return ContactApproval{}, err
	}
	if err := ctx.Err(); err != nil {
		return ContactApproval{}, err
	}
	if phase == nil || authorize == nil || !validContactApproval(scope, approval) {
		return ContactApproval{}, ErrScope
	}
	unlock, err := r.lockEvidenceAndScope(scope, approval.EvidenceReference)
	if err != nil {
		return ContactApproval{}, err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return ContactApproval{}, err
	}
	if r.cancelled(scope) {
		return ContactApproval{}, ErrCancelled
	}
	body, ok, err := r.publishedBody(scope)
	if err != nil {
		return ContactApproval{}, err
	}
	if !ok || body.SnapshotDigest != approval.ArchiveDigest {
		return ContactApproval{}, ErrNotPublished
	}
	current, currentOK, err := r.currentRevision(scope.Owner, approval.EvidenceReference)
	if err != nil {
		return ContactApproval{}, err
	}
	published, publishedOK, err := r.readContactApproval(scope, body.SnapshotDigest, fileContactApproval)
	if err != nil {
		return ContactApproval{}, err
	}
	pending, pendingOK, err := r.readContactApproval(scope, body.SnapshotDigest, fileContactApprovalPending)
	if err != nil && !errors.Is(err, ErrCorrupt) {
		return ContactApproval{}, err
	}
	if errors.Is(err, ErrCorrupt) {
		if err := r.discardContactPending(scope); err != nil {
			return ContactApproval{}, err
		}
		pendingOK = false
	}
	isHistorical := func(ContactApproval) (bool, error) { return false, nil }
	for _, check := range historical {
		isHistorical = check
	}
	if pendingOK {
		discard, err := isHistorical(pending)
		if err != nil {
			return ContactApproval{}, err
		}
		if discard {
			if err := r.discardContactPending(scope); err != nil {
				return ContactApproval{}, err
			}
			pendingOK = false
		}
	}
	if publishedOK {
		ignore, err := isHistorical(published)
		if err != nil {
			return ContactApproval{}, err
		}
		publishedOK = !ignore
	}
	if pendingOK && currentOK && pending.EvidenceRevision != current {
		if err := phase(ApprovalPhaseAbandoned, pending); err != nil {
			return ContactApproval{}, err
		}
		if err := r.discardContactPending(scope); err != nil {
			return ContactApproval{}, err
		}
		pendingOK = false
	}
	if pendingOK && pending.AdministratorID != approval.AdministratorID {
		if canAbandon == nil {
			return ContactApproval{}, ErrApprovalConflict
		}
		if err := authorize(); err != nil {
			return ContactApproval{}, err
		}
		abandon, err := canAbandon(pending)
		if err != nil {
			return ContactApproval{}, err
		}
		if !abandon {
			return ContactApproval{}, ErrApprovalConflict
		}
		if err := phase(ApprovalPhaseAbandoned, pending); err != nil {
			return ContactApproval{}, err
		}
		if err := r.discardContactPending(scope); err != nil {
			return ContactApproval{}, err
		}
		pendingOK = false
	}
	// Close the previous intent before replacing a pending selection.
	if pendingOK && !sameContactApproval(pending, approval) {
		if err := phase(ApprovalPhaseAbandoned, pending); err != nil {
			return ContactApproval{}, err
		}
		if err := r.discardContactPending(scope); err != nil {
			return ContactApproval{}, err
		}
		pendingOK = false
	}
	if !pendingOK && publishedOK && sameContactApproval(published, approval) {
		if !currentOK || current != approval.EvidenceRevision {
			return ContactApproval{}, ErrEvidenceNotCurrent
		}
		if err := authorize(); err != nil {
			return ContactApproval{}, err
		}
		if err := persistDir(r.scopePath(scope)); err != nil {
			return ContactApproval{}, err
		}
		if err := r.recordContactApprovalOutcome(scope, published, phase); err != nil {
			return ContactApproval{}, err
		}
		return published, nil
	}
	if publishedOK && !sameContactApproval(published, approval) && approvalStillLive(published, approval, current, currentOK) {
		return ContactApproval{}, ErrApprovalConflict
	}
	if !currentOK || current != approval.EvidenceRevision {
		return ContactApproval{}, ErrEvidenceNotCurrent
	}
	if err := authorize(); err != nil {
		return ContactApproval{}, err
	}
	staged := approval
	if pendingOK {
		staged = pending
		if err := persistDir(r.scopePath(scope)); err != nil {
			return ContactApproval{}, err
		}
	} else if err := r.writeContactPending(scope, staged); err != nil {
		return ContactApproval{}, err
	}
	if err := phase(ApprovalPhaseIntent, staged); err != nil {
		return ContactApproval{}, err
	}
	if err := beforeContactApprovalPublish(); err != nil {
		return ContactApproval{}, err
	}
	if err := authorize(); err != nil {
		return ContactApproval{}, err
	}
	current, currentOK, err = r.currentRevision(scope.Owner, staged.EvidenceReference)
	if err != nil {
		return ContactApproval{}, err
	}
	if !currentOK || current != staged.EvidenceRevision {
		return ContactApproval{}, ErrEvidenceNotCurrent
	}
	publishedNow, publishedNowOK, err := r.readContactApproval(scope, staged.ArchiveDigest, fileContactApproval)
	if err != nil {
		return ContactApproval{}, err
	}
	if publishedNowOK {
		ignore, err := isHistorical(publishedNow)
		if err != nil {
			return ContactApproval{}, err
		}
		publishedNowOK = !ignore
	}
	if publishedNowOK && !sameContactApproval(publishedNow, staged) {
		if approvalStillLive(publishedNow, staged, current, currentOK) {
			return ContactApproval{}, ErrApprovalConflict
		}
		// The rename below removes the only copy of this seal. Its publication
		// outcome has to be durable first, or the outcome id is lost.
		if err := phase(ApprovalPhaseOutcome, publishedNow); err != nil {
			return ContactApproval{}, err
		}
	}
	if err := r.publishContactPending(scope, staged); err != nil {
		return ContactApproval{}, err
	}
	if err := r.recordContactApprovalOutcome(scope, staged, phase); err != nil {
		return ContactApproval{}, err
	}
	return staged, nil
}

func (r *Repository) writeContactPending(scope Scope, approval ContactApproval) error {
	raw, err := json.Marshal(approval)
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, contactApprovalAAD(scope, approval.ArchiveDigest), raw)
	if err != nil {
		return err
	}
	return replaceSealed(r.scopePath(scope), r.root, fileContactApprovalPending, sealed)
}

func (r *Repository) discardContactPending(scope Scope) error {
	dir := r.scopePath(scope)
	if err := removeIfExists(filepath.Join(dir, fileContactApprovalPending)); err != nil {
		return err
	}
	if err := removeIfExists(filepath.Join(dir, fileContactApprovalPending+stampPartialExt)); err != nil {
		return err
	}
	return persistDir(dir)
}

func (r *Repository) publishContactPending(scope Scope, approval ContactApproval) error {
	dir := r.scopePath(scope)
	pending, ok, err := r.readContactApproval(scope, approval.ArchiveDigest, fileContactApprovalPending)
	if err != nil {
		return err
	}
	if !ok || !sameContactApproval(pending, approval) || pending.OperationID != approval.OperationID {
		return ErrApprovalConflict
	}
	// Invalidate the previous seal's audit receipt before replacing the seal.
	if err := removeIfExists(filepath.Join(dir, fileContactApprovalAudited)); err != nil {
		return err
	}
	if err := persistDir(dir); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, fileContactApprovalPending), filepath.Join(dir, fileContactApproval)); err != nil {
		return err
	}
	return persistDir(dir)
}

func (r *Repository) readContactApproval(scope Scope, digest, name string) (ContactApproval, bool, error) {
	raw, ok, err := readSealed(r.key, contactApprovalAAD(scope, digest), filepath.Join(r.scopePath(scope), name))
	if err != nil || !ok {
		if err != nil {
			return ContactApproval{}, false, ErrCorrupt
		}
		return ContactApproval{}, false, nil
	}
	var approval ContactApproval
	if json.Unmarshal(raw, &approval) != nil || !validContactApproval(scope, approval) || approval.ArchiveDigest != digest {
		return ContactApproval{}, false, ErrCorrupt
	}
	return approval, true, nil
}

func (r *Repository) recordContactApprovalOutcome(scope Scope, approval ContactApproval, phase func(string, ContactApproval) error) error {
	if err := phase(ApprovalPhaseOutcome, approval); err != nil {
		return err
	}
	return writeStamp(r.scopePath(scope), fileContactApprovalAudited, "audited", r.clock())
}

func checkContactApprovalRemoval(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, fileContactApproval)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	_, err := os.Stat(filepath.Join(dir, fileContactApprovalAudited))
	if errors.Is(err, os.ErrNotExist) {
		return ErrApprovalAuditPending
	}
	return err
}

func (r *Repository) removeContactApprovals(dir string) error {
	for _, name := range []string{
		fileContactApproval,
		fileContactApprovalPending,
		fileContactApproval + stampPartialExt,
		fileContactApprovalPending + stampPartialExt,
		fileContactApprovalAudited,
		fileContactApprovalAudited + stampPartialExt,
	} {
		if err := removeIfExists(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// LockedAssociation reads the published binding. The caller must already hold
// the scope lock. Association locks again and would deadlock that caller.
func (r *Repository) LockedAssociation(scope Scope) (Association, bool, error) {
	body, ok, err := r.publishedBody(scope)
	if err != nil || !ok {
		return Association{}, false, err
	}
	assoc, ok, err := r.readAssociation(scope, body.SnapshotDigest, fileBinding)
	if err != nil || !ok {
		return Association{}, false, err
	}
	if !associationMatches(scope, body.SnapshotDigest, assoc) {
		return Association{}, false, ErrCorrupt
	}
	return assoc, true, nil
}

func approvalStillLive(published, next ContactApproval, current string, currentOK bool) bool {
	if !currentOK || published.EvidenceRevision != current || next.EvidenceRevision != current {
		return false
	}
	return published.FormatVersion == next.FormatVersion && published.SchemaSHA256 == next.SchemaSHA256 && published.TableVersion == next.TableVersion
}

func contactApprovalAAD(scope Scope, digest string) []byte {
	return boundAAD("contact-approval", scope.Owner, scope.Job, digest)
}

func digestHexLen() int {
	return hex.EncodedLen(sha256.Size)
}

func validContactApproval(scope Scope, approval ContactApproval) bool {
	if approval.FirmID != scope.Owner || approval.JobID != scope.Job {
		return false
	}
	if !validLabel(approval.Revision) || len(approval.Revision) != digestHexLen() || !validLabel(approval.ArchiveDigest) || len(approval.ArchiveDigest) != digestHexLen() {
		return false
	}
	if !validLabel(approval.ProfileID) || !validLabel(approval.Namespace) || !validLabel(approval.SourceSystem) || !validLabel(approval.DatasetID) {
		return false
	}
	if !validLabel(approval.EvidenceReference) || !validLabel(approval.EvidenceRevision) || !validLabel(approval.AdministratorID) {
		return false
	}
	if !validLabel(approval.OperationID) || !validLabel(approval.IntentAuditID) || !validLabel(approval.OutcomeAuditID) {
		return false
	}
	if !validLabel(approval.FormatVersion) || !validLabel(approval.SchemaSHA256) || len(approval.SchemaSHA256) != digestHexLen() || !validLabel(approval.TableVersion) {
		return false
	}
	if len(approval.Contacts) == 0 {
		return false
	}
	previous := ""
	for _, contact := range approval.Contacts {
		if contact.SourceID == "" || len(contact.SourceID) > 1<<10 || contact.SourceID != strings.TrimSpace(contact.SourceID) || strings.Contains(contact.SourceID, "\x00") {
			return false
		}
		if contact.SourceID <= previous {
			return false
		}
		previous = contact.SourceID
		if len(contact.ProjectionSHA256) != digestHexLen() || !validLabel(contact.ProjectionSHA256) {
			return false
		}
		if contact.Disposition != "inserted" && contact.Disposition != "unchanged" {
			return false
		}
		if len(contact.ExportIDs) == 0 {
			return false
		}
		for _, id := range contact.ExportIDs {
			if !validLabel(id) {
				return false
			}
		}
	}
	return true
}

func sameContactApproval(a, b ContactApproval) bool {
	a.OperationID, a.IntentAuditID, a.OutcomeAuditID = "", "", ""
	b.OperationID, b.IntentAuditID, b.OutcomeAuditID = "", "", ""
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(left, right)
}
