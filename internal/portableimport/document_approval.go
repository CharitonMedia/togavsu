package portableimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	fileDocumentApproval        = "document-approval"
	fileDocumentApprovalPending = "document-approval.pending"
	fileDocumentApprovalAudited = "document-approval.audited"
	fileDocumentApprovalScope   = "document-approval.scope"

	// DocumentApprovalNone means this scope has no document-approval seal.
	DocumentApprovalNone = "none"
	// DocumentApprovalPending means a seal was started and has not been published.
	DocumentApprovalPending = "pending"
	// DocumentApprovalPublished means the document-approval seal is durable.
	DocumentApprovalPublished = "published"
)

// ErrDocumentApprovalConflict means a stored document approval differs from
// the one being written. The stored bytes are left unchanged.
var ErrDocumentApprovalConflict = errors.New("portable import document approval conflicts")

// ErrDocumentApprovalAuditPending means cancellation must wait for the
// document approval audit recovery.
var ErrDocumentApprovalAuditPending = errors.New("portable import document approval audit is pending")

// ErrDocumentApprovalIntentPending means a pending document approval still
// needs its terminal audit row. The seal stays in place.
var ErrDocumentApprovalIntentPending = errors.New("portable import document approval intent is pending")

// DocumentApproval is the sealed record of one explicit original approval.
// It carries the source identity, the original digest, and the reviewed
// destination. It does not carry archive bytes.
type DocumentApproval struct {
	Revision          string `json:"revision"`
	ArchiveDigest     string `json:"archive_digest"`
	FirmID            string `json:"firm_id"`
	JobID             string `json:"job_id"`
	ProfileID         string `json:"profile_id"`
	Namespace         string `json:"namespace"`
	SourceSystem      string `json:"source_system"`
	DatasetID         string `json:"dataset_id"`
	EvidenceReference string `json:"evidence_reference"`
	EvidenceRevision  string `json:"evidence_revision"`
	AdministratorID   string `json:"administrator_id"`
	OperationID       string `json:"operation_id"`
	IntentAuditID     string `json:"intent_audit_id"`
	OutcomeAuditID    string `json:"outcome_audit_id"`
	SourceFileID      string `json:"source_file_id"`
	SourceVersionID   string `json:"source_version_id"`
	OriginalSHA256    string `json:"original_sha256"`
	SizeBytes         uint64 `json:"size_bytes"`
	MediaType         string `json:"media_type"`
	MatterID          string `json:"matter_id"`
	FolderID          string `json:"folder_id"`
	DisplayName       string `json:"display_name"`
}

// beforeDocumentApprovalPublish runs while the evidence and scope locks are
// held, after the intent phase and before the approval seal is published.
// Tests stop between those steps. Production leaves it unset.
var beforeDocumentApprovalPublish = func() error { return nil }

// SetDocumentApprovalBarrier installs that test seam. A nil function is a no-op.
func SetDocumentApprovalBarrier(publish func() error) {
	if publish == nil {
		publish = func() error { return nil }
	}
	beforeDocumentApprovalPublish = publish
}

// HeldDocument is the evidence pointer, staged archive, and document approval
// visible to a caller that already holds HoldEvidenceAndScope. Snapshot is a
// copy. This read does not take a lock.
type HeldDocument struct {
	Cancelled       bool
	CurrentRevision string
	CurrentOK       bool
	Association     Association
	AssociationOK   bool
	Approval        DocumentApproval
	ApprovalOK      bool
	Snapshot        []byte
	SnapshotDigest  string
}

