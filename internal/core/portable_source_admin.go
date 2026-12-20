package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
)

const (
	sourceIntakeField = "source_intake"
	sourceReviewField = "source_reviewed"
	sourcePayloadMax  = 1 << 20
	sourceLabelMax    = 1 << 8
)

// sourceMarkerGate runs after the upload exclusion is held and before a new
// intake marker is published. Tests use it to pause that gap. It must not
// acquire the upload or scope locks.
var sourceMarkerGate = func() {}

// sourceConfirmGate runs after confirmation holds the upload exclusion and
// before the association is published. Tests use it to pause that gap.
var sourceConfirmGate = func() {}

type sourceIntake struct {
	profile   string
	reference string
	revision  string
}

// SaveSourceEvidence stores one independent profile and evidence revision for
// the authenticated installation and this upload. Client flags, digests, and
// archive metadata are not read.
func (a *portableReviewAdmin) SaveSourceEvidence(r *http.Request, p domain.Principal, job string) error {
	a = a.forJob(r.Context(), p, job)
	scope, install, err := a.readySource(r, p, job)
	if err != nil {
		return err
	}
	if err := r.ParseForm(); err != nil {
		return sourceReadError(err)
	}
	release, err := a.lockUpload(r.Context(), scope)
	if err != nil {
		return err
	}
	defer release()
	releaseEvidence, err := a.lockOverlapEvidence(r.Context())
	if err != nil {
		return err
	}
	defer releaseEvidence()
	r = r.WithContext(context.WithValue(r.Context(), portableRegistrationLockKey{}, a.app.Pool))
	if err := a.refuseBoundIntake(r.Context(), p, install, job); err != nil {
		return err
	}
	if err := a.reconcileObsoleteBinding(r.Context(), p, scope); err != nil {
		return err
	}
	marker, hasMarker, err := a.readIntake(r.Context(), scope)
	if err != nil {
		return sourceAuditError()
	}
	if !hasMarker {
		in, fields, err := readInitialIntake(r)
		if err != nil {
			return err
		}
		if err := a.registerIntake(r.Context(), p, install, fields); err != nil {
			return err
		}
		// The upload mutex is held and the scope lock is not. A competing
		// review or confirmation can take the scope lock only after it
		// acquires this mutex.
		sourceMarkerGate()
		return a.publishUnbound(r.Context(), scope, p, portableimport.SourceIntakeMarker, sourceIntakeField, in.profile+"\n"+in.reference+"\n"+in.revision)
	}
	if sourceFormHasIdentity(r) {
		_, fields, err := readInitialIntake(r)
		if err != nil {
			return err
		}
		if fields.profile != marker.profile || fields.reference != marker.reference || fields.revision != marker.revision {
			return sourceConflict()
		}
		return a.sameIntake(r.Context(), p, install, marker, fields)
	}
	return a.saveNewerRevision(r, p, scope, install, marker)
}

// ReviewSourceEvidence records the explicit human review of the stored evidence.
// The archive digest and payload digest come from the encrypted store.
func (a *portableReviewAdmin) ReviewSourceEvidence(r *http.Request, p domain.Principal, job string) error {
	a = a.forJob(r.Context(), p, job)
	scope, install, err := a.readySource(r, p, job)
	if err != nil {
		return err
	}
	release, err := a.lockUpload(r.Context(), scope)
	if err != nil {
		return err
	}
	defer release()
	releaseEvidence, err := a.lockOverlapEvidence(r.Context())
	if err != nil {
		return err
	}
	defer releaseEvidence()
	r = r.WithContext(context.WithValue(r.Context(), portableRegistrationLockKey{}, a.app.Pool))
	marker, evidence, profile, digest, err := a.currentEvidence(r.Context(), scope, install)
	if err != nil {
		return err
	}
	if r.PostFormValue("evidence_revision") != marker.revision {
		return sourceStale()
	}
	if err := a.checkSourceEvidence(r.Context(), marker.profile, marker.reference, marker.revision); err != nil {
		return err
	}
	sum := sha256.Sum256(evidence.Payload)
	review := portablesource.EvidenceReview{
		FirmID: install, ProfileID: profile.ID, JobID: job, ArchiveSHA256: digest,
		Reference: evidence.Reference, Revision: evidence.Revision,
		Namespace: evidence.Namespace, SourceSystem: evidence.SourceSystem, DatasetID: evidence.DatasetID,
		PayloadSHA256: hex.EncodeToString(sum[:]),
	}
	if err := a.source().RecordEvidenceReview(r.Context(), p, review); err != nil {
		return sourceFailure(err)
	}
	if marker.revision != evidence.Revision {
		return sourceAuditError()
	}
	return a.publishUnbound(r.Context(), scope, p, portableimport.SourceReviewMarker, sourceReviewField, evidence.Revision)
}

