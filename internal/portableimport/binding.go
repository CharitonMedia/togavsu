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
	"slices"
	"strings"
)

const (
	fileBinding        = "binding"
	fileBindingPending = "binding.pending"
	dirEvidence        = "evidence"
	dirProfiles        = "profiles"
	fileCurrent        = "current"
	fileInstalling     = "installing"
	fileAckPrefix      = "ack-"
	evidenceLockPrefix = "ev-"

	// AssociationPhaseIntent is recorded before publication. It is not a completed binding.
	AssociationPhaseIntent = "intent"
	// AssociationPhaseOutcome is recorded only after the association file is durable.
	AssociationPhaseOutcome = "outcome"
	// AssociationPhaseAbandoned is a terminal row for a pending operation whose
	// evidence revision is no longer current. It is not a publication.
	AssociationPhaseAbandoned = "abandoned"
)

// beforeAssociationPublish runs while the evidence-reference lock and the scope
// lock are held, after the intent phase and before the association is published.
// Tests use it to stop between those steps.
var beforeAssociationPublish = func() error { return nil }

// beforeEvidenceCurrent runs while the evidence-reference lock is held, after
// the revision file and install marker are durable and before current moves.
var beforeEvidenceCurrent = func() error { return nil }

// beforeSealRename runs after a sealed temporary file is synced and before it
// is renamed into place. SaveEvidence still holds the evidence-reference lock.
var beforeSealRename = func(string) error { return nil }

// SetRecoveryBarriers installs those test seams. A nil function is a no-op.
// Production callers leave both unset.
func SetRecoveryBarriers(publish, current func() error) {
	if publish == nil {
		publish = func() error { return nil }
	}
	if current == nil {
		current = func() error { return nil }
	}
	beforeAssociationPublish = publish
	beforeEvidenceCurrent = current
}

// SetScopeSyncFailureForTest makes sync of a scope directory return err.
// Other directories still sync. The returned function restores the previous sync.
func SetScopeSyncFailureForTest(err error) func() {
	previous := persistDir
	persistDir = func(dir string) error {
		if scopeDirName(filepath.Base(dir)) {
			return err
		}
		return previous(dir)
	}
	return func() { persistDir = previous }
}

// ErrAssociationConflict means a stored association or evidence revision
// differs from the one being written. The stored bytes are left unchanged.
var ErrAssociationConflict = errors.New("portable import association conflicts")

// ErrEvidenceNotCurrent means this evidence revision is not the current one.
// The current pointer is left unchanged.
var ErrEvidenceNotCurrent = errors.New("portable import evidence is not current")

// ErrSourceIdentityMismatch means the staged archive and independent
// evidence name different source identities.
var ErrSourceIdentityMismatch = errors.New("portable import source identity mismatch")

// Profile identifies the only source dataset a destination profile accepts.
type Profile struct {
	FirmID       string `json:"firm_id"`
	ID           string `json:"id"`
	Namespace    string `json:"namespace"`
	SourceSystem string `json:"source_system"`
	DatasetID    string `json:"dataset_id"`
}

// Evidence is one independent evidence revision. Payload stays inside the
// sealed file. A manifest source field is not evidence.
type Evidence struct {
	FirmID       string `json:"firm_id"`
	Reference    string `json:"reference"`
	Revision     string `json:"revision"`
	Namespace    string `json:"namespace"`
	SourceSystem string `json:"source_system"`
	DatasetID    string `json:"dataset_id"`
	Payload      []byte `json:"payload,omitempty"`
}

// Association binds one staged archive digest to a firm, import profile,
// evidence revision, and administrator. It has no commit flag.
type Association struct {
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
	// OperationID, IntentAuditID, and OutcomeAuditID are the durable identity of
	// one confirmation. They are chosen once and reused across reopen.
	OperationID    string `json:"operation_id,omitempty"`
	IntentAuditID  string `json:"intent_audit_id,omitempty"`
	OutcomeAuditID string `json:"outcome_audit_id,omitempty"`
}

// PublishedDigest is the immutable SHA-256 of the published archive snapshot.
func (r *Repository) PublishedDigest(ctx context.Context, scope Scope) (string, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return "", err
	}
	if err := verifyBody(body); err != nil {
		return "", err
	}
	return body.SnapshotDigest, nil
}

// SaveProfile stores a profile for its firm. The same profile can be saved
// again. A different profile with the same id is a conflict.
func (r *Repository) SaveProfile(ctx context.Context, profile Profile) error {
	return r.SaveProfileWithAudit(ctx, profile, nil)
}

// SaveProfileWithAudit records intent before installation and the outcome
// after the directory entry is durable. A retry can finish a missing outcome.
func (r *Repository) SaveProfileWithAudit(ctx context.Context, profile Profile, record func(published bool) error) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validLabel(profile.FirmID) || !validLabel(profile.ID) || !validLabel(profile.Namespace) ||
		!validLabel(profile.SourceSystem) || !validLabel(profile.DatasetID) {
		return ErrScope
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, profileAAD(profile.FirmID, profile.ID), raw)
	if err != nil {
		return err
	}
	unlock, err := lockDir(r.root)
	if err != nil {
		return err
	}
	defer unlock()
	path := r.profilePath(profile.FirmID, profile.ID)
	if err := r.prepareBindingDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	have, ok, err := readSealed(r.key, profileAAD(profile.FirmID, profile.ID), path)
	if err != nil {
		return err
	}
	if ok {
		if !bytes.Equal(have, raw) {
			return ErrAssociationConflict
		}
		if err := persistDir(filepath.Dir(path)); err != nil {
			return err
		}
	} else {
		if record != nil {
			if err := record(false); err != nil {
				return err
			}
		}
		// A corrupt final file may have been acknowledged. Only install a
		// new profile when its final path is absent.
		if err := replaceSealed(filepath.Dir(path), r.root, filepath.Base(path), sealed); err != nil {
			return err
		}
	}
	if record != nil {
		return record(true)
	}
	return nil
}