// ReadHeldDocument reads that view without taking a lock.
func (r *Repository) ReadHeldDocument(scope Scope, evidenceReference string) (HeldDocument, error) {
	var out HeldDocument
	if err := r.available(); err != nil {
		return HeldDocument{}, err
	}
	if !validLabel(evidenceReference) {
		return HeldDocument{}, ErrScope
	}
	if r.cancelled(scope) {
		out.Cancelled = true
		return out, nil
	}
	revision, ok, err := r.currentRevision(scope.Owner, evidenceReference)
	if err != nil {
		return HeldDocument{}, err
	}
	out.CurrentRevision, out.CurrentOK = revision, ok
	body, published, err := r.publishedBody(scope)
	if err != nil {
		return HeldDocument{}, err
	}
	if !published {
		return out, nil
	}
	sum := sha256.Sum256(body.Snapshot)
	if body.SnapshotDigest == "" || hex.EncodeToString(sum[:]) != body.SnapshotDigest {
		return HeldDocument{}, ErrCorrupt
	}
	assoc, assocOK, err := r.readAssociation(scope, body.SnapshotDigest, fileBinding)
	if err != nil {
		return HeldDocument{}, err
	}
	if assocOK && !associationMatches(scope, body.SnapshotDigest, assoc) {
		return HeldDocument{}, ErrCorrupt
	}
	approval, approvalOK, err := r.readDocumentApproval(scope, body.SnapshotDigest, fileDocumentApproval)
	if err != nil {
		return HeldDocument{}, err
	}
	if approvalOK && (approval.ArchiveDigest != body.SnapshotDigest || approval.FirmID != scope.Owner || approval.JobID != scope.Job) {
		return HeldDocument{}, ErrCorrupt
	}
	out.Association, out.AssociationOK = assoc, assocOK
	out.Approval, out.ApprovalOK = approval, approvalOK
	out.Snapshot = append([]byte(nil), body.Snapshot...)
	out.SnapshotDigest = body.SnapshotDigest
	return out, nil
}

// DocumentApproval reads the published document approval. ok is false when
// this scope has none. A cancelled scope fails closed.
func (r *Repository) DocumentApproval(ctx context.Context, scope Scope) (DocumentApproval, bool, error) {
	return r.documentApproval(ctx, scope, nil)
}

// RecoverDocumentApprovalOutcome records publication under the staging scope lock.
func (r *Repository) RecoverDocumentApprovalOutcome(ctx context.Context, scope Scope, phase func(string, DocumentApproval) error) (DocumentApproval, bool, error) {
	if phase == nil {
		return DocumentApproval{}, false, ErrScope
	}
	return r.documentApproval(ctx, scope, phase)
}

func (r *Repository) documentApproval(ctx context.Context, scope Scope, phase func(string, DocumentApproval) error) (DocumentApproval, bool, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return DocumentApproval{}, false, err
	}
	unlock, err := r.lockScope(scope, false)
	if err != nil {
		return DocumentApproval{}, false, err
	}
	defer unlock()
	if r.cancelled(scope) {
		return DocumentApproval{}, false, ErrCancelled
	}
	approval, ok, err := r.readDocumentApproval(scope, body.SnapshotDigest, fileDocumentApproval)
	if err != nil || !ok {
		return DocumentApproval{}, false, err
	}
	if approval.ArchiveDigest != body.SnapshotDigest || approval.FirmID != scope.Owner || approval.JobID != scope.Job {
		return DocumentApproval{}, false, ErrCorrupt
	}
	if err := persistDir(r.scopePath(scope)); err != nil {
		return DocumentApproval{}, false, err
	}
	if phase != nil {
		if err := r.recordDocumentApprovalOutcome(scope, approval, phase); err != nil {
			return DocumentApproval{}, false, err
		}
	}
	return approval, true, nil
}