// ConfirmSourceEvidence binds the reviewed evidence to this exact upload.
// A successful return is checked again before the notice is shown.
func (a *portableReviewAdmin) ConfirmSourceEvidence(r *http.Request, p domain.Principal, job string) error {
	a = a.forJob(r.Context(), p, job)
	scope, install, err := a.readySource(r, p, job)
	if err != nil {
		return err
	}
	release, err := a.lockUpload(r.Context(), scope)
	if err != nil {
		return err
	}
	defer release()
	releaseEvidence, err := a.lockOverlapEvidence(r.Context())
	if err != nil {
		return err
	}
	defer releaseEvidence()
	r = r.WithContext(context.WithValue(r.Context(), portableRegistrationLockKey{}, a.app.Pool))
	sourceConfirmGate()
	if err := a.reconcileObsoleteBinding(r.Context(), p, scope); err != nil {
		return err
	}
	marker, hasMarker, err := a.readIntake(r.Context(), scope)
	if err != nil {
		return sourceAuditError()
	}
	if !hasMarker || a.evidenceText(r.Context(), install, marker) == "" {
		return sourceUnavailable()
	}
	if r.PostFormValue("evidence_revision") != marker.revision {
		return sourceStale()
	}
	if err := a.checkSourceEvidence(r.Context(), marker.profile, marker.reference, marker.revision); err != nil {
		return err
	}
	binding, err := a.source().Confirm(r.Context(), p, portablesource.Confirmation{
		FirmID: install, ProfileID: marker.profile, JobID: job,
		EvidenceReference: marker.reference, EvidenceRevision: marker.revision,
	})
	if err != nil {
		return sourceFailure(err)
	}
	if !confirmedBinding(binding, install, job, marker) {
		return sourceAuditError()
	}
	return nil
}

// The upload and shared evidence locks are held across reconciliation and
// the remaining intake or confirmation work.
func (a *portableReviewAdmin) reconcileObsoleteBinding(ctx context.Context, p domain.Principal, scope portableimport.Scope) error {
	if a.app.Pool == nil {
		return nil
	}
	err := a.repo().ReconcilePendingBinding(ctx, scope, func(pending portableimport.Association) (bool, error) {
		history, err := a.readEvidenceHistory(ctx, pending.EvidenceReference)
		if err != nil || !history.stale(pending.EvidenceRevision) {
			return false, err
		}
		heads := history.heads()
		if len(heads) == 0 || history.stale(heads[0]) {
			return false, nil
		}
		return a.source().AbandonObsoleteBinding(ctx, p, pending)
	})
	if err != nil {
		return sourceFailure(err)
	}
	return nil
}

func (a *portableReviewAdmin) readySource(r *http.Request, p domain.Principal, job string) (portableimport.Scope, string, error) {
	if err := reviewAdmin(p); err != nil {
		return portableimport.Scope{}, "", err
	}
	if a.source() == nil {
		return portableimport.Scope{}, "", reviewUnavailable()
	}
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok {
		return portableimport.Scope{}, "", reviewUnavailable()
	}
	if !a.installOwned(scope) {
		return portableimport.Scope{}, "", sourceEarlier()
	}
	return scope, scope.Owner, nil
}

func (a *portableReviewAdmin) source() *portablesource.Service {
	if a == nil || a.app == nil {
		return nil
	}
	return a.app.PortableSource()
}