// Profile reads one profile. A missing profile reports ok false.
func (r *Repository) Profile(ctx context.Context, firmID, profileID string) (Profile, bool, error) {
	if err := r.available(); err != nil {
		return Profile{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return Profile{}, false, err
	}
	if !validLabel(firmID) || !validLabel(profileID) {
		return Profile{}, false, ErrScope
	}
	unlock, err := lockDir(r.root)
	if err != nil {
		return Profile{}, false, err
	}
	defer unlock()
	raw, ok, err := readSealed(r.key, profileAAD(firmID, profileID), r.profilePath(firmID, profileID))
	if err != nil || !ok {
		return Profile{}, false, err
	}
	var profile Profile
	if json.Unmarshal(raw, &profile) != nil || profile.FirmID != firmID || profile.ID != profileID {
		return Profile{}, false, ErrCorrupt
	}
	return profile, true, nil
}

// SaveEvidence stores one immutable revision and points the reference at it.
// An interrupted install of this same revision finishes on retry. A revision
// that is already behind the current pointer is not made current again.
// The evidence-reference lock is the same file ConfirmBinding holds, so a
// reopened repository serializes registration with publication.
func (r *Repository) SaveEvidence(ctx context.Context, evidence Evidence) error {
	return r.SaveEvidenceWithAudit(ctx, evidence, nil)
}

// SaveEvidenceWithAudit records intent and durable publication with the prior
// revision, under the evidence-reference lock used to advance the pointer.
func (r *Repository) SaveEvidenceWithAudit(ctx context.Context, evidence Evidence, record func(published bool, previous string) error) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validEvidence(evidence) {
		return ErrScope
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return ErrCorrupt
	}
	unlock, err := r.lockEvidence(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	defer unlock()
	return r.saveEvidence(evidence, raw, record)
}

func (r *Repository) saveEvidence(evidence Evidence, raw []byte, record func(published bool, previous string) error) error {
	dir := r.evidenceDir(evidence.FirmID, evidence.Reference)
	if err := r.prepareBindingDirectory(dir); err != nil {
		return err
	}
	pointer, hasCurrent, err := r.readCurrent(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	current := pointer.Revision
	ackDigest, acked, err := r.readAcknowledgment(evidence.FirmID, evidence.Reference, evidence.Revision)
	if err != nil {
		return err
	}
	marker, hasMarker, err := r.readInstalling(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	installingThis := hasMarker && marker.Revision == evidence.Revision
	if publicationRetryRequired(marker, hasMarker, pointer, hasCurrent, evidence.Revision) {
		// The current revision still needs its publication audit. Preserve
		// its recovery marker until an exact retry completes it.
		return ErrAssociationConflict
	}
	if slices.Contains(pointer.Superseded, evidence.Revision) || (acked && hasCurrent && current != evidence.Revision && !installingThis) {
		return ErrEvidenceNotCurrent
	}
	if acked && ackDigest != evidenceDigest(raw) {
		return ErrCorrupt
	}
	if acked && (!hasCurrent || current != evidence.Revision) {
		if installingThis {
			return r.publishEvidence(evidence, raw, pointer, record)
		}
		// The acknowledgment is durable and the pointer has not caught up.
		// Finish that pointer only when the stored bytes are the acknowledged ones.
		have, ok, err := readSealed(r.key, evidenceAAD(evidence.FirmID, evidence.Reference, evidence.Revision), filepath.Join(dir, idHash(evidence.Revision)))
		if err != nil {
			return err
		}
		if !ok {
			return ErrCorrupt
		}
		if !bytes.Equal(have, raw) {
			return ErrAssociationConflict
		}
		if err := r.advanceCurrent(evidence, pointer); err != nil {
			return err
		}
		if record != nil {
			if err := record(true, pointer.Revision); err != nil {
				return err
			}
		}
		return nil
	}
	if hasCurrent && current == evidence.Revision {
		// The current pointer acknowledges an immutable revision. Installation
		// recovery must never recreate it from another submission.
		have, ok, err := readSealed(r.key, evidenceAAD(evidence.FirmID, evidence.Reference, evidence.Revision), filepath.Join(dir, idHash(evidence.Revision)))
		if err != nil {
			return err
		}
		if !ok {
			return ErrCorrupt
		}
		if !bytes.Equal(have, raw) {
			return ErrAssociationConflict
		}
		if err := r.acknowledge(evidence, raw); err != nil {
			return err
		}
		if record != nil {
			previous := ""
			if len(pointer.Superseded) > 0 {
				previous = pointer.Superseded[len(pointer.Superseded)-1]
			}
			if err := record(true, previous); err != nil {
				return err
			}
		}
		if hasMarker && marker.Revision == evidence.Revision {
			return r.clearInstalling(evidence.FirmID, evidence.Reference)
		}
		return nil
	}
	// This revision was being installed and never became current.
	if hasMarker && marker.Revision == evidence.Revision {
		return r.publishEvidence(evidence, raw, pointer, record)
	}
	have, exists, err := readSealed(r.key, evidenceAAD(evidence.FirmID, evidence.Reference, evidence.Revision), filepath.Join(dir, idHash(evidence.Revision)))
	if err != nil {
		return err
	}
	if exists {
		if !bytes.Equal(have, raw) {
			return ErrAssociationConflict
		}
		if hasCurrent && current != evidence.Revision {
			return ErrEvidenceNotCurrent
		}
	}
	replaces := ""
	if hasCurrent {
		replaces = current
	}
	if err := r.writeInstalling(evidence.FirmID, evidence.Reference, evidence.Revision, replaces); err != nil {
		return err
	}
	return r.publishEvidence(evidence, raw, pointer, record)
}

func publicationRetryRequired(marker installMarker, hasMarker bool, pointer evidencePointer, hasCurrent bool, revision string) bool {
	return hasMarker && hasCurrent && marker.Revision == pointer.Revision && marker.Revision != revision
}

// CheckEvidenceReplacement refuses a successor while the current publication
// still needs its exact retry. Check this before publishing to a peer.
func (r *Repository) CheckEvidenceReplacement(ctx context.Context, evidence Evidence) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validEvidence(evidence) {
		return ErrScope
	}
	unlock, err := r.lockEvidence(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	defer unlock()
	pointer, found, err := r.readCurrent(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	marker, pending, err := r.readInstalling(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	if publicationRetryRequired(marker, pending, pointer, found, evidence.Revision) {
		return ErrAssociationConflict
	}
	return nil
}

func (r *Repository) publishEvidence(evidence Evidence, raw []byte, pointer evidencePointer, record func(published bool, previous string) error) error {
	if record != nil {
		if err := record(false, pointer.Revision); err != nil {
			return err
		}
	}
	if err := r.ensureRevision(evidence, raw); err != nil {
		return err
	}
	if err := r.acknowledge(evidence, raw); err != nil {
		return err
	}
	if err := beforeEvidenceCurrent(); err != nil {
		return err
	}
	if err := r.advanceCurrent(evidence, pointer); err != nil {
		return err
	}
	if record != nil {
		if err := record(true, pointer.Revision); err != nil {
			return err
		}
	}
	return r.clearInstalling(evidence.FirmID, evidence.Reference)
}

// Evidence reads one revision. ok is false when that revision is absent.
func (r *Repository) Evidence(ctx context.Context, firmID, reference, revision string) (Evidence, bool, error) {
	if err := r.available(); err != nil {
		return Evidence{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return Evidence{}, false, err
	}
	if !validLabel(firmID) || !validLabel(reference) || !validLabel(revision) {
		return Evidence{}, false, ErrScope
	}
	unlock, err := lockDir(r.root)
	if err != nil {
		return Evidence{}, false, err
	}
	defer unlock()
	return r.readEvidence(firmID, reference, revision)
}

func (r *Repository) readEvidence(firmID, reference, revision string) (Evidence, bool, error) {
	raw, ok, err := readSealed(r.key, evidenceAAD(firmID, reference, revision), filepath.Join(r.evidenceDir(firmID, reference), idHash(revision)))
	if err != nil || !ok {
		return Evidence{}, false, err
	}
	var evidence Evidence
	if json.Unmarshal(raw, &evidence) != nil || evidence.FirmID != firmID || evidence.Reference != reference || evidence.Revision != revision {
		return Evidence{}, false, ErrCorrupt
	}
	return evidence, true, nil
}

// CurrentEvidenceRevision is the revision a new confirmation may use.
func (r *Repository) CurrentEvidenceRevision(ctx context.Context, firmID, reference string) (string, bool, error) {
	if err := r.available(); err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if !validLabel(firmID) || !validLabel(reference) {
		return "", false, ErrScope
	}
	unlock, err := lockDir(r.root)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	return r.currentRevision(firmID, reference)
}

// RestoreEvidencePointer reinstates the audited head if the current pointer
// still names the expected revision. The caller validates the database history.
func (r *Repository) RestoreEvidencePointer(ctx context.Context, evidence Evidence, expected string, advance bool) error {
	return r.restoreEvidencePointer(ctx, evidence, expected, advance, nil)
}

// RestoreEvidenceFromHistory reinstates the exact bytes verified by the
// caller and can reconcile a matching marker or discard one verified as
// outgoing history.
func (r *Repository) RestoreEvidenceFromHistory(ctx context.Context, evidence Evidence, expected string, advance bool, outgoing func(string) (bool, error)) error {
	return r.restoreEvidencePointer(ctx, evidence, expected, advance, outgoing)
}

func (r *Repository) restoreEvidencePointer(ctx context.Context, evidence Evidence, expected string, advance bool, outgoing func(string) (bool, error)) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validEvidence(evidence) || !validLabel(expected) {
		return ErrScope
	}
	unlock, err := r.lockEvidence(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	defer unlock()
	pointer, ok, err := r.readCurrent(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	if ok && pointer.Revision == evidence.Revision {
		return nil
	}
	if !ok || pointer.Revision != expected {
		return ErrEvidenceNotCurrent
	}
	marker, installing, err := r.readInstalling(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	if installing {
		if outgoing == nil {
			return ErrAssociationConflict
		}
		// When advancing, the caller has verified publication of the
		// current pointer. Its leftover marker no longer guards a write.
		completedCurrent := advance && marker.Revision == expected
		if marker.Revision != evidence.Revision && !completedCurrent {
			discard, err := outgoing(marker.Revision)
			if err != nil {
				return err
			}
			if !discard {
				return ErrAssociationConflict
			}
		}
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	// The audited publication already establishes the immutable bytes. An
	// older volume may need the file and its receipt installed again.
	if err := r.ensureRevision(evidence, raw); err != nil {
		return err
	}
	if err := r.acknowledge(evidence, raw); err != nil {
		return err
	}
	if installing {
		if err := r.clearInstalling(evidence.FirmID, evidence.Reference); err != nil {
			return err
		}
	}
	for i, revision := range pointer.Superseded {
		if revision == evidence.Revision {
			return r.advanceCurrent(evidence, evidencePointer{Superseded: pointer.Superseded[:i]})
		}
	}
	if advance {
		return r.advanceCurrent(evidence, pointer)
	}
	return r.advanceCurrent(evidence, evidencePointer{})
}

// PrepareEvidenceReattestation allows audited registration to republish the
// exact bytes of a historical revision. It leaves the current pointer alone.
func (r *Repository) PrepareEvidenceReattestation(ctx context.Context, evidence Evidence) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validEvidence(evidence) {
		return ErrScope
	}
	unlock, err := r.lockEvidence(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	defer unlock()
	ptr, found, err := r.readCurrent(evidence.FirmID, evidence.Reference)
	if err != nil || !found || ptr.Revision == evidence.Revision || slices.Contains(ptr.Superseded, evidence.Revision) {
		return err
	}
	_, pending, err := r.readInstalling(evidence.FirmID, evidence.Reference)
	if err != nil || pending {
		return err
	}
	digest, acked, err := r.readAcknowledgment(evidence.FirmID, evidence.Reference, evidence.Revision)
	if err != nil || !acked {
		return err
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	if digest != evidenceDigest(raw) {
		return ErrAssociationConflict
	}
	return r.writeInstalling(evidence.FirmID, evidence.Reference, evidence.Revision, ptr.Revision)
}

// SourceMarker identifies encrypted, upload-scoped source review state.
type SourceMarker string

const (
	SourceIntakeMarker SourceMarker = "source-intake"
	SourceReviewMarker SourceMarker = "source-reviewed"
)

func (marker SourceMarker) valid() bool {
	return marker == SourceIntakeMarker || marker == SourceReviewMarker
}

// ReadSourceMarker reads a marker from a live staged upload.
func (r *Repository) ReadSourceMarker(ctx context.Context, scope Scope, marker SourceMarker) ([]byte, bool, error) {
	if err := r.available(); err != nil {
		return nil, false, err
	}
	if !marker.valid() || checkScope(scope) != nil {
		return nil, false, ErrScope
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	release, err := r.lockScope(scope, false)
	if err != nil {
		return nil, false, err
	}
	defer release()
	if r.cancelled(scope) {
		return nil, false, ErrCancelled
	}
	dir := r.scopePath(scope)
	if _, err := os.Stat(filepath.Join(dir, filePublished)); errors.Is(err, os.ErrNotExist) {
		return nil, false, ErrNotPublished
	} else if err != nil {
		return nil, false, err
	}
	return readSealed(r.key, boundAAD(string(marker), scope.Owner, scope.Job), filepath.Join(dir, string(marker)))
}

// WriteSourceMarker publishes private review state while the upload is unbound.
func (r *Repository) WriteSourceMarker(ctx context.Context, scope Scope, marker SourceMarker, value []byte, record func() error, historical ...func(Association) (bool, error)) error {
	if !marker.valid() || record == nil {
		return ErrScope
	}
	return r.MutateUnbound(ctx, scope, func() error {
		sealed, err := sealWith(r.key, boundAAD(string(marker), scope.Owner, scope.Job), value)
		if err != nil {
			return err
		}
		if err := record(); err != nil {
			return err
		}
		return replaceSealed(r.scopePath(scope), r.root, string(marker), sealed)
	}, historical...)
}

// ReconcilePendingBinding removes a pending seal only after the caller
// verifies and closes the operation. It never changes a published seal.
func (r *Repository) ReconcilePendingBinding(ctx context.Context, scope Scope, closePending func(Association) (bool, error)) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if checkScope(scope) != nil || closePending == nil {
		return ErrScope
	}
	release, err := r.lockScope(scope, false)
	if err != nil {
		return err
	}
	defer release()
	if r.cancelled(scope) {
		return ErrCancelled
	}
	body, ok, err := r.publishedBody(scope)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotPublished
	}
	pending, found, err := r.readAssociation(scope, body.SnapshotDigest, fileBindingPending)
	if errors.Is(err, ErrCorrupt) {
		return nil
	}
	if err != nil || !found {
		return err
	}
	if !associationMatches(scope, body.SnapshotDigest, pending) {
		return ErrCorrupt
	}
	closed, err := closePending(pending)
	if err != nil || !closed {
		return err
	}
	return r.discardPending(scope)
}

// MutateUnbound runs record while this scope lock is held and no association
// is published or pending. ConfirmBinding takes that same scope lock, so a
// confirmation cannot land between the check and record. record must not
// acquire this scope lock again.
func (r *Repository) MutateUnbound(ctx context.Context, scope Scope, record func() error, historical ...func(Association) (bool, error)) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if record == nil {
		return ErrScope
	}
	release, err := r.lockScope(scope, false)
	if err != nil {
		return err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.cancelled(scope) {
		return ErrCancelled
	}
	body, ok, err := r.publishedBody(scope)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotPublished
	}
	isHistorical := func(Association) (bool, error) { return false, nil }
	for _, check := range historical {
		isHistorical = check
	}
	for _, name := range []string{fileBinding, fileBindingPending} {
		assoc, bound, err := r.readAssociation(scope, body.SnapshotDigest, name)
		if err != nil {
			return err
		}
		if !bound {
			continue
		}
		if !associationMatches(scope, body.SnapshotDigest, assoc) {
			return ErrCorrupt
		}
		ignore, err := isHistorical(assoc)
		if err != nil {
			return err
		}
		if !ignore {
			return ErrAssociationConflict
		}
	}
	return record()
}

// AssociationForDigest reads the published binding for a digest already taken
// from the staged job. It does not decrypt that job again. A cancelled scope
// fails closed.
func (r *Repository) AssociationForDigest(ctx context.Context, scope Scope, digest string) (Association, bool, error) {
	if err := r.available(); err != nil {
		return Association{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return Association{}, false, err
	}
	if err := checkScope(scope); err != nil {
		return Association{}, false, err
	}
	unlock, err := r.lockScope(scope, false)
	if err != nil {
		return Association{}, false, err
	}
	defer unlock()
	if r.cancelled(scope) {
		return Association{}, false, ErrCancelled
	}
	assoc, ok, err := r.readAssociation(scope, digest, fileBinding)
	if err != nil || !ok {
		return Association{}, false, err
	}
	if !associationMatches(scope, digest, assoc) {
		return Association{}, false, ErrCorrupt
	}
	if err := persistDir(r.scopePath(scope)); err != nil {
		return Association{}, false, err
	}
	return assoc, true, nil
}

// Association reads the published binding. ok is false when this scope has
// no binding. A cancelled scope fails closed.
func (r *Repository) Association(ctx context.Context, scope Scope) (Association, bool, error) {
	body, err := r.load(ctx, scope)
	if err != nil {
		return Association{}, false, err
	}
	unlock, err := r.lockScope(scope, false)
	if err != nil {
		return Association{}, false, err
	}
	defer unlock()
	assoc, ok, err := r.readAssociation(scope, body.SnapshotDigest, fileBinding)
	if err != nil || !ok {
		return Association{}, false, err
	}
	if !associationMatches(scope, body.SnapshotDigest, assoc) {
		return Association{}, false, ErrCorrupt
	}
	// The rename can be visible before its directory entry is durable. Sync
	// again before a caller records or returns this publication.
	if err := persistDir(r.scopePath(scope)); err != nil {
		return Association{}, false, err
	}
	return assoc, true, nil
}

// ConfirmBinding checks that revision is still current and publishes assoc as
// one operation. Lock order is the repository root, then the evidence-reference
// file, then the scope file. The root lock is released before phase runs, and
// the other two are held until phase returns. A reopened repository uses the
// same files. phase is called with AssociationPhaseIntent before publication
// and AssociationPhaseOutcome after the published file is durable. A published
// binding is not replaced when a later revision becomes current; only its
// outcome phase runs. Pending bytes are left in place when publication does
// not finish.
func (r *Repository) ConfirmBinding(ctx context.Context, scope Scope, reference, revision string, assoc Association, phase func(string, Association) error, takeover func(Association) error, authorizePublication func() error, historical ...func(Association) (bool, error)) (Association, error) {
	if err := r.available(); err != nil {
		return Association{}, err
	}
	if err := ctx.Err(); err != nil {
		return Association{}, err
	}
	if phase == nil || reference != assoc.EvidenceReference || revision != assoc.EvidenceRevision {
		return Association{}, ErrScope
	}
	if err := checkScope(scope); err != nil || !associationMatches(scope, assoc.ArchiveDigest, assoc) {
		return Association{}, ErrScope
	}
	if !validLabel(assoc.OperationID) || !validLabel(assoc.IntentAuditID) || !validLabel(assoc.OutcomeAuditID) {
		return Association{}, ErrScope
	}
	unlock, err := r.lockEvidenceAndScope(scope, reference)
	if err != nil {
		return Association{}, err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return Association{}, err
	}
	if r.cancelled(scope) {
		return Association{}, ErrCancelled
	}
	body, ok, err := r.publishedBody(scope)
	if err != nil {
		return Association{}, err
	}
	if !ok {
		return Association{}, ErrNotPublished
	}
	if body.SnapshotDigest != assoc.ArchiveDigest {
		return Association{}, ErrAssociationConflict
	}
	if body.Preview.ClaimedSourceSystem != assoc.SourceSystem || body.Preview.ClaimedSourceDatasetID != assoc.DatasetID {
		return Association{}, ErrSourceIdentityMismatch
	}
	published, publishedOK, err := r.readAssociation(scope, body.SnapshotDigest, fileBinding)
	if err != nil {
		return Association{}, err
	}
	isHistorical := func(Association) (bool, error) { return false, nil }
	for _, check := range historical {
		isHistorical = check
	}
	if publishedOK {
		ignore, err := isHistorical(published)
		if err != nil {
			return Association{}, err
		}
		publishedOK = !ignore
	}
	if publishedOK {
		if !sameBinding(published, assoc) || !validLabel(published.OperationID) || !validLabel(published.IntentAuditID) || !validLabel(published.OutcomeAuditID) {
			return Association{}, ErrAssociationConflict
		}
		if err := persistDir(r.scopePath(scope)); err != nil {
			return Association{}, err
		}
		if err := phase(AssociationPhaseOutcome, published); err != nil {
			return Association{}, err
		}
		return published, nil
	}
	current, currentOK, err := r.currentRevision(scope.Owner, reference)
	if err != nil {
		return Association{}, err
	}
	marker, hasMarker, err := r.readInstalling(scope.Owner, reference)
	if err != nil {
		return Association{}, err
	}
	if currentOK && hasMarker && marker.Revision == current {
		return Association{}, ErrNotPublished
	}
	pending, pendingOK, err := r.readAssociation(scope, body.SnapshotDigest, fileBindingPending)
	if err != nil && !errors.Is(err, ErrCorrupt) {
		return Association{}, err
	}
	if errors.Is(err, ErrCorrupt) {
		if err := r.discardPending(scope); err != nil {
			return Association{}, err
		}
		pendingOK = false
	}
	if pendingOK {
		ignore, err := isHistorical(pending)
		if err != nil {
			return Association{}, err
		}
		if ignore {
			if err := r.discardPending(scope); err != nil {
				return Association{}, err
			}
			pendingOK = false
		}
	}
	// This reference's pending operation is for a revision that is no longer
	// current. Record a terminal outcome, then drop the file. The intent row
	// is not rewritten. A pending operation for another reference stays put
	// and conflicts. A published binding was already returned above.
	if pendingOK && currentOK && pending.EvidenceReference == reference && pending.EvidenceRevision != current {
		if err := phase(AssociationPhaseAbandoned, pending); err != nil {
			return Association{}, err
		}
		if err := r.discardPending(scope); err != nil {
			return Association{}, err
		}
		pendingOK = false
	}
	if !currentOK || current != revision {
		return Association{}, ErrEvidenceNotCurrent
	}
	if authorizePublication != nil {
		if err := authorizePublication(); err != nil {
			return Association{}, err
		}
	}
	staged := assoc
	if pendingOK {
		// A different administrator resumes this pending operation only after
		// the caller explicitly authorizes that takeover for this job. The
		// stored administrator and intent stay as first written.
		if pending.AdministratorID != assoc.AdministratorID {
			if takeover == nil {
				return Association{}, ErrAssociationConflict
			}
			if err := takeover(pending); err != nil {
				return Association{}, err
			}
		}
		retry := assoc
		retry.AdministratorID = pending.AdministratorID
		if !sameBinding(pending, retry) || !validLabel(pending.OperationID) || !validLabel(pending.IntentAuditID) || !validLabel(pending.OutcomeAuditID) {
			return Association{}, ErrAssociationConflict
		}
		staged = pending
		if err := persistDir(r.scopePath(scope)); err != nil {
			return Association{}, err
		}
	} else {
		if takeover != nil {
			return Association{}, ErrAssociationConflict
		}
		if err := r.writePending(scope, staged); err != nil {
			return Association{}, err
		}
	}
	if err := phase(AssociationPhaseIntent, staged); err != nil {
		return Association{}, err
	}
	if err := beforeAssociationPublish(); err != nil {
		return Association{}, err
	}
	if authorizePublication != nil {
		if err := authorizePublication(); err != nil {
			return Association{}, err
		}
	}
	// The exact-job grant is checked again after any wait, using the pending
	// operation that will be published. A grant that lapsed does not publish.
	if takeover != nil && staged.AdministratorID != assoc.AdministratorID {
		if err := takeover(staged); err != nil {
			return Association{}, err
		}
	}
	if err := r.publishPending(scope, staged); err != nil {
		return Association{}, err
	}
	if err := phase(AssociationPhaseOutcome, staged); err != nil {
		return Association{}, err
	}
	return staged, nil
}

func (r *Repository) writePending(scope Scope, assoc Association) error {
	raw, err := json.Marshal(assoc)
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, associationAAD(scope, assoc.ArchiveDigest), raw)
	if err != nil {
		return err
	}
	// Install through a temporary name so a crash cannot leave a partial
	// binding.pending at the path recovery will read.
	return replaceSealed(r.scopePath(scope), r.root, fileBindingPending, sealed)
}

func (r *Repository) discardPending(scope Scope) error {
	dir := r.scopePath(scope)
	if err := removeIfExists(filepath.Join(dir, fileBindingPending)); err != nil {
		return err
	}
	if err := removeIfExists(filepath.Join(dir, fileBindingPending+stampPartialExt)); err != nil {
		return err
	}
	return persistDir(dir)
}

func (r *Repository) publishPending(scope Scope, assoc Association) error {
	dir := r.scopePath(scope)
	pending, ok, err := r.readAssociation(scope, assoc.ArchiveDigest, fileBindingPending)
	if err != nil {
		return err
	}
	if !ok || !sameBinding(pending, assoc) || pending.OperationID != assoc.OperationID {
		return ErrAssociationConflict
	}
	if err := os.Rename(filepath.Join(dir, fileBindingPending), filepath.Join(dir, fileBinding)); err != nil {
		return err
	}
	return persistDir(dir)
}

func (r *Repository) readAssociation(scope Scope, digest, name string) (Association, bool, error) {
	raw, ok, err := readSealed(r.key, associationAAD(scope, digest), filepath.Join(r.scopePath(scope), name))
	if err != nil || !ok {
		return Association{}, false, err
	}
	var assoc Association
	if json.Unmarshal(raw, &assoc) != nil {
		return Association{}, false, ErrCorrupt
	}
	return assoc, true, nil
}

func (r *Repository) currentRevision(firmID, reference string) (string, bool, error) {
	pointer, ok, err := r.readCurrent(firmID, reference)
	return pointer.Revision, ok, err
}

// Store superseded IDs with the current pointer so publishing a successor
// cannot lose the predecessor's identity if its evidence file goes missing.
type evidencePointer struct {
	Revision   string   `json:"revision"`
	Superseded []string `json:"superseded,omitempty"`
}

func (r *Repository) readCurrent(firmID, reference string) (evidencePointer, bool, error) {
	raw, ok, err := readSealed(r.key, currentAAD(firmID, reference), filepath.Join(r.evidenceDir(firmID, reference), fileCurrent))
	if err != nil || !ok {
		return evidencePointer{}, false, err
	}
	var pointer evidencePointer
	if json.Unmarshal(raw, &pointer) != nil || !validLabel(pointer.Revision) {
		return evidencePointer{}, false, ErrCorrupt
	}
	return pointer, true, nil
}

type acknowledgment struct {
	Revision string `json:"revision"`
	Digest   string `json:"digest"`
}

func evidenceDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func ackPath(dir, revision string) string {
	return filepath.Join(dir, fileAckPrefix+idHash(revision))
}

func acknowledgmentAAD(firmID, reference, revision string) []byte {
	return boundAAD("evidence-ack", firmID, reference, revision)
}

// readAcknowledgment reports the digest recorded when this revision became
// immutable. A damaged record fails closed. A missing record is not an
// acknowledgment.
func (r *Repository) readAcknowledgment(firmID, reference, revision string) (string, bool, error) {
	raw, ok, err := readSealed(r.key, acknowledgmentAAD(firmID, reference, revision), ackPath(r.evidenceDir(firmID, reference), revision))
	if err != nil || !ok {
		return "", false, err
	}
	var record acknowledgment
	if json.Unmarshal(raw, &record) != nil || record.Revision != revision || record.Digest == "" {
		return "", false, ErrCorrupt
	}
	return record.Digest, true, nil
}

// acknowledge writes one create-only record for this revision and syncs its
// directory before the current pointer may move. The sealed bytes are linked
// from a synced temporary file. A damaged or different final record is left
// in place. SaveEvidence holds the evidence-reference lock around this call,
// and Cleanup removes abandoned temporary files under that same lock.
func (r *Repository) acknowledge(evidence Evidence, raw []byte) error {
	dir := r.evidenceDir(evidence.FirmID, evidence.Reference)
	digest := evidenceDigest(raw)
	have, ok, err := r.readAcknowledgment(evidence.FirmID, evidence.Reference, evidence.Revision)
	if err != nil {
		return err
	}
	if ok {
		if have != digest {
			return ErrCorrupt
		}
		return persistDir(dir)
	}
	body, err := json.Marshal(acknowledgment{Revision: evidence.Revision, Digest: digest})
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, acknowledgmentAAD(evidence.FirmID, evidence.Reference, evidence.Revision), body)
	if err != nil {
		return err
	}
	path := ackPath(dir, evidence.Revision)
	if err := installSealed(dir, r.root, filepath.Base(path), sealed, os.Link); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		have, ok, err = r.readAcknowledgment(evidence.FirmID, evidence.Reference, evidence.Revision)
		if err != nil {
			return err
		}
		if !ok || have != digest {
			return ErrCorrupt
		}
		return persistDir(dir)
	}
	return nil
}

func (r *Repository) ensureRevision(evidence Evidence, raw []byte) error {
	dir := r.evidenceDir(evidence.FirmID, evidence.Reference)
	path := filepath.Join(dir, idHash(evidence.Revision))
	have, ok, err := readSealed(r.key, evidenceAAD(evidence.FirmID, evidence.Reference, evidence.Revision), path)
	if err != nil {
		return err
	}
	if ok {
		if !bytes.Equal(have, raw) {
			return ErrAssociationConflict
		}
		return persistDir(dir)
	}
	sealed, err := sealWith(r.key, evidenceAAD(evidence.FirmID, evidence.Reference, evidence.Revision), raw)
	if err != nil {
		return err
	}
	// A missing revision is installed by rename. A file that does not open is
	// left in place. A readable revision with different bytes remains a conflict.
	return replaceSealed(dir, r.root, idHash(evidence.Revision), sealed)
}

func (r *Repository) readInstalling(firmID, reference string) (installMarker, bool, error) {
	raw, ok, err := readSealed(r.key, installingAAD(firmID, reference), filepath.Join(r.evidenceDir(firmID, reference), fileInstalling))
	if err != nil || !ok {
		return installMarker{}, false, err
	}
	var marker installMarker
	if json.Unmarshal(raw, &marker) != nil || !validLabel(marker.Revision) {
		return installMarker{}, false, ErrCorrupt
	}
	return marker, true, nil
}

func (r *Repository) writeInstalling(firmID, reference, revision, replaces string) error {
	raw, err := json.Marshal(installMarker{Revision: revision, Replaces: replaces})
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, installingAAD(firmID, reference), raw)
	if err != nil {
		return err
	}
	return replaceSealed(r.evidenceDir(firmID, reference), r.root, fileInstalling, sealed)
}

func (r *Repository) clearInstalling(firmID, reference string) error {
	dir := r.evidenceDir(firmID, reference)
	if err := removeIfExists(filepath.Join(dir, fileInstalling)); err != nil {
		return err
	}
	return persistDir(dir)
}

func (r *Repository) advanceCurrent(evidence Evidence, pointer evidencePointer) error {
	if pointer.Revision != "" {
		pointer.Superseded = append(pointer.Superseded, pointer.Revision)
	}
	pointer.Revision = evidence.Revision
	raw, err := json.Marshal(pointer)
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, currentAAD(evidence.FirmID, evidence.Reference), raw)
	if err != nil {
		return err
	}
	return replaceSealed(r.evidenceDir(evidence.FirmID, evidence.Reference), r.root, fileCurrent, sealed)
}

func (r *Repository) profilePath(firmID, profileID string) string {
	return filepath.Join(r.root, dirProfiles, idHash(firmID), idHash(profileID))
}

func (r *Repository) evidenceDir(firmID, reference string) string {
	return filepath.Join(r.root, dirEvidence, idHash(firmID), idHash(reference))
}

type installMarker struct {
	Revision string `json:"revision"`
	Replaces string `json:"replaces,omitempty"`
}

func (r *Repository) lockEvidence(firmID, reference string) (func(), error) {
	releaseRoot, err := lockDir(r.root)
	if err != nil {
		return nil, err
	}
	rootHeld := true
	defer func() {
		if rootHeld {
			releaseRoot()
		}
	}()
	releaseEvidence, err := r.lockEvidenceFile(firmID, reference)
	if err != nil {
		return nil, err
	}
	rootHeld = false
	releaseRoot()
	return releaseEvidence, nil
}

// HoldEvidenceAndScope excludes evidence supersession and scope cancellation
// for one staged job. Lock order is the repository root, then the evidence
// reference, then the scope. Root is released before return so cleanup can
// take it and wait. The returned function releases the scope lock, then the
// evidence lock.
//
// Do not call this again, or Association, Projection, CurrentEvidenceRevision,
// Evidence, Profile, Cancel, or SaveEvidence, while the returned function has
// not run. Those methods take root or the same evidence and scope locks.
// ReadHeld does not lock; it is the read for a caller that already holds this
// exclusion.
func (r *Repository) HoldEvidenceAndScope(scope Scope, reference string) (func(), error) {
	if err := r.available(); err != nil {
		return nil, err
	}
	if !validLabel(reference) {
		return nil, ErrScope
	}
	return r.lockEvidenceAndScope(scope, reference)
}

// HoldOverlapEvidenceAndScope additionally excludes the previous core's evidence
// writer on the same volume. The root stays locked through commit to exclude
// profile registration by the previous core.
func (r *Repository) HoldOverlapEvidenceAndScope(scope Scope, reference string, peer *Repository) (func(), error) {
	if err := r.available(); err != nil {
		return nil, err
	}
	if !validLabel(reference) || peer == nil || peer.root != r.root || peer.installID == scope.Owner {
		return nil, ErrScope
	}
	return r.lockEvidenceAndScopePair(scope, reference, peer.installID)
}

// HeldEvidence reads a revision and its pointer without acquiring the root.
// The caller must already hold this repository's evidence exclusion.
func (r *Repository) HeldEvidence(reference, revision string) (Evidence, bool, string, error) {
	current, _, err := r.currentRevision(r.installID, reference)
	if err != nil {
		return Evidence{}, false, "", err
	}
	evidence, ok, err := r.readEvidence(r.installID, reference, revision)
	return evidence, ok, current, err
}

// HeldSource is the evidence pointer and staged approval visible to a caller
// that already holds HoldEvidenceAndScope. Projections are keyed by contact
// source id.
type HeldSource struct {
	Cancelled       bool
	CurrentRevision string
	CurrentOK       bool
	Association     Association
	AssociationOK   bool
	Approval        ContactApproval
	ApprovalOK      bool
	Projections     map[string][]byte
}

// ReadHeld reads that view without taking a lock.
func (r *Repository) ReadHeld(scope Scope, evidenceReference string) (HeldSource, error) {
	var out HeldSource
	if r.cancelled(scope) {
		out.Cancelled = true
		return out, nil
	}
	revision, ok, err := r.currentRevision(scope.Owner, evidenceReference)
	if err != nil {
		return HeldSource{}, err
	}
	out.CurrentRevision, out.CurrentOK = revision, ok
	body, published, err := r.publishedBody(scope)
	if err != nil {
		return HeldSource{}, err
	}
	if !published {
		return out, nil
	}
	assoc, assocOK, err := r.readAssociation(scope, body.SnapshotDigest, fileBinding)
	if err != nil {
		return HeldSource{}, err
	}
	if assocOK && !associationMatches(scope, body.SnapshotDigest, assoc) {
		return HeldSource{}, ErrCorrupt
	}
	out.Association, out.AssociationOK = assoc, assocOK
	approval, approvalOK, err := r.readContactApproval(scope, body.SnapshotDigest, fileContactApproval)
	if err != nil {
		return HeldSource{}, err
	}
	out.Approval, out.ApprovalOK = approval, approvalOK
	out.Projections = map[string][]byte{}
	for _, row := range body.Records {
		if row.Entity != "contacts" {
			continue
		}
		out.Projections[row.SourceID] = append([]byte(nil), row.Projection...)
	}
	return out, nil
}

// HeldImport is what a writer holding HoldEvidenceAndScope reads before it
// writes firm records from a staged upload: whether the scope is cancelled,
// the evidence reference's current revision, the published association, the
// evidence record that association names, and the staged archive.
//
// EvidenceOK is true only when the record at the association's revision
// decrypts and authenticates, names that firm, reference, and revision, and
// hashes to the digest acknowledged when the revision became immutable.
// Snapshot is a copy whose SHA-256 is SnapshotDigest.
type HeldImport struct {
	Cancelled       bool
	CurrentRevision string
	CurrentOK       bool
	Association     Association
	AssociationOK   bool
	Evidence        Evidence
	EvidenceOK      bool
	Snapshot        []byte
	SnapshotDigest  string
	Preview         Preview
}

// ReadHeldImport reads that view without taking a lock. The caller holds
// HoldEvidenceAndScope for scope and evidenceReference until its writes end,
// so cancellation, cleanup, and evidence supersession wait for them.
func (r *Repository) ReadHeldImport(scope Scope, evidenceReference string) (HeldImport, error) {
	var out HeldImport
	if err := r.available(); err != nil {
		return HeldImport{}, err
	}
	if checkScope(scope) != nil || !validLabel(evidenceReference) {
		return HeldImport{}, ErrScope
	}
	if r.cancelled(scope) {
		out.Cancelled = true
		return out, nil
	}
	revision, ok, err := r.currentRevision(scope.Owner, evidenceReference)
	if err != nil {
		return HeldImport{}, err
	}
	out.CurrentRevision, out.CurrentOK = revision, ok
	body, published, err := r.publishedBody(scope)
	if err != nil {
		return HeldImport{}, err
	}
	if !published {
		return out, nil
	}
	if len(body.Snapshot) == 0 || body.SnapshotDigest == "" {
		return HeldImport{}, ErrCorrupt
	}
	sum := sha256.Sum256(body.Snapshot)
	if hex.EncodeToString(sum[:]) != body.SnapshotDigest {
		return HeldImport{}, ErrCorrupt
	}
	out.Snapshot, out.SnapshotDigest = append([]byte(nil), body.Snapshot...), body.SnapshotDigest
	out.Preview = body.Preview
	assoc, assocOK, err := r.readAssociation(scope, body.SnapshotDigest, fileBinding)
	if err != nil {
		return HeldImport{}, err
	}
	if !assocOK {
		return out, nil
	}
	if !associationMatches(scope, body.SnapshotDigest, assoc) || assoc.EvidenceReference != evidenceReference {
		return HeldImport{}, ErrCorrupt
	}
	out.Association, out.AssociationOK = assoc, true
	evidence, evidenceOK, err := r.heldEvidence(scope.Owner, evidenceReference, assoc.EvidenceRevision)
	if err != nil {
		return HeldImport{}, err
	}
	out.Evidence, out.EvidenceOK = evidence, evidenceOK
	return out, nil
}

// heldEvidence reads one evidence revision and checks it against its
// acknowledgment. A missing record or acknowledgment is not evidence; a record
// that does not match is corrupt.
func (r *Repository) heldEvidence(firmID, reference, revision string) (Evidence, bool, error) {
	if !validLabel(revision) {
		return Evidence{}, false, ErrCorrupt
	}
	raw, ok, err := readSealed(r.key, evidenceAAD(firmID, reference, revision), filepath.Join(r.evidenceDir(firmID, reference), idHash(revision)))
	if err != nil || !ok {
		return Evidence{}, false, err
	}
	digest, acked, err := r.readAcknowledgment(firmID, reference, revision)
	if err != nil || !acked {
		return Evidence{}, false, err
	}
	if digest != evidenceDigest(raw) {
		return Evidence{}, false, ErrCorrupt
	}
	var evidence Evidence
	if json.Unmarshal(raw, &evidence) != nil || evidence.FirmID != firmID || evidence.Reference != reference || evidence.Revision != revision {
		return Evidence{}, false, ErrCorrupt
	}
	return evidence, true, nil
}

func (r *Repository) lockEvidenceAndScope(scope Scope, reference string) (func(), error) {
	return r.lockEvidenceAndScopePair(scope, reference, "")
}

func (r *Repository) lockEvidenceAndScopePair(scope Scope, reference, peerID string) (func(), error) {
	// Root precedes the evidence and scope locks. An overlap commit keeps
	// root held to exclude profile registrations by older processes.
	releaseRoot, err := lockDir(r.root)
	if err != nil {
		return nil, err
	}
	rootHeld := true
	defer func() {
		if rootHeld {
			releaseRoot()
		}
	}()
	releaseEvidence, err := r.lockEvidenceFile(scope.Owner, reference)
	if err != nil {
		return nil, err
	}
	heldEvidence := true
	defer func() {
		if heldEvidence {
			releaseEvidence()
		}
	}()
	releasePeer := func() {}
	if peerID != "" {
		releasePeer, err = r.lockEvidenceFile(peerID, reference)
		if err != nil {
			return nil, err
		}
		defer func() {
			if heldEvidence {
				releasePeer()
			}
		}()
	}
	locks := filepath.Join(r.root, scopeLockDir)
	if err := mkdirDurable(locks, r.root); err != nil {
		return nil, err
	}
	releaseScope, err := lockFile(r.scopeLockPath(scope))
	if err != nil {
		return nil, err
	}
	if err := persistDir(locks); err != nil {
		releaseScope()
		return nil, err
	}
	if _, err := os.Stat(r.scopePath(scope)); err != nil {
		releaseScope()
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotPublished
		}
		return nil, err
	}
	rootHeld = false
	if peerID == "" {
		releaseRoot()
		releaseRoot = func() {}
	}
	heldEvidence = false
	return func() {
		releaseScope()
		releasePeer()
		releaseEvidence()
		releaseRoot()
	}, nil
}

func (r *Repository) lockEvidenceFile(firmID, reference string) (func(), error) {
	locks := filepath.Join(r.root, scopeLockDir)
	if err := mkdirDurable(locks, r.root); err != nil {
		return nil, err
	}
	release, err := lockFile(r.evidenceLockPath(firmID, reference))
	if err != nil {
		return nil, err
	}
	if err := persistDir(locks); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (r *Repository) evidenceLockPath(firmID, reference string) string {
	return r.evidenceLockFromHashes(idHash(firmID), idHash(reference))
}

func (r *Repository) evidenceLockFromHashes(firmHash, referenceHash string) string {
	return filepath.Join(r.root, scopeLockDir, evidenceLockPrefix+firmHash+"-"+referenceHash)
}

func associationMatches(scope Scope, digest string, assoc Association) bool {
	return assoc.FirmID == scope.Owner && assoc.JobID == scope.Job && assoc.ArchiveDigest == digest &&
		validLabel(assoc.ProfileID) && validLabel(assoc.Namespace) && validLabel(assoc.SourceSystem) &&
		validLabel(assoc.DatasetID) && validLabel(assoc.EvidenceReference) && validLabel(assoc.EvidenceRevision) &&
		validLabel(assoc.AdministratorID) && validLabel(digest)
}

func sameBinding(a, b Association) bool {
	a.OperationID, a.IntentAuditID, a.OutcomeAuditID = "", "", ""
	b.OperationID, b.IntentAuditID, b.OutcomeAuditID = "", "", ""
	return a == b
}

func validEvidence(evidence Evidence) bool {
	if len(evidence.Payload) > 1<<20 {
		return false
	}
	return validLabel(evidence.FirmID) && validLabel(evidence.Reference) && validLabel(evidence.Revision) &&
		validLabel(evidence.Namespace) && validLabel(evidence.SourceSystem) && validLabel(evidence.DatasetID)
}

func validLabel(value string) bool {
	if value == "" || len(value) > 1<<8 || strings.TrimSpace(value) != value || strings.Contains(value, "\x00") {
		return false
	}
	return true
}

func profileAAD(firmID, profileID string) []byte {
	return boundAAD("profile", firmID, profileID)
}

func evidenceAAD(firmID, reference, revision string) []byte {
	return boundAAD("evidence", firmID, reference, revision)
}

func currentAAD(firmID, reference string) []byte {
	return boundAAD("evidence-current", firmID, reference)
}

func installingAAD(firmID, reference string) []byte {
	return boundAAD("evidence-installing", firmID, reference)
}

func associationAAD(scope Scope, digest string) []byte {
	return boundAAD("association", scope.Owner, scope.Job, digest)
}

func boundAAD(kind string, parts ...string) []byte {
	out := append([]byte(nil), "togavsu/portable-import/"+kind+"/v1"...)
	for _, part := range parts {
		out = append(out, prefixed(part)...)
	}
	return out
}

func idHash(parts ...string) string {
	return scopeDigest(Scope{Owner: strings.Join(parts, "\x00"), Job: "portable-import-label"})
}

func readSealed(key, aad []byte, path string) ([]byte, bool, error) {
	blob, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	plain, err := openWith(key, aad, blob)
	if err != nil {
		return nil, false, err
	}
	return plain, true, nil
}

// prepareBindingDirectory syncs dir and every existing ancestor through the
// repository root before a profile or evidence install can be acknowledged.
// The walk stops at the repository root.
func (r *Repository) prepareBindingDirectory(dir string) error {
	return mkdirDurable(dir, r.root)
}

// replaceSealed installs sealed bytes by writing a synced temporary file and
// renaming it into place. A readable different immutable record is rejected by
// the caller before this runs. Temporary files end in .partial and Cleanup
// removes those older than the caller's cutoff.
func replaceSealed(dir, bound, name string, sealed []byte) error {
	return installSealed(dir, bound, name, sealed, os.Rename)
}

func installSealed(dir, bound, name string, sealed []byte, publish func(string, string) error) error {
	if err := mkdirDurable(dir, bound); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	tmp := path + stampPartialExt
	if err := removeIfExists(tmp); err != nil {
		return err
	}
	if err := durableWrite(tmp, sealed); err != nil {
		return err
	}
	if err := beforeSealRename(path); err != nil {
		return err
	}
	if err := publish(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := removeIfExists(tmp); err != nil {
		return err
	}
	return persistDir(dir)
}