// PublishDocumentApproval stores approval after checking that its evidence
// revision is still current. A published approval is live while its evidence
// revision is still current and its original and destination match the request.
// A different live approval is left in place. authorize runs before the pending
// seal is written and again after beforeDocumentApprovalPublish. A different
// administrator may abandon an unpublished approval only when canAbandon
// confirms the original actor lost authority.
func (r *Repository) PublishDocumentApproval(ctx context.Context, scope Scope, approval DocumentApproval, phase func(string, DocumentApproval) error, authorize func() error, canAbandon func(DocumentApproval) (bool, error)) (DocumentApproval, error) {
	if err := r.available(); err != nil {
		return DocumentApproval{}, err
	}
	if err := ctx.Err(); err != nil {
		return DocumentApproval{}, err
	}
	if phase == nil || authorize == nil || !validDocumentApproval(scope, approval) {
		return DocumentApproval{}, ErrScope
	}
	unlock, err := r.lockEvidenceAndScope(scope, approval.EvidenceReference)
	if err != nil {
		return DocumentApproval{}, err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return DocumentApproval{}, err
	}
	if r.cancelled(scope) {
		return DocumentApproval{}, ErrCancelled
	}
	body, ok, err := r.publishedBody(scope)
	if err != nil {
		return DocumentApproval{}, err
	}
	if !ok || body.SnapshotDigest != approval.ArchiveDigest {
		return DocumentApproval{}, ErrNotPublished
	}
	current, currentOK, err := r.currentRevision(scope.Owner, approval.EvidenceReference)
	if err != nil {
		return DocumentApproval{}, err
	}
	published, publishedOK, err := r.readDocumentApproval(scope, body.SnapshotDigest, fileDocumentApproval)
	if err != nil {
		return DocumentApproval{}, err
	}
	pending, pendingOK, err := r.readDocumentApproval(scope, body.SnapshotDigest, fileDocumentApprovalPending)
	if err != nil {
		// An unreadable or invalid pending seal may still hold a recorded
		// intent. Leave the file in place and do not invent an outcome.
		return DocumentApproval{}, err
	}
	if pendingOK && currentOK && pending.EvidenceRevision != current {
		if err := phase(ApprovalPhaseAbandoned, pending); err != nil {
			return DocumentApproval{}, err
		}
		if err := r.discardDocumentPending(scope); err != nil {
			return DocumentApproval{}, err
		}
		pendingOK = false
	}
	if pendingOK && pending.AdministratorID != approval.AdministratorID {
		if canAbandon == nil {
			return DocumentApproval{}, ErrDocumentApprovalConflict
		}
		if err := authorize(); err != nil {
			return DocumentApproval{}, err
		}
		abandon, err := canAbandon(pending)
		if err != nil {
			return DocumentApproval{}, err
		}
		if !abandon {
			return DocumentApproval{}, ErrDocumentApprovalConflict
		}
		if err := phase(ApprovalPhaseAbandoned, pending); err != nil {
			return DocumentApproval{}, err
		}
		if err := r.discardDocumentPending(scope); err != nil {
			return DocumentApproval{}, err
		}
		pendingOK = false
	}
	if pendingOK && !sameDocumentApproval(pending, approval) {
		if err := phase(ApprovalPhaseAbandoned, pending); err != nil {
			return DocumentApproval{}, err
		}
		if err := r.discardDocumentPending(scope); err != nil {
			return DocumentApproval{}, err
		}
		pendingOK = false
	}
	if !pendingOK && publishedOK && sameDocumentApproval(published, approval) {
		if !currentOK || current != approval.EvidenceRevision {
			return DocumentApproval{}, ErrEvidenceNotCurrent
		}
		if err := authorize(); err != nil {
			return DocumentApproval{}, err
		}
		if err := persistDir(r.scopePath(scope)); err != nil {
			return DocumentApproval{}, err
		}
		if err := r.recordDocumentApprovalOutcome(scope, published, phase); err != nil {
			return DocumentApproval{}, err
		}
		return published, nil
	}
	if publishedOK && !sameDocumentApproval(published, approval) && documentApprovalStillLive(published, approval, current, currentOK) {
		if err := authorize(); err != nil {
			return DocumentApproval{}, err
		}
		lost, err := authorityLost(canAbandon, published)
		if err != nil {
			return DocumentApproval{}, err
		}
		if !lost {
			return DocumentApproval{}, ErrDocumentApprovalConflict
		}
	}
	if !currentOK || current != approval.EvidenceRevision {
		return DocumentApproval{}, ErrEvidenceNotCurrent
	}
	if err := authorize(); err != nil {
		return DocumentApproval{}, err
	}
	staged := approval
	if pendingOK {
		staged = pending
		if err := persistDir(r.scopePath(scope)); err != nil {
			return DocumentApproval{}, err
		}
	} else if err := r.writeDocumentPending(scope, staged); err != nil {
		return DocumentApproval{}, err
	}
	if err := phase(ApprovalPhaseIntent, staged); err != nil {
		return DocumentApproval{}, err
	}
	if err := beforeDocumentApprovalPublish(); err != nil {
		return DocumentApproval{}, err
	}
	if err := authorize(); err != nil {
		return DocumentApproval{}, err
	}
	current, currentOK, err = r.currentRevision(scope.Owner, staged.EvidenceReference)
	if err != nil {
		return DocumentApproval{}, err
	}
	if !currentOK || current != staged.EvidenceRevision {
		return DocumentApproval{}, ErrEvidenceNotCurrent
	}
	publishedNow, publishedNowOK, err := r.readDocumentApproval(scope, staged.ArchiveDigest, fileDocumentApproval)
	if err != nil {
		return DocumentApproval{}, err
	}
	if publishedNowOK && !sameDocumentApproval(publishedNow, staged) {
		lost, err := authorityLost(canAbandon, publishedNow)
		if err != nil {
			return DocumentApproval{}, err
		}
		if documentApprovalStillLive(publishedNow, staged, current, currentOK) && !lost {
			return DocumentApproval{}, ErrDocumentApprovalConflict
		}
		if err := phase(ApprovalPhaseOutcome, publishedNow); err != nil {
			return DocumentApproval{}, err
		}
	}
	if err := r.publishDocumentPending(scope, staged); err != nil {
		return DocumentApproval{}, err
	}
	if err := r.recordDocumentApprovalOutcome(scope, staged, phase); err != nil {
		return DocumentApproval{}, err
	}
	return staged, nil
}