func (a *portableReviewAdmin) decorateSource(ctx context.Context, p domain.Principal, scope portableimport.Scope, page dashboard.PortableReviewPage) dashboard.PortableReviewPage {
	if a.source() == nil {
		return page
	}
	binding, bound, err := a.recallClosed(ctx, p, scope.Owner, page.Job)
	if err != nil {
		if errors.Is(err, errBoundOpen) {
			page.Unavailable = true
			page.Staged = false
			page.EvidenceState = ""
			page.EvidencePayload = ""
		}
		return page
	}
	if bound {
		page.EvidenceState = dashboard.PortableEvidenceConfirmed
		page.SourceBinding = "associated"
		page.Authorization = "not_evaluated"
		page.CommitAllowed = false
		page.EvidencePayload = a.evidenceTextFor(ctx, scope.Owner, binding.EvidenceReference, binding.EvidenceRevision)
		return page
	}
	marker, hasMarker, err := a.readIntake(ctx, scope)
	if err != nil || !hasMarker {
		if err != nil {
			return page
		}
		page.EvidenceState = dashboard.PortableEvidenceMissing
		return page
	}
	stale, staleErr := a.evidenceStale(ctx, scope.Owner, marker)
	if staleErr != nil {
		return page
	}
	if stale {
		page.EvidenceState = dashboard.PortableEvidenceStale
		return page
	}
	if err := a.checkSourceEvidence(ctx, marker.profile, marker.reference, marker.revision); err != nil {
		page.EvidenceState = dashboard.PortableEvidenceMissing
		return page
	}
	_, evidence, profile, digest, err := a.currentEvidence(ctx, scope, scope.Owner)
	if err != nil {
		return page
	}
	page.EvidencePayload = string(evidence.Payload)
	page.EvidenceRevision = marker.revision
	page.EvidenceState = dashboard.PortableEvidenceStored
	if reviewed, ok := a.reviewRecorded(ctx, scope, marker.revision); ok && reviewed &&
		a.source().HasActiveEvidenceReview(ctx, p, evidence, profile.ID, scope.Job, digest) {
		page.EvidenceState = dashboard.PortableEvidenceReviewed
	}

	return page
}

func (a *portableReviewAdmin) recallClosed(ctx context.Context, p domain.Principal, install, job string) (portablesource.Binding, bool, error) {
	binding, err := a.source().Recall(ctx, p, install, job)
	if errors.Is(err, portablesource.ErrUnavailable) {
		return portablesource.Binding{}, false, nil
	}
	if err != nil {
		return portablesource.Binding{}, false, err
	}
	if binding.FirmID != install || binding.JobID != job || binding.SourceBinding != "associated" {
		return portablesource.Binding{}, false, nil
	}
	if binding.CommitAllowed || !noDomainWrites(binding.DomainWrites) || binding.Authorization != "not_evaluated" {
		return portablesource.Binding{}, false, errBoundOpen
	}
	return binding, true, nil
}

func (a *portableReviewAdmin) refuseBoundIntake(ctx context.Context, p domain.Principal, install, job string) error {
	_, bound, err := a.recallClosed(ctx, p, install, job)
	if err != nil {
		return sourceAuditError()
	}
	if bound {
		return sourceConflict()
	}
	return nil
}

func (a *portableReviewAdmin) saveNewerRevision(r *http.Request, p domain.Principal, scope portableimport.Scope, install string, marker sourceIntake) error {
	revision := r.PostFormValue("evidence_revision")
	payload := []byte(r.PostFormValue("evidence_payload"))
	if !sourceLabel(revision) || revision == marker.revision || !displayableEvidence(payload) {
		return sourceRejected()
	}
	if len(payload) > sourcePayloadMax {
		return sourceTooLarge()
	}
	if err := a.refuseBoundIntake(r.Context(), p, install, scope.Job); err != nil {
		return err
	}
	stale, err := a.evidenceStale(r.Context(), install, marker)
	if err != nil {
		return sourceAuditError()
	}
	if !stale {
		return sourceConflict()
	}
	profile, ok, err := a.repo().Profile(r.Context(), install, marker.profile)
	if err != nil || !ok {
		return sourceUnavailable()
	}
	evidence := portableimport.Evidence{
		FirmID: install, Reference: marker.reference, Revision: revision,
		Namespace: profile.Namespace, SourceSystem: profile.SourceSystem, DatasetID: profile.DatasetID,
		Payload: payload,
	}
	if err := a.checkEvidencePublication(r.Context(), evidence, false); err != nil {
		return err
	}
	if err := a.source().RegisterEvidence(r.Context(), p, evidence); err != nil {
		return sourceFailure(err)
	}
	if scope.Job != r.PathValue("job") {
		return sourceAuditError()
	}
	return a.publishUnbound(r.Context(), scope, p, portableimport.SourceIntakeMarker, sourceIntakeField, marker.profile+"\n"+marker.reference+"\n"+revision)
}

