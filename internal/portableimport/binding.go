package portableimport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	fileBinding        = "binding"
	fileBindingPending = "binding.pending"
	dirEvidence        = "evidence"
	dirProfiles        = "profiles"
	fileCurrent        = "current"
)

// ErrAssociationConflict means a stored association or evidence revision
// differs from the one being written. The stored bytes are left unchanged.
var ErrAssociationConflict = errors.New("portable import association conflicts")

// ErrEvidenceNotCurrent means this evidence revision is not the current one.
// The current pointer is left unchanged.
var ErrEvidenceNotCurrent = errors.New("portable import evidence is not current")

// Profile is one destination import profile. It names the firm and the
// evidence namespace it can accept. It is not a source-system claim.
type Profile struct {
	FirmID    string `json:"firm_id"`
	ID        string `json:"id"`
	Namespace string `json:"namespace"`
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
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validLabel(profile.FirmID) || !validLabel(profile.ID) || !validLabel(profile.Namespace) {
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
	have, ok, err := readSealed(r.key, profileAAD(profile.FirmID, profile.ID), path)
	if err != nil {
		return err
	}
	if ok {
		if !bytes.Equal(have, raw) {
			return ErrAssociationConflict
		}
		return nil
	}
	return createSealed(filepath.Dir(path), filepath.Base(path), sealed)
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

// SaveEvidence stores one immutable revision and, when this write is new or
// already current, points the reference at it. Saving an older revision does
// not move that pointer.
func (r *Repository) SaveEvidence(ctx context.Context, evidence Evidence) error {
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
	unlock, err := lockDir(r.root)
	if err != nil {
		return err
	}
	defer unlock()
	dir := r.evidenceDir(evidence.FirmID, evidence.Reference)
	name := idHash(evidence.Revision)
	aad := evidenceAAD(evidence.FirmID, evidence.Reference, evidence.Revision)
	have, ok, err := readSealed(r.key, aad, filepath.Join(dir, name))
	if err != nil {
		return err
	}
	wroteNew := false
	if ok {
		if !bytes.Equal(have, raw) {
			return ErrAssociationConflict
		}
	} else {
		sealed, err := sealWith(r.key, aad, raw)
		if err != nil {
			return err
		}
		if err := createSealed(dir, name, sealed); err != nil {
			return err
		}
		wroteNew = true
	}
	current, hasCurrent, err := r.currentRevision(evidence.FirmID, evidence.Reference)
	if err != nil {
		return err
	}
	if hasCurrent && current != evidence.Revision && !wroteNew {
		return ErrEvidenceNotCurrent
	}
	return r.writeCurrent(evidence.FirmID, evidence.Reference, evidence.Revision)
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
	return assoc, true, nil
}

// StageAssociation writes a pending binding for the published digest. An
// equal published or pending binding is left in place. A different one conflicts.
func (r *Repository) StageAssociation(ctx context.Context, scope Scope, assoc Association) error {
	return r.withAssociation(ctx, scope, assoc, func(dir, digest string) error {
		published, ok, err := r.readAssociation(scope, digest, fileBinding)
		if err != nil {
			return err
		}
		if ok {
			if !sameAssociation(published, assoc) {
				return ErrAssociationConflict
			}
			return nil
		}
		pending, ok, err := r.readAssociation(scope, digest, fileBindingPending)
		if err != nil {
			return err
		}
		if ok {
			if !sameAssociation(pending, assoc) {
				return ErrAssociationConflict
			}
			return nil
		}
		raw, err := json.Marshal(assoc)
		if err != nil {
			return ErrCorrupt
		}
		sealed, err := sealWith(r.key, associationAAD(scope, digest), raw)
		if err != nil {
			return err
		}
		return createSealed(dir, fileBindingPending, sealed)
	})
}

// PublishAssociation makes a matching pending binding the published one.
// Publishing the same binding again succeeds and does not replace it.
func (r *Repository) PublishAssociation(ctx context.Context, scope Scope, assoc Association) error {
	return r.withAssociation(ctx, scope, assoc, func(dir, digest string) error {
		published, ok, err := r.readAssociation(scope, digest, fileBinding)
		if err != nil {
			return err
		}
		if ok {
			if !sameAssociation(published, assoc) {
				return ErrAssociationConflict
			}
			pending, pendingOK, err := r.readAssociation(scope, digest, fileBindingPending)
			if err != nil {
				return err
			}
			if pendingOK && !sameAssociation(pending, assoc) {
				return ErrAssociationConflict
			}
			if pendingOK {
				if err := removeIfExists(filepath.Join(dir, fileBindingPending)); err != nil {
					return err
				}
			}
			return persistDir(dir)
		}
		pending, ok, err := r.readAssociation(scope, digest, fileBindingPending)
		if err != nil {
			return err
		}
		if !ok || !sameAssociation(pending, assoc) {
			return ErrAssociationConflict
		}
		if err := os.Rename(filepath.Join(dir, fileBindingPending), filepath.Join(dir, fileBinding)); err != nil {
			return err
		}
		return persistDir(dir)
	})
}

// DropStagedAssociation removes a pending binding only when it matches.
// A different pending binding is left in place and reported as a conflict.
func (r *Repository) DropStagedAssociation(ctx context.Context, scope Scope, assoc Association) error {
	return r.withAssociation(ctx, scope, assoc, func(dir, digest string) error {
		pending, ok, err := r.readAssociation(scope, digest, fileBindingPending)
		if err != nil || !ok {
			return err
		}
		if !sameAssociation(pending, assoc) {
			return ErrAssociationConflict
		}
		if err := removeIfExists(filepath.Join(dir, fileBindingPending)); err != nil {
			return err
		}
		return persistDir(dir)
	})
}

func (r *Repository) withAssociation(ctx context.Context, scope Scope, assoc Association, fn func(dir, digest string) error) error {
	if err := r.available(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkScope(scope); err != nil || !associationMatches(scope, assoc.ArchiveDigest, assoc) {
		return ErrScope
	}
	unlock, err := r.lockScope(scope, false)
	if err != nil {
		return err
	}
	defer unlock()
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
	if body.SnapshotDigest != assoc.ArchiveDigest {
		return ErrAssociationConflict
	}
	return fn(r.scopePath(scope), body.SnapshotDigest)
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
	raw, ok, err := readSealed(r.key, currentAAD(firmID, reference), filepath.Join(r.evidenceDir(firmID, reference), fileCurrent))
	if err != nil || !ok {
		return "", false, err
	}
	var pointer struct {
		Revision string `json:"revision"`
	}
	if json.Unmarshal(raw, &pointer) != nil || !validLabel(pointer.Revision) {
		return "", false, ErrCorrupt
	}
	return pointer.Revision, true, nil
}

func (r *Repository) writeCurrent(firmID, reference, revision string) error {
	raw, err := json.Marshal(struct {
		Revision string `json:"revision"`
	}{Revision: revision})
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, currentAAD(firmID, reference), raw)
	if err != nil {
		return err
	}
	return replaceSealed(r.evidenceDir(firmID, reference), fileCurrent, sealed)
}

func (r *Repository) profilePath(firmID, profileID string) string {
	return filepath.Join(r.root, dirProfiles, idHash(firmID), idHash(profileID))
}

func (r *Repository) evidenceDir(firmID, reference string) string {
	return filepath.Join(r.root, dirEvidence, idHash(firmID), idHash(reference))
}

func associationMatches(scope Scope, digest string, assoc Association) bool {
	return assoc.FirmID == scope.Owner && assoc.JobID == scope.Job && assoc.ArchiveDigest == digest &&
		validLabel(assoc.ProfileID) && validLabel(assoc.Namespace) && validLabel(assoc.SourceSystem) &&
		validLabel(assoc.DatasetID) && validLabel(assoc.EvidenceReference) && validLabel(assoc.EvidenceRevision) &&
		validLabel(assoc.AdministratorID) && validLabel(digest)
}

func sameAssociation(a, b Association) bool {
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

func createSealed(dir, name string, sealed []byte) error {
	if err := mkdirDurable(dir); err != nil {
		return err
	}
	if err := durableWrite(filepath.Join(dir, name), sealed); err != nil {
		return err
	}
	return persistDir(dir)
}

func replaceSealed(dir, name string, sealed []byte) error {
	if err := mkdirDurable(dir); err != nil {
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
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return persistDir(dir)
}