func (r *Repository) writeDocumentPending(scope Scope, approval DocumentApproval) error {
	raw, err := json.Marshal(approval)
	if err != nil {
		return ErrCorrupt
	}
	if err := writeDocumentScope(r.scopePath(scope), scope); err != nil {
		return err
	}
	sealed, err := sealWith(r.key, documentApprovalAAD(scope, approval.ArchiveDigest), raw)
	if err != nil {
		return err
	}
	return replaceSealed(r.scopePath(scope), r.root, fileDocumentApprovalPending, sealed)
}

// SetDocumentApprovalAbandon registers the audit step used when a pending
// document approval will not be published. A nil function keeps that seal.
func (r *Repository) SetDocumentApprovalAbandon(abandon func(context.Context, Scope, DocumentApproval) error) {
	if r == nil {
		return
	}
	r.abandonDocument = abandon
}

func (r *Repository) abandonPendingSeal(ctx context.Context, scope Scope, pending DocumentApproval) error {
	if r.abandonDocument == nil {
		return ErrDocumentApprovalIntentPending
	}
	if err := r.abandonDocument(ctx, scope, pending); err != nil {
		return fmt.Errorf("%w: %w", ErrDocumentApprovalIntentPending, err)
	}
	return r.discardDocumentPending(scope)
}

func (r *Repository) abandonDocumentPendingLocked(ctx context.Context, scope Scope) error {
	body, ok, err := r.publishedBody(scope)
	if err != nil || !ok {
		return err
	}
	pending, pendingOK, err := r.readDocumentApproval(scope, body.SnapshotDigest, fileDocumentApprovalPending)
	if err != nil || !pendingOK {
		return err
	}
	return r.abandonPendingSeal(ctx, scope, pending)
}

func (r *Repository) releaseExpiredDocumentPending(ctx context.Context, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, fileDocumentApprovalPending)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	scope, ok, err := readDocumentScope(dir)
	if err != nil {
		return err
	}
	if !ok {
		return ErrDocumentApprovalIntentPending
	}
	return r.abandonDocumentPendingLocked(ctx, scope)
}

func (r *Repository) discardDocumentPending(scope Scope) error {
	dir := r.scopePath(scope)
	if err := removeIfExists(filepath.Join(dir, fileDocumentApprovalPending)); err != nil {
		return err
	}
	if err := removeIfExists(filepath.Join(dir, fileDocumentApprovalPending+stampPartialExt)); err != nil {
		return err
	}
	if err := removeIfExists(filepath.Join(dir, fileDocumentApprovalScope)); err != nil {
		return err
	}
	return persistDir(dir)
}