// publishUnbound writes a private marker only while the scope lock shows that
// this upload is still unbound. The caller already holds the upload exclusion
// and must not take it again. The scope lock is acquired only inside
// WriteSourceMarker and released before this function returns.
func (a *portableReviewAdmin) publishUnbound(ctx context.Context, scope portableimport.Scope, p domain.Principal, marker portableimport.SourceMarker, field, value string) error {
	err := a.repo().WriteSourceMarker(ctx, scope, marker, []byte(value), func() error {
		return a.writeMarker(ctx, p, scope.Job, field)
	}, func(assoc portableimport.Association) (bool, error) {
		return a.source().BindingNeedsConfirmation(ctx, assoc)
	})
	if errors.Is(err, portableimport.ErrAssociationConflict) {
		return sourceConflict()
	}
	if errors.Is(err, portableimport.ErrNotPublished) || errors.Is(err, portableimport.ErrCancelled) || errors.Is(err, portableimport.ErrScope) {
		return sourceUnavailable()
	}
	if err != nil {
		return sourceAuditError()
	}
	return nil
}

func (a *portableReviewAdmin) registerIntake(ctx context.Context, p domain.Principal, install string, in intakeFields) error {
	profile := portableimport.Profile{
		FirmID: install, ID: in.profile, Namespace: in.namespace,
		SourceSystem: in.system, DatasetID: in.dataset,
	}
	evidence := portableimport.Evidence{
		FirmID: install, Reference: in.reference, Revision: in.revision,
		Namespace: in.namespace, SourceSystem: in.system, DatasetID: in.dataset,
		Payload: in.payload,
	}
	if err := a.checkEvidencePublication(ctx, evidence, false); err != nil {
		return err
	}
	if err := a.checkRegisteredProfile(ctx, profile, false); err != nil {
		return err
	}
	if err := a.recoverLegacyRegistration(ctx, &profile, &evidence); err != nil {
		if errors.Is(err, errLegacyRegistrationProof) {
			return domain.Invalid("source", "Re-enter a previously registered source profile or its original evidence to reconnect this staging volume.")
		}
		return sourceFailure(err)
	}
	if err := a.source().RegisterProfile(ctx, p, profile); err != nil {
		return sourceFailure(err)
	}
	if err := a.source().RegisterEvidence(ctx, p, evidence); err != nil {
		return sourceFailure(err)
	}
	return nil
}

// mirrorEvidenceRegistration advances the previous core's local pointer before
// publishing on the primary repository. The caller holds the shared exclusion.
func (a *portableReviewAdmin) mirrorEvidenceRegistration(ctx context.Context, p domain.Principal, evidence portableimport.Evidence, predecessors []string, pending map[string]string) error {
	namespaces, err := portableAuditNamespaces(ctx, a.app.Pool)
	if err != nil {
		return err
	}
	for _, namespace := range namespaces {
		entity := portablesource.EvidenceRegistrationAuditEntityID(namespace, evidence.Reference)
		previous, retry := pending[string(entity)]
		if namespace == evidence.FirmID || !retry {
			continue
		}
		repo, err := a.repo().WithInstallationID(namespace)
		if err != nil {
			return err
		}
		mirrored := evidence
		mirrored.FirmID = namespace
		if err := a.restorePendingEvidence(ctx, repo, mirrored); err != nil {
			return err
		}
		if err := a.publishMirroredEvidence(ctx, p, repo, mirrored, portablesource.EvidenceRegistrationHistory{RetryPrevious: &previous}); err != nil {
			return err
		}
	}
	var current string
	if err := a.app.Pool.QueryRowContext(ctx, `SELECT installation_id FROM core.portable_installation_identity WHERE singleton`).Scan(&current); err != nil {
		return portablesource.ErrUnavailable
	}
	if current != evidence.FirmID {
		// A job staged before adoption still uses its temporary namespace.
		// Restore the proven current namespace's copy if its audit already
		// binds these bytes. Do not publish new revisions on its behalf.
		evidence.FirmID = current
		entity := portablesource.EvidenceRegistrationAuditEntityID(current, evidence.Reference)
		if _, reconciled := pending[string(entity)]; reconciled {
			return nil
		}
		matched, err := a.matchesLegacyEvidencePublication(ctx, evidence)
		if err != nil || !matched {
			return err
		}
		repo, err := a.repo().WithInstallationID(current)
		if err != nil {
			return err
		}
		return a.publishMirroredEvidence(ctx, p, repo, evidence, portablesource.EvidenceRegistrationHistory{})
	}
	peer := a.overlapPeer()
	if peer == nil || peer.InstallationID() == evidence.FirmID {
		return nil
	}
	owned, err := a.hasPeerEvidenceAudit(ctx, peer.InstallationID(), evidence.Reference)
	if err != nil {
		return portablesource.ErrUnavailable
	}
	if !owned {
		return nil
	}
	evidence.FirmID = peer.InstallationID()
	peerEntity := portablesource.EvidenceRegistrationAuditEntityID(evidence.FirmID, evidence.Reference)
	if _, reconciled := pending[string(peerEntity)]; reconciled {
		return nil
	}
	return a.publishMirroredEvidence(ctx, p, peer, evidence, portablesource.EvidenceRegistrationHistory{Predecessors: predecessors})
}

func (a *portableReviewAdmin) publishMirroredEvidence(ctx context.Context, p domain.Principal, repo *portableimport.Repository, evidence portableimport.Evidence, history portablesource.EvidenceRegistrationHistory) error {
	// The mirror uses the same ready, filtered audit recorder. The outer
	// registration already holds the policy lock and checked both histories.
	recorder := struct{ portablesource.Recorder }{a.app.portableAudit()}
	source, err := openPortableSource(repo, recorder, a.app.Users)
	if err != nil {
		return portablesource.ErrUnavailable
	}
	if err := a.prepareEvidenceRegistration(ctx, repo, evidence); err != nil {
		return portablesource.ErrUnavailable
	}
	return source.RegisterEvidenceWithHistory(ctx, p, evidence, history)
}

func (a *portableReviewAdmin) checkRegisteredProfile(ctx context.Context, profile portableimport.Profile, requireLocal bool) error {
	if a.app.Pool == nil {
		return nil
	}
	namespaces, err := portableAuditNamespaces(ctx, a.app.Pool)
	if err != nil {
		return sourceUnavailable()
	}
	local := a.repo().InstallationID()
	if !slices.Contains(namespaces, local) {
		namespaces = append(namespaces, local)
	}
	for _, namespace := range namespaces {
		profile.FirmID = namespace
		entityID, expected, err := portablesource.ProfileRegistrationAuditIDs(profile)
		if err != nil {
			return sourceUnavailable()
		}
		intent, err := portablesource.ProfileRegistrationIntentAuditID(profile)
		if err != nil {
			return sourceUnavailable()
		}
		var published, conflict, intentConflict bool
		err = a.app.Pool.QueryRowContext(ctx, `SELECT
			COUNT(*) FILTER (WHERE field = 'registration_published' AND id = $2) > 0,
			COUNT(*) FILTER (WHERE field = 'registration_published' AND id <> $2) > 0,
			COUNT(*) FILTER (WHERE field = 'registration_intent' AND id <> $3) > 0
			`+activePortableAudit+`entity = 'portable_import_profile'
			AND field IN ('registration_intent', 'registration_published') AND entity_id = $1`, entityID, expected, intent).Scan(&published, &conflict, &intentConflict)
		if err != nil {
			return sourceUnavailable()
		}
		if conflict || (!published && intentConflict) {
			return sourceConflict()
		}
		if requireLocal && namespace == local && !published {
			return sourceUnavailable()
		}
	}
	return nil
}