func writeDocumentScope(dir string, scope Scope) error {
	raw, err := json.Marshal(struct {
		FirmID string `json:"firm_id"`
		JobID  string `json:"job_id"`
	}{FirmID: scope.Owner, JobID: scope.Job})
	if err != nil {
		return err
	}
	return writeStampFile(dir, fileDocumentApprovalScope, raw)
}

func readDocumentScope(dir string) (Scope, bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, fileDocumentApprovalScope))
	if errors.Is(err, os.ErrNotExist) {
		return Scope{}, false, nil
	}
	if err != nil {
		return Scope{}, false, err
	}
	var mark struct {
		FirmID string `json:"firm_id"`
		JobID  string `json:"job_id"`
	}
	if json.Unmarshal(raw, &mark) != nil || mark.FirmID == "" || mark.JobID == "" {
		return Scope{}, false, ErrCorrupt
	}
	return Scope{Owner: mark.FirmID, Job: mark.JobID}, true, nil
}

func writeStampFile(dir, name string, raw []byte) error {
	path := filepath.Join(dir, name)
	tmp := path + stampPartialExt
	if err := removeIfExists(tmp); err != nil {
		return err
	}
	if err := writeNewFile(tmp, raw); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return persistDir(dir)
}

func authorityLost(canAbandon func(DocumentApproval) (bool, error), approval DocumentApproval) (bool, error) {
	if canAbandon == nil {
		return false, nil
	}
	return canAbandon(approval)
}

func (r *Repository) publishDocumentPending(scope Scope, approval DocumentApproval) error {
	dir := r.scopePath(scope)
	pending, ok, err := r.readDocumentApproval(scope, approval.ArchiveDigest, fileDocumentApprovalPending)
	if err != nil {
		return err
	}
	if !ok || !sameDocumentApproval(pending, approval) || pending.OperationID != approval.OperationID {
		return ErrDocumentApprovalConflict
	}
	if err := removeIfExists(filepath.Join(dir, fileDocumentApprovalAudited)); err != nil {
		return err
	}
	if err := persistDir(dir); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, fileDocumentApprovalPending), filepath.Join(dir, fileDocumentApproval)); err != nil {
		return err
	}
	return persistDir(dir)
}

func (r *Repository) readDocumentApproval(scope Scope, digest, name string) (DocumentApproval, bool, error) {
	raw, ok, err := readSealed(r.key, documentApprovalAAD(scope, digest), filepath.Join(r.scopePath(scope), name))
	if err != nil || !ok {
		if err != nil {
			return DocumentApproval{}, false, ErrCorrupt
		}
		return DocumentApproval{}, false, nil
	}
	var approval DocumentApproval
	if json.Unmarshal(raw, &approval) != nil || !storedDocumentApproval(scope, approval) || approval.ArchiveDigest != digest {
		return DocumentApproval{}, false, ErrCorrupt
	}
	return approval, true, nil
}

func (r *Repository) recordDocumentApprovalOutcome(scope Scope, approval DocumentApproval, phase func(string, DocumentApproval) error) error {
	if err := phase(ApprovalPhaseOutcome, approval); err != nil {
		return err
	}
	return writeStamp(r.scopePath(scope), fileDocumentApprovalAudited, "audited", r.clock())
}

func checkDocumentApprovalRemoval(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, fileDocumentApproval)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	_, err := os.Stat(filepath.Join(dir, fileDocumentApprovalAudited))
	if errors.Is(err, os.ErrNotExist) {
		return ErrDocumentApprovalAuditPending
	}
	return err
}