func (a *portableReviewAdmin) sameIntake(ctx context.Context, p domain.Principal, install string, marker sourceIntake, in intakeFields) error {
	if in.namespace == "" || in.system == "" || in.dataset == "" {
		return sourceConflict()
	}
	evidence, ok, err := a.repo().Evidence(ctx, install, marker.reference, marker.revision)
	if err != nil || !ok {
		return sourceUnavailable()
	}
	if evidence.Namespace != in.namespace || evidence.SourceSystem != in.system || evidence.DatasetID != in.dataset || !bytes.Equal(evidence.Payload, in.payload) {
		return sourceConflict()
	}
	profile, ok, err := a.repo().Profile(ctx, install, marker.profile)
	if err != nil || !ok {
		return sourceUnavailable()
	}
	if profile.Namespace != in.namespace || profile.SourceSystem != in.system || profile.DatasetID != in.dataset {
		return sourceConflict()
	}
	if a.checkSourceEvidence(ctx, marker.profile, marker.reference, marker.revision) != nil {
		// The retained intake can outlive the database publication. An
		// explicit retry may reattest to these exact bytes and coordinates.
		return a.registerIntake(ctx, p, install, in)
	}
	return nil
}

func (a *portableReviewAdmin) currentEvidence(ctx context.Context, scope portableimport.Scope, install string) (sourceIntake, portableimport.Evidence, portableimport.Profile, string, error) {
	marker, hasMarker, err := a.readIntake(ctx, scope)
	if err != nil {
		return sourceIntake{}, portableimport.Evidence{}, portableimport.Profile{}, "", sourceAuditError()
	}
	if !hasMarker {
		return sourceIntake{}, portableimport.Evidence{}, portableimport.Profile{}, "", sourceUnavailable()
	}
	stale, err := a.evidenceStale(ctx, install, marker)
	if err != nil {
		return sourceIntake{}, portableimport.Evidence{}, portableimport.Profile{}, "", sourceAuditError()
	}
	if stale {
		return sourceIntake{}, portableimport.Evidence{}, portableimport.Profile{}, "", sourceStale()
	}
	evidence, ok, err := a.repo().Evidence(ctx, install, marker.reference, marker.revision)
	if err != nil || !ok || len(evidence.Payload) > sourcePayloadMax || !displayableEvidence(evidence.Payload) {
		return sourceIntake{}, portableimport.Evidence{}, portableimport.Profile{}, "", sourceUnavailable()
	}
	profile, ok, err := a.repo().Profile(ctx, install, marker.profile)
	if err != nil || !ok {
		return sourceIntake{}, portableimport.Evidence{}, portableimport.Profile{}, "", sourceUnavailable()
	}
	digest, err := a.repo().PublishedDigest(ctx, scope)
	if err != nil || digest == "" {
		return sourceIntake{}, portableimport.Evidence{}, portableimport.Profile{}, "", sourceUnavailable()
	}
	return marker, evidence, profile, digest, nil
}

func (a *portableReviewAdmin) evidenceStale(ctx context.Context, install string, marker sourceIntake) (bool, error) {
	current, ok, err := a.repo().CurrentEvidenceRevision(ctx, install, marker.reference)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	stale, _, err := a.overlapEvidenceHistory(ctx, marker.reference, marker.revision)
	if err != nil || stale || current == marker.revision {
		return stale, err
	}
	recoverable, _, err := a.canRestoreEvidencePointer(ctx, install, marker.reference, marker.revision, current)
	return !recoverable, err
}

func (a *portableReviewAdmin) evidenceText(ctx context.Context, install string, marker sourceIntake) string {
	return a.evidenceTextFor(ctx, install, marker.reference, marker.revision)
}

func displayableEvidence(payload []byte) bool {
	return len(payload) != 0 && utf8.Valid(payload) && !bytes.ContainsRune(payload, '\x00')
}

func (a *portableReviewAdmin) evidenceTextFor(ctx context.Context, install, reference, revision string) string {
	evidence, ok, err := a.repo().Evidence(ctx, install, reference, revision)
	if err != nil || !ok || len(evidence.Payload) > sourcePayloadMax || !displayableEvidence(evidence.Payload) {
		return ""
	}
	return string(evidence.Payload)
}

func (a *portableReviewAdmin) readIntake(ctx context.Context, scope portableimport.Scope) (sourceIntake, bool, error) {
	raw, ok, err := a.repo().ReadSourceMarker(ctx, scope, portableimport.SourceIntakeMarker)
	if err != nil || !ok {
		return sourceIntake{}, false, err
	}
	profile, rest, found := strings.Cut(string(raw), "\n")
	reference, revision, split := strings.Cut(rest, "\n")
	if !found || !split || strings.Contains(revision, "\n") || !sourceLabel(profile) || !sourceLabel(reference) || !sourceLabel(revision) {
		return sourceIntake{}, false, nil
	}
	return sourceIntake{profile: profile, reference: reference, revision: revision}, true, nil
}

func (a *portableReviewAdmin) reviewRecorded(ctx context.Context, scope portableimport.Scope, revision string) (bool, bool) {
	raw, ok, err := a.repo().ReadSourceMarker(ctx, scope, portableimport.SourceReviewMarker)
	return ok && string(raw) == revision, err == nil
}

func (a *portableReviewAdmin) writeMarker(ctx context.Context, p domain.Principal, job, field string) error {
	if a.app == nil || a.app.Audit == nil {
		return sourceAuditError()
	}
	_, err := a.app.Audit.Record(ctx, p, audit.Change{
		Entity: "portable_import_stage", EntityID: domain.ID(job), Field: field, New: "recorded",
		Reason: "administrator source intake",
	})
	if err != nil {
		return sourceAuditError()
	}
	return nil
}

type intakeFields struct {
	profile, namespace, system, dataset, reference, revision string
	payload                                                  []byte
}

func readInitialIntake(r *http.Request) (sourceIntake, intakeFields, error) {
	fields := intakeFields{
		profile:   r.PostFormValue("profile_id"),
		namespace: r.PostFormValue("namespace"),
		system:    r.PostFormValue("source_system"),
		dataset:   r.PostFormValue("dataset_id"),
		reference: r.PostFormValue("evidence_reference"),
		revision:  r.PostFormValue("evidence_revision"),
		payload:   []byte(r.PostFormValue("evidence_payload")),
	}
	marker := sourceIntake{profile: fields.profile, reference: fields.reference, revision: fields.revision}
	if !sourceLabel(fields.profile) || !sourceLabel(fields.namespace) || !sourceLabel(fields.system) || !sourceLabel(fields.dataset) || !sourceLabel(fields.reference) || !sourceLabel(fields.revision) {
		return sourceIntake{}, intakeFields{}, sourceRejected()
	}
	if !displayableEvidence(fields.payload) {
		return sourceIntake{}, intakeFields{}, sourceRejected()
	}
	if len(fields.payload) > sourcePayloadMax {
		return sourceIntake{}, intakeFields{}, sourceTooLarge()
	}
	return marker, fields, nil
}

func sourceFormHasIdentity(r *http.Request) bool {
	for _, name := range []string{"profile_id", "namespace", "source_system", "dataset_id", "evidence_reference"} {
		if r.PostFormValue(name) != "" {
			return true
		}
	}
	return false
}

func sourceLabel(value string) bool {
	if value == "" || len(value) > sourceLabelMax || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") {
		return false
	}
	return true
}

func confirmedBinding(binding portablesource.Binding, install, job string, marker sourceIntake) bool {
	return binding.FirmID == install && binding.JobID == job && binding.ProfileID == marker.profile &&
		binding.EvidenceReference == marker.reference && binding.EvidenceRevision == marker.revision &&
		binding.SourceBinding == "associated" && binding.Authorization == "not_evaluated" &&
		!binding.CommitAllowed && noDomainWrites(binding.DomainWrites)
}

func sourceReadError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return sourceTooLarge()
	}
	return sourceRejected()
}

func sourceFailure(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, portablesource.ErrMismatch):
		return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableSourceMismatch}
	case errors.Is(err, portablesource.ErrSuperseded):
		return sourceStale()
	case errors.Is(err, portablesource.ErrConflict):
		return sourceConflict()
	case errors.Is(err, portablesource.ErrUnavailable):
		return sourceUnavailable()
	default:
		return sourceAuditError()
	}
}

var errBoundOpen = errors.New("portable source binding is not closed")

func sourceEarlier() error {
	return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableSourceEarlier}
}

func sourceUnavailable() error {
	return &domain.APIError{Code: domain.CodeNotFound, Message: dashboard.PortableSourceUnavailable}
}

func sourceRejected() error {
	return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableSourceRejected}
}

func sourceTooLarge() error {
	return &domain.APIError{Code: "payload_too_large", Message: dashboard.PortableSourceTooLarge}
}

func sourceStale() error {
	return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableSourceStale}
}

func sourceConflict() error {
	return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableSourceConflict}
}

func sourceAuditError() error {
	return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableSourceAudit}
}