func (r *Repository) removeDocumentApprovals(dir string) error {
	for _, name := range []string{
		fileDocumentApproval,
		fileDocumentApprovalPending,
		fileDocumentApproval + stampPartialExt,
		fileDocumentApprovalPending + stampPartialExt,
		fileDocumentApprovalAudited,
		fileDocumentApprovalAudited + stampPartialExt,
		fileDocumentApprovalScope,
		fileDocumentApprovalScope + stampPartialExt,
	} {
		if err := removeIfExists(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// documentApprovalStillLive reports that the stored seal still matches the
// current evidence. A different approval stays in place while that is true
// and the original approver still has authority.
func documentApprovalStillLive(published, next DocumentApproval, current string, currentOK bool) bool {
	return currentOK && published.EvidenceRevision == current && next.EvidenceRevision == current
}

func documentApprovalAAD(scope Scope, digest string) []byte {
	return boundAAD("document-approval", scope.Owner, scope.Job, digest)
}

// validDocumentApproval is the rule for a new approval: the stored structure
// and every field the commit writes under the file writers' current rules.
// PublishDocumentApproval refuses an approval that fails it, so every seal it
// writes from now on can be committed.
func validDocumentApproval(scope Scope, approval DocumentApproval) bool {
	return storedDocumentApproval(scope, approval) && CommittableDocumentApproval(approval)
}

// CommittableDocumentApproval reports whether a decoded approval names a source
// system, dataset, source file and version id, and media type that the file
// writers accept today. A seal written before those rules were tightened can
// still be read, abandoned, cancelled, expired and audited, but it is never
// committed: the commit and its revalidation refuse it as stale.
func CommittableDocumentApproval(approval DocumentApproval) bool {
	return domain.PortableSourceLabel(approval.SourceSystem) && domain.PortableSourceLabel(approval.DatasetID) &&
		domain.PortableSourceID(approval.SourceFileID) && domain.PortableSourceID(approval.SourceVersionID) &&
		validMediaLabel(approval.MediaType)
}

// storedDocumentApproval is the structural rule a sealed approval must meet
// to be decoded at all. It is the rule approvals were written under before the
// source name, source id, and media type rules were tightened, so a pending or
// published seal written then stays readable for its lifecycle: abandonment,
// cancellation, expiry cleanup, and recovery of its publication audit. It is
// deliberately not tightened; CommittableDocumentApproval carries the current
// write contract.
func storedDocumentApproval(scope Scope, approval DocumentApproval) bool {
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
	if !storedSourceToken(approval.SourceFileID) || !storedSourceToken(approval.SourceVersionID) {
		return false
	}
	if !validLabel(approval.OriginalSHA256) || len(approval.OriginalSHA256) != digestHexLen() || !storedMediaLabel(approval.MediaType) {
		return false
	}
	if !validLabel(approval.MatterID) || !validDisplayName(approval.DisplayName) {
		return false
	}
	if approval.FolderID != "" && !validLabel(approval.FolderID) {
		return false
	}
	return true
}

// storedSourceToken is the source file and version id rule seals were written
// under before domain.PortableSourceID: up to 1024 bytes of UTF-8 with no outer
// white space, slash, backslash, or NUL.
func storedSourceToken(value string) bool {
	if value == "" || len(value) > 1<<10 || value != strings.TrimSpace(value) || strings.ContainsAny(value, "/\\\x00") {
		return false
	}
	return utf8.ValidString(value)
}

// storedMediaLabel is the media type rule seals were written under before
// domain.PortableMediaType: a label that parses as one type and one subtype.
func storedMediaLabel(value string) bool {
	if !validLabel(value) {
		return false
	}
	parsed, _, err := mime.ParseMediaType(value)
	if err != nil {
		return false
	}
	kind, subtype, ok := strings.Cut(parsed, "/")
	return ok && kind != "" && subtype != "" && !strings.Contains(subtype, "/")
}

// validMediaLabel is domain.PortableMediaType, the file writers' rule, with
// no outer white space. Every media type it accepts can be stored.
func validMediaLabel(value string) bool {
	return validLabel(value) && domain.PortableMediaType(value)
}

func validDisplayName(name string) bool {
	if name == "" || len(name) > 1<<8-1 || strings.TrimSpace(name) != name {
		return false
	}
	return utf8.ValidString(name) && !strings.ContainsAny(name, "/\\\x00")
}

func sameDocumentApproval(a, b DocumentApproval) bool {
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
