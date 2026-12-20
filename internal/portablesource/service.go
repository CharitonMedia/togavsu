package portablesource

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

const (
	sourceBindingAssociated   = "associated"
	authorizationNotEvaluated = "not_evaluated"
	auditEntity               = "portable_import_binding"
	auditFieldIntent          = "source_association_intent"
	auditFieldPublished       = "source_association_published"
	auditFieldAbandoned       = "source_association_abandoned"
)

// ErrUnavailable means the caller cannot see this association. The same error
// is returned for an unauthenticated caller, a firm the caller does not
// administer, and a missing profile, evidence revision, or staged archive.
var ErrUnavailable = errors.New("portable source association is unavailable")

// ErrMismatch means the import profile, evidence, or archive disagree on
// source identity. No association is written.
var ErrMismatch = errors.New("portable source identities do not match")

// ErrSuperseded means this evidence revision is no longer current.
// A stored association is not changed.
var ErrSuperseded = errors.New("portable source evidence is superseded")

// ErrConflict means a stored association differs from this confirmation.
// The stored association is not replaced.
var ErrConflict = errors.New("portable source association conflicts with the stored binding")

// Store is the encrypted staging repository. *portableimport.Repository implements it.
type Store interface {
	PublishedDigest(ctx context.Context, scope portableimport.Scope) (string, error)
	Profile(ctx context.Context, firmID, profileID string) (portableimport.Profile, bool, error)
	SaveProfileWithAudit(ctx context.Context, profile portableimport.Profile, record func(bool) error) error
	Evidence(ctx context.Context, firmID, reference, revision string) (portableimport.Evidence, bool, error)
	SaveEvidenceWithAudit(ctx context.Context, evidence portableimport.Evidence, record func(bool, string) error) error
	Association(ctx context.Context, scope portableimport.Scope) (portableimport.Association, bool, error)
	ConfirmBinding(ctx context.Context, scope portableimport.Scope, reference, revision string, assoc portableimport.Association, phase func(string, portableimport.Association) error, takeover func(portableimport.Association) error, authorizePublication func() error, historical ...func(portableimport.Association) (bool, error)) (portableimport.Association, error)
}

// Recorder appends and reads audit rows. *audit.Service implements it.
// Get reports repository.ErrNotFound when the id is absent.
type Recorder interface {
	Record(ctx context.Context, who domain.Principal, change audit.Change) (domain.AuditEntry, error)
	Get(ctx context.Context, id domain.ID) (domain.AuditEntry, error)
	Rows(ctx context.Context, query audit.RowQuery) ([]domain.AuditEntry, error)
}

// Confirmation names the destination firm, import profile, staged job, and
// evidence revision. It has no digest, source system, dataset, or verified flag.
type Confirmation struct {
	FirmID            string
	ProfileID         string
	JobID             string
	EvidenceReference string
	EvidenceRevision  string
}

// EvidenceReview attests that an administrator examined independent source
// material and checked its identity and payload before confirmation.
type EvidenceReview struct {
	FirmID        string
	ProfileID     string
	JobID         string
	ArchiveSHA256 string
	Reference     string
	Revision      string
	Namespace     string
	SourceSystem  string
	DatasetID     string
	PayloadSHA256 string
}

// Binding is the stored association. CommitAllowed is always false and
// Authorization stays not_evaluated. SourceSystem and DatasetID come from
// the evidence record.
type Binding struct {
	ArchiveDigest     string
	FirmID            string
	JobID             string
	ProfileID         string
	Namespace         string
	SourceSystem      string
	DatasetID         string
	EvidenceReference string
	EvidenceRevision  string
	AdministratorID   string
	SourceBinding     string
	Authorization     string
	CommitAllowed     bool
	DomainWrites      int
}

// Service associates a staged digest with independent evidence.
type Service struct {
	store    Store
	gate     FirmGate
	recorder Recorder
}

// SettleHistoricalApproval closes a restored intent without making its
// historical outcome available to authorization.
func SettleHistoricalApproval(ctx context.Context, recorder any, intent, outcome string) error {
	if ledger, ok := recorder.(interface {
		SettleHistoricalApproval(context.Context, domain.ID, domain.ID) (bool, error)
	}); ok {
		_, err := ledger.SettleHistoricalApproval(ctx, domain.ID(intent), domain.ID(outcome))
		return err
	}
	return nil
}

// RegistrationAuthority checks registration against the installation's audit
// history and holds the shared exclusion through publication.
type RegistrationAuthority interface {
	HoldProfileRegistration(context.Context, portableimport.Profile) (func(), error)
	HoldEvidenceRegistration(context.Context, domain.Principal, portableimport.Evidence, EvidenceRegistrationHistory) (EvidenceRegistrationHistory, func(), error)
}

// EvidenceRegistrationHistory supplies the known predecessors and, when
// retrying a recorded intent, its original audit predecessor value.
type EvidenceRegistrationHistory struct {
	Predecessors  []string
	RetryPrevious *string
}

type evidenceReviewAuthority interface {
	HoldReviewedSource(context.Context, portableimport.Profile, portableimport.Evidence) (func(), error)
}

func (s *Service) holdReviewedSource(ctx context.Context, profile portableimport.Profile, evidence portableimport.Evidence) (func(), error) {
	if authority, ok := s.recorder.(evidenceReviewAuthority); ok {
		return authority.HoldReviewedSource(ctx, profile, evidence)
	}
	return func() {}, nil
}

// New requires staging storage, firm access, and audit. A missing dependency
// is an error. The service does not confirm without those checks.
func New(store Store, gate FirmGate, recorder Recorder) (*Service, error) {
	if store == nil || gate == nil || recorder == nil {
		return nil, errors.New("portable source association requires staging storage, firm access, and audit")
	}
	return &Service{store: store, gate: gate, recorder: recorder}, nil
}

// RegisterProfile stores one import profile after the firm check.
func (s *Service) RegisterProfile(ctx context.Context, principal domain.Principal, profile portableimport.Profile) error {
	if err := s.authorize(ctx, principal, profile.FirmID); err != nil {
		return err
	}
	if !acceptable(profile.ID) || !acceptable(profile.Namespace) || !acceptable(profile.SourceSystem) || !acceptable(profile.DatasetID) {
		return ErrUnavailable
	}
	if authority, ok := s.recorder.(RegistrationAuthority); ok {
		release, err := authority.HoldProfileRegistration(ctx, profile)
		if err != nil {
			return err
		}
		defer release()
	}
	err := s.store.SaveProfileWithAudit(ctx, profile, func(published bool) error {
		return s.auditRegistration(ctx, principal, published, "portable_import_profile", profile.FirmID, profile.ID, "", profile.Namespace, profile.SourceSystem+"\x00"+profile.DatasetID)
	})
	if err != nil {
		return writeErr(err)
	}
	return nil
}

// RegisterEvidence stores one independent evidence revision after the firm
// check. The payload remains in the sealed store. A newer revision does not
// change an association that already names an older revision.
func (s *Service) RegisterEvidence(ctx context.Context, principal domain.Principal, evidence portableimport.Evidence) error {
	return s.RegisterEvidenceAfter(ctx, principal, evidence, nil)
}

// RegisterEvidenceAfter records the predecessor revisions known in the firm
// database, together with the predecessor from the local staging pointer.
func (s *Service) RegisterEvidenceAfter(ctx context.Context, principal domain.Principal, evidence portableimport.Evidence, predecessors []string) error {
	return s.RegisterEvidenceWithHistory(ctx, principal, evidence, EvidenceRegistrationHistory{Predecessors: predecessors})
}

func (s *Service) RegisterEvidenceWithHistory(ctx context.Context, principal domain.Principal, evidence portableimport.Evidence, history EvidenceRegistrationHistory) error {
	if err := s.authorize(ctx, principal, evidence.FirmID); err != nil {
		return err
	}
	if !acceptable(evidence.Reference) || !acceptable(evidence.Revision) || strings.ContainsAny(evidence.Revision, "\r\n") ||
		!acceptable(evidence.Namespace) || !acceptable(evidence.SourceSystem) || !acceptable(evidence.DatasetID) {
		return ErrUnavailable
	}
	if authority, ok := s.recorder.(RegistrationAuthority); ok {
		known, release, err := authority.HoldEvidenceRegistration(ctx, principal, evidence, history)
		if err != nil {
			return err
		}
		defer release()
		history = known
	}
	fingerprint := evidenceFingerprint(evidence)
	err := s.store.SaveEvidenceWithAudit(ctx, evidence, func(published bool, previous string) error {
		if history.RetryPrevious != nil {
			return s.auditRegistration(ctx, principal, published, "portable_import_evidence", evidence.FirmID, evidence.Reference, *history.RetryPrevious, evidence.Revision, fingerprint)
		}
		var known []string
		if previous != "" {
			known = append(known, previous)
		}
		for _, revision := range history.Predecessors {
			if !acceptable(revision) || strings.ContainsAny(revision, "\r\n") || revision == evidence.Revision {
				return ErrUnavailable
			}
			if revision != previous {
				known = append(known, revision)
			}
		}
		previous = strings.Join(known, "\n")
		return s.auditRegistration(ctx, principal, published, "portable_import_evidence", evidence.FirmID, evidence.Reference, previous, evidence.Revision, fingerprint)
	})
	if err != nil {
		return writeErr(err)
	}
	return nil
}

func (s *Service) auditRegistration(ctx context.Context, principal domain.Principal, published bool, entity, firm, reference, previous, value, fingerprint string) error {
	field := "registration_intent"
	if published {
		field = "registration_published"
	}
	entityID := registrationAuditEntityID(entity, firm, reference)
	id, err := sourceAuditID(string(entityID), field, previous, value, fingerprint)
	if err != nil {
		return err
	}
	return s.recordSourceAudit(ctx, principal, audit.Change{
		ID: id, Entity: entity, EntityID: entityID, Field: field, Old: previous, New: value,
		Reason: "manual source registration",
	})
}

// ProfileRegistrationAuditIDs identify the profile and the immutable
// registration outcome for these exact source coordinates.
func ProfileRegistrationAuditIDs(profile portableimport.Profile) (domain.ID, domain.ID, error) {
	entityID := registrationAuditEntityID("portable_import_profile", profile.FirmID, profile.ID)
	id, err := profileRegistrationAuditID(entityID, "registration_published", profile)
	return entityID, id, err
}

// ProfileRegistrationIntentAuditID identifies the exact profile in an interrupted registration.
func ProfileRegistrationIntentAuditID(profile portableimport.Profile) (domain.ID, error) {
	entityID := registrationAuditEntityID("portable_import_profile", profile.FirmID, profile.ID)
	return profileRegistrationAuditID(entityID, "registration_intent", profile)
}

func profileRegistrationAuditID(entityID domain.ID, field string, profile portableimport.Profile) (domain.ID, error) {
	return sourceAuditID(string(entityID), field, "", profile.Namespace, profile.SourceSystem+"\x00"+profile.DatasetID)
}

// EvidencePublicationAuditID derives the original publication ID for the
// submitted bytes and the predecessor recorded in the audit row.
func EvidencePublicationAuditID(entityID, previous string, evidence portableimport.Evidence) (domain.ID, error) {
	return sourceAuditID(entityID, "registration_published", previous, evidence.Revision, evidenceFingerprint(evidence))
}

// EvidenceIntentAuditID identifies the exact bytes of an interrupted registration.
func EvidenceIntentAuditID(entityID, previous string, evidence portableimport.Evidence) (domain.ID, error) {
	return sourceAuditID(entityID, "registration_intent", previous, evidence.Revision, evidenceFingerprint(evidence))
}

func evidenceFingerprint(evidence portableimport.Evidence) string {
	payloadDigest := sha256.Sum256(evidence.Payload)
	return strings.Join([]string{evidence.Namespace, evidence.SourceSystem, evidence.DatasetID, hex.EncodeToString(payloadDigest[:])}, "\x00")
}

// EvidenceRegistrationAuditEntityID identifies audit rows for one evidence reference.
func EvidenceRegistrationAuditEntityID(firmID, reference string) domain.ID {
	return registrationAuditEntityID("portable_import_evidence", firmID, reference)
}

func registrationAuditEntityID(entity, firm, reference string) domain.ID {
	sum := sha256.Sum256([]byte(strings.Join([]string{entity, firm, reference}, "\x00")))
	return domain.ID(hex.EncodeToString(sum[:]))
}

func sourceAuditID(parts ...string) (domain.ID, error) {
	rowHash := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return domain.ComposeV7(binary.BigEndian.Uint64(rowHash[:sha256.Size>>2])>>(sha256.Size>>1),
		binary.BigEndian.Uint16(rowHash[(sha256.Size>>2)-(1<<1):sha256.Size>>2])&0xfff, binary.BigEndian.Uint64(rowHash[sha256.Size>>2:sha256.Size>>1])&((1<<62)-1))
}

func (s *Service) recordSourceAudit(ctx context.Context, principal domain.Principal, change audit.Change) error {
	if _, err := s.recorder.Get(ctx, change.ID); err == nil {
		return nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return fmt.Errorf("portable source audit failed: %w", err)
	}
	_, err := s.recorder.Record(ctx, principal, change)
	if err != nil {
		if _, getErr := s.recorder.Get(ctx, change.ID); getErr == nil {
			return nil
		}
		return fmt.Errorf("portable source audit failed: %w", err)
	}
	return nil
}

// RecordEvidenceReview records an explicit manual review of the sealed
// evidence for one profile and staged archive.
func (s *Service) RecordEvidenceReview(ctx context.Context, principal domain.Principal, review EvidenceReview) error {
	if err := s.authorize(ctx, principal, review.FirmID); err != nil {
		return err
	}
	if !acceptable(review.ProfileID) || !acceptable(review.JobID) {
		return ErrUnavailable
	}
	if err := s.checkUpload(ctx, review.JobID); err != nil {
		return err
	}
	evidence, ok, err := s.store.Evidence(ctx, review.FirmID, review.Reference, review.Revision)
	if err != nil {
		return lookupErr(err)
	}
	if !ok || len(evidence.Payload) == 0 || evidence.FirmID != review.FirmID ||
		evidence.Reference != review.Reference || evidence.Revision != review.Revision ||
		evidence.Namespace != review.Namespace || evidence.SourceSystem != review.SourceSystem || evidence.DatasetID != review.DatasetID {
		return ErrMismatch
	}
	digest := sha256.Sum256(evidence.Payload)
	if review.PayloadSHA256 != hex.EncodeToString(digest[:]) {
		return ErrMismatch
	}
	profile, ok, err := s.store.Profile(ctx, review.FirmID, review.ProfileID)
	if err != nil {
		return lookupErr(err)
	}
	if !ok || profile.FirmID != review.FirmID || profile.ID != review.ProfileID {
		return ErrUnavailable
	}
	if !profileMatchesEvidence(profile, evidence) {
		return ErrMismatch
	}
	release, err := s.holdReviewedSource(ctx, profile, evidence)
	if err != nil {
		return err
	}
	defer release()
	archiveDigest, err := s.store.PublishedDigest(ctx, portableimport.Scope{Owner: review.FirmID, Job: review.JobID})
	if err != nil {
		return lookupErr(err)
	}
	if review.ArchiveSHA256 != archiveDigest {
		return ErrMismatch
	}
	change := evidenceReviewChange(evidence, profile.ID, review.JobID, archiveDigest)
	id, err := sourceAuditID(string(change.EntityID), string(principal.UserID))
	if err != nil {
		return err
	}
	change.ID = id
	if err := s.checkUpload(ctx, review.JobID); err != nil {
		return err
	}
	return s.recordSourceAudit(ctx, principal, change)
}

func evidenceReviewChange(evidence portableimport.Evidence, profileID, jobID, archiveDigest string) audit.Change {
	entity := "portable_import_evidence_review"
	digest := sha256.Sum256(evidence.Payload)
	entityHash := sha256.Sum256([]byte(strings.Join([]string{entity, evidence.FirmID, profileID, jobID, archiveDigest,
		evidence.Reference, evidence.Revision, evidence.Namespace, evidence.SourceSystem, evidence.DatasetID, hex.EncodeToString(digest[:])}, "\x00")))
	return audit.Change{
		Entity: entity, EntityID: domain.ID(hex.EncodeToString(entityHash[:])), Field: "independent_source_review", New: evidence.Revision,
		Reason: "administrator attested to independent source evidence review",
	}
}

func profileMatchesEvidence(profile portableimport.Profile, evidence portableimport.Evidence) bool {
	return profile.Namespace == evidence.Namespace && profile.SourceSystem == evidence.SourceSystem && profile.DatasetID == evidence.DatasetID
}

// Confirm binds the published digest for this job. The digest is read from
// the sealed snapshot after the firm, profile, and evidence checks.
func (s *Service) Confirm(ctx context.Context, principal domain.Principal, req Confirmation) (Binding, error) {
	return s.confirm(ctx, principal, req, nil)
}

// TakeOverConfirmation lets an authorized administrator explicitly resume
// another administrator's pending confirmation for the specified job.
func (s *Service) TakeOverConfirmation(ctx context.Context, principal domain.Principal, req Confirmation) (Binding, error) {
	return s.confirm(ctx, principal, req, func(pending portableimport.Association) error {
		return s.authorizeTakeover(ctx, principal, req, pending)
	})
}

func (s *Service) confirm(ctx context.Context, principal domain.Principal, req Confirmation, takeover func(portableimport.Association) error) (Binding, error) {
	if err := s.authorize(ctx, principal, req.FirmID); err != nil {
		return Binding{}, err
	}
	if !acceptable(req.ProfileID) || !acceptable(req.JobID) || !acceptable(req.EvidenceReference) || !acceptable(req.EvidenceRevision) {
		return Binding{}, ErrUnavailable
	}
	if err := s.checkUpload(ctx, req.JobID); err != nil {
		return Binding{}, err
	}
	profile, ok, err := s.store.Profile(ctx, req.FirmID, req.ProfileID)
	if err != nil {
		return Binding{}, lookupErr(err)
	}
	if !ok || profile.FirmID != req.FirmID || profile.ID != req.ProfileID {
		return Binding{}, ErrUnavailable
	}
	evidence, ok, err := s.store.Evidence(ctx, req.FirmID, req.EvidenceReference, req.EvidenceRevision)
	if err != nil {
		return Binding{}, lookupErr(err)
	}
	if !ok || evidence.FirmID != req.FirmID || evidence.Reference != req.EvidenceReference || evidence.Revision != req.EvidenceRevision {
		return Binding{}, ErrUnavailable
	}
	if !profileMatchesEvidence(profile, evidence) {
		return Binding{}, ErrMismatch
	}
	if len(evidence.Payload) == 0 {
		return Binding{}, ErrUnavailable
	}
	release, err := s.holdReviewedSource(ctx, profile, evidence)
	if err != nil {
		return Binding{}, err
	}
	defer release()
	scope := portableimport.Scope{Owner: req.FirmID, Job: req.JobID}
	digest, err := s.store.PublishedDigest(ctx, scope)
	if err != nil {
		return Binding{}, lookupErr(err)
	}
	review := evidenceReviewChange(evidence, req.ProfileID, req.JobID, digest)
	assoc, err := newOperation(associationFrom(req, profile, evidence, digest, principal))
	if err != nil {
		return Binding{}, err
	}
	stored, err := s.store.ConfirmBinding(ctx, scope, req.EvidenceReference, req.EvidenceRevision, assoc, func(phase string, got portableimport.Association) error {
		if err := s.checkUpload(ctx, req.JobID); err != nil {
			return err
		}
		return s.auditPhase(ctx, principal, phase, got)
	}, takeover, func() error {
		if err := s.authorize(ctx, principal, req.FirmID); err != nil {
			return err
		}
		return s.authorizeReviewedSource(ctx, req.FirmID, review)
	}, func(previous portableimport.Association) (bool, error) {
		return s.BindingNeedsConfirmation(ctx, previous)
	})
	if err != nil {
		return Binding{}, confirmErr(err)
	}
	return bindingFrom(stored), nil
}

// BindingNeedsConfirmation permits explicit confirmation after an operation
// was abandoned or the restore removed its active audit rows.
func (s *Service) BindingNeedsConfirmation(ctx context.Context, assoc portableimport.Association) (bool, error) {
	historical, err := s.HistoricalBinding(ctx, assoc)
	if historical || err != nil {
		return historical, err
	}
	outcome, err := s.recorder.Get(ctx, domain.ID(assoc.OutcomeAuditID))
	if err == nil {
		abandoned, err := AssociationAuditChange(portableimport.AssociationPhaseAbandoned, assoc)
		return err == nil && matchesAssociationAudit(outcome, abandoned), err
	}
	if !errors.Is(err, repository.ErrNotFound) {
		return false, err
	}
	_, err = s.recorder.Get(ctx, domain.ID(assoc.IntentAuditID))
	if errors.Is(err, repository.ErrNotFound) {
		return true, nil
	}
	return false, err
}

// AbandonObsoleteBinding closes a verified pending operation. The caller
// holds the shared evidence lock and has established that it was superseded.
func (s *Service) AbandonObsoleteBinding(ctx context.Context, principal domain.Principal, assoc portableimport.Association) (bool, error) {
	if err := s.authorize(ctx, principal, assoc.FirmID); err != nil {
		return false, err
	}
	intent, err := AssociationAuditChange(portableimport.AssociationPhaseIntent, assoc)
	if err != nil {
		return false, err
	}
	abandoned, err := AssociationAuditChange(portableimport.AssociationPhaseAbandoned, assoc)
	if err != nil {
		return false, err
	}
	outcome, err := s.recorder.Get(ctx, abandoned.ID)
	if err == nil {
		return matchesAssociationAudit(outcome, abandoned), nil
	}
	if !errors.Is(err, repository.ErrNotFound) {
		return false, err
	}
	row, err := s.recorder.Get(ctx, intent.ID)
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !matchesAssociationAudit(row, intent) {
		return false, ErrUnavailable
	}
	if history, ok := s.recorder.(interface {
		MatchesHistoricalBindingOutcome(context.Context, audit.Change) (bool, error)
	}); ok {
		settled, err := history.MatchesHistoricalBindingOutcome(ctx, abandoned)
		if err != nil || settled {
			return settled, err
		}
		// A different historical outcome still occupies this ID. Leave its
		// classification alone so the upload can take a fresh confirmation.
		historical, err := s.HistoricalBinding(ctx, assoc)
		if err != nil || historical {
			return false, err
		}
	}
	_, err = s.recorder.Record(ctx, principal, abandoned)
	return err == nil, err
}

// HasActiveEvidenceReview reports whether a current administrator reviewed
// these exact sealed bytes for this staged upload.
func (s *Service) HasActiveEvidenceReview(ctx context.Context, principal domain.Principal, evidence portableimport.Evidence, profileID, jobID, digest string) bool {
	if err := s.authorize(ctx, principal, evidence.FirmID); err != nil {
		return false
	}
	return s.authorizeReviewedSource(ctx, evidence.FirmID, evidenceReviewChange(evidence, profileID, jobID, digest)) == nil
}

func (s *Service) authorizeReviewedSource(ctx context.Context, firmID string, review audit.Change) error {
	rows, err := s.recorder.Rows(ctx, audit.RowQuery{Entity: review.Entity, EntityID: review.EntityID, Field: review.Field})
	if err != nil {
		return fmt.Errorf("portable source review lookup failed: %w", err)
	}
	for _, row := range rows {
		if row.ActorID.IsZero() || row.NewValue != review.New {
			continue
		}
		if err := s.gate.Allows(ctx, domain.Principal{UserID: row.ActorID}, firmID); err == nil {
			return nil
		}
	}
	return ErrUnavailable
}

// HistoricalBinding reports whether restore recovery classified either binding audit as historical.
func (s *Service) HistoricalBinding(ctx context.Context, assoc portableimport.Association) (bool, error) {
	recorder, ok := s.recorder.(interface {
		Historical(context.Context, domain.ID) (bool, error)
	})
	if !ok {
		return false, nil
	}
	for _, id := range []string{assoc.IntentAuditID, assoc.OutcomeAuditID} {
		historical, err := recorder.Historical(ctx, domain.ID(id))
		if historical || err != nil {
			return historical, err
		}
	}
	return false, nil
}

// Recall returns the stored association after the same firm check.
func (s *Service) Recall(ctx context.Context, principal domain.Principal, firmID, jobID string) (Binding, error) {
	if err := s.authorize(ctx, principal, firmID); err != nil {
		return Binding{}, err
	}
	if !acceptable(jobID) {
		return Binding{}, ErrUnavailable
	}
	if err := s.checkUpload(ctx, jobID); err != nil {
		return Binding{}, err
	}
	assoc, ok, err := s.store.Association(ctx, portableimport.Scope{Owner: firmID, Job: jobID})
	if err != nil {
		if errors.Is(err, portableimport.ErrNotPublished) || errors.Is(err, portableimport.ErrCancelled) || errors.Is(err, portableimport.ErrScope) || errors.Is(err, portableimport.ErrCorrupt) {
			return Binding{}, ErrUnavailable
		}
		return Binding{}, err
	}
	if !ok || assoc.FirmID != firmID || assoc.JobID != jobID {
		return Binding{}, ErrUnavailable
	}
	needsConfirmation, err := s.BindingNeedsConfirmation(ctx, assoc)
	if err != nil {
		return Binding{}, err
	}
	if needsConfirmation {
		return Binding{}, ErrUnavailable
	}
	if err := s.checkUpload(ctx, jobID); err != nil {
		return Binding{}, err
	}
	if err := s.auditPhase(ctx, principal, portableimport.AssociationPhaseOutcome, assoc); err != nil {
		return Binding{}, err
	}
	return bindingFrom(assoc), nil
}

func (s *Service) checkUpload(ctx context.Context, job string) error {
	if authority, ok := s.recorder.(interface {
		CheckSourceUpload(context.Context, string) error
	}); ok {
		return authority.CheckSourceUpload(ctx, job)
	}
	return nil
}

func (s *Service) authorizeTakeover(ctx context.Context, principal domain.Principal, req Confirmation, pending portableimport.Association) error {
	if pending.FirmID != req.FirmID || pending.JobID != req.JobID || pending.EvidenceReference != req.EvidenceReference || pending.EvidenceRevision != req.EvidenceRevision || pending.OperationID == "" || pending.AdministratorID == "" || pending.AdministratorID == string(principal.UserID) {
		return ErrUnavailable
	}
	gate, ok := s.gate.(interface {
		AllowsTakeover(context.Context, domain.Principal, string, string, string, string) error
	})
	if !ok {
		return ErrUnavailable
	}
	if err := gate.AllowsTakeover(ctx, principal, pending.FirmID, pending.FirmID, pending.JobID, pending.OperationID); err != nil {
		return ErrUnavailable
	}
	if err := s.authorize(ctx, principal, pending.FirmID); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Service) authorize(ctx context.Context, principal domain.Principal, firmID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !administrator(principal) || !acceptable(firmID) {
		return ErrUnavailable
	}
	if err := s.gate.Allows(ctx, principal, firmID); err != nil {
		return ErrUnavailable
	}
	return nil
}

func administrator(principal domain.Principal) bool {
	return !principal.UserID.IsZero() && principal.ModuleID == "" && !principal.MustChangePassword && principal.HasRole(domain.RoleAdmin) &&
		(principal.Source == domain.SourceUI || principal.Source == domain.SourceAPIToken)
}

func acceptable(value string) bool {
	if value == "" || len(value) > 1<<8 || strings.TrimSpace(value) != value || strings.Contains(value, "\x00") {
		return false
	}
	return true
}

func associationFrom(req Confirmation, profile portableimport.Profile, evidence portableimport.Evidence, digest string, principal domain.Principal) portableimport.Association {
	return portableimport.Association{
		ArchiveDigest:     digest,
		FirmID:            req.FirmID,
		JobID:             req.JobID,
		ProfileID:         profile.ID,
		Namespace:         evidence.Namespace,
		SourceSystem:      evidence.SourceSystem,
		DatasetID:         evidence.DatasetID,
		EvidenceReference: evidence.Reference,
		EvidenceRevision:  evidence.Revision,
		AdministratorID:   string(principal.UserID),
	}
}

func bindingFrom(assoc portableimport.Association) Binding {
	return Binding{
		ArchiveDigest:     assoc.ArchiveDigest,
		FirmID:            assoc.FirmID,
		JobID:             assoc.JobID,
		ProfileID:         assoc.ProfileID,
		Namespace:         assoc.Namespace,
		SourceSystem:      assoc.SourceSystem,
		DatasetID:         assoc.DatasetID,
		EvidenceReference: assoc.EvidenceReference,
		EvidenceRevision:  assoc.EvidenceRevision,
		AdministratorID:   assoc.AdministratorID,
		SourceBinding:     sourceBindingAssociated,
		Authorization:     authorizationNotEvaluated,
		CommitAllowed:     false,
	}
}

func (s *Service) auditPhase(ctx context.Context, principal domain.Principal, phase string, assoc portableimport.Association) error {
	change, err := AssociationAuditChange(phase, assoc)
	if err != nil {
		return err
	}
	if row, err := s.recorder.Get(ctx, change.ID); err == nil {
		if !matchesAssociationAudit(row, change) {
			return ErrConflict
		}
		return nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return fmt.Errorf("portable source association audit failed: %w", err)
	}
	if phase == portableimport.AssociationPhaseOutcome {
		// A retained seal can recover an interrupted publication only if its
		// binding intent is active in this database. A seal from newer staging
		// files cannot create an outcome while restored history is replaying.
		intent, err := AssociationAuditChange(portableimport.AssociationPhaseIntent, assoc)
		if err != nil {
			return err
		}
		row, err := s.recorder.Get(ctx, intent.ID)
		if err != nil || !matchesAssociationAudit(row, intent) {
			return ErrUnavailable
		}
	}
	if _, err := s.recorder.Record(ctx, principal, change); err == nil {
		return nil
	} else if row, getErr := s.recorder.Get(ctx, change.ID); getErr == nil {
		if matchesAssociationAudit(row, change) {
			return nil
		}
		return ErrConflict
	} else {
		return fmt.Errorf("portable source association audit failed: %w", err)
	}
}

func matchesAssociationAudit(row domain.AuditEntry, expected audit.Change) bool {
	return row.ID == expected.ID && row.Entity == expected.Entity && row.EntityID == expected.EntityID &&
		row.Field == expected.Field && row.NewValue == expected.New
}

// AssociationAuditChange is the append-only row for one association phase.
// The published row is what a later approval uses to resolve the source binding
// after the staging scope is gone.
func AssociationAuditChange(phase string, assoc portableimport.Association) (audit.Change, error) {
	id := domain.ID(assoc.IntentAuditID)
	field := auditFieldIntent
	label := "intent"
	switch phase {
	case portableimport.AssociationPhaseOutcome:
		id = domain.ID(assoc.OutcomeAuditID)
		field = auditFieldPublished
		label = "published"
	case portableimport.AssociationPhaseAbandoned:
		id = domain.ID(assoc.OutcomeAuditID)
		field = auditFieldAbandoned
		label = "abandoned"
	case portableimport.AssociationPhaseIntent:
	default:
		return audit.Change{}, fmt.Errorf("portable source association audit failed: phase is unknown")
	}
	if id.IsZero() || !acceptable(assoc.OperationID) {
		return audit.Change{}, fmt.Errorf("portable source association audit failed: operation identity is missing")
	}
	return audit.Change{
		ID: id, Entity: auditEntity, EntityID: bindingEntityID(assoc), Field: field,
		New:    associationAuditValue(assoc, label),
		Reason: "manual source evidence association",
	}, nil
}

// MatchesPublishedAssociationAudit checks that a retained audit row records
// the publication of this exact binding.
func MatchesPublishedAssociationAudit(row domain.AuditEntry, assoc portableimport.Association) bool {
	return row.ID == domain.ID(assoc.OutcomeAuditID) && row.Entity == auditEntity &&
		row.EntityID == bindingEntityID(assoc) && row.Field == auditFieldPublished &&
		row.NewValue == associationAuditValue(assoc, "published")
}

func associationAuditValue(assoc portableimport.Association, label string) string {
	return strings.Join([]string{
		"outcome=" + label,
		"operation=" + assoc.OperationID,
		"digest=" + assoc.ArchiveDigest,
		"firm=" + assoc.FirmID,
		"job=" + assoc.JobID,
		"profile=" + assoc.ProfileID,
		"namespace=" + assoc.Namespace,
		"system=" + assoc.SourceSystem,
		"dataset=" + assoc.DatasetID,
		"evidence=" + assoc.EvidenceReference,
		"revision=" + assoc.EvidenceRevision,
		"administrator=" + assoc.AdministratorID,
	}, " ")
}

func newOperation(assoc portableimport.Association) (portableimport.Association, error) {
	if acceptable(assoc.OperationID) && acceptable(assoc.IntentAuditID) && acceptable(assoc.OutcomeAuditID) {
		return assoc, nil
	}
	operation, err := domain.NewID()
	if err != nil {
		return portableimport.Association{}, err
	}
	intent, err := domain.NewID()
	if err != nil {
		return portableimport.Association{}, err
	}
	outcome, err := domain.NewID()
	if err != nil {
		return portableimport.Association{}, err
	}
	assoc.OperationID = string(operation)
	assoc.IntentAuditID = string(intent)
	assoc.OutcomeAuditID = string(outcome)
	return assoc, nil
}

func confirmErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, portableimport.ErrEvidenceNotCurrent):
		return ErrSuperseded
	case errors.Is(err, portableimport.ErrAssociationConflict):
		return ErrConflict
	case errors.Is(err, portableimport.ErrSourceIdentityMismatch):
		return ErrMismatch
	case errors.Is(err, portableimport.ErrNotPublished), errors.Is(err, portableimport.ErrCancelled), errors.Is(err, portableimport.ErrScope), errors.Is(err, portableimport.ErrCorrupt):
		return ErrUnavailable
	case errors.Is(err, portableimport.ErrKeyUnavailable):
		return err
	default:
		return err
	}
}

func bindingEntityID(assoc portableimport.Association) domain.ID {
	sum := sha256.Sum256([]byte("portable-source-binding\x00" + assoc.FirmID + "\x00" + assoc.JobID + "\x00" + assoc.ArchiveDigest))
	return domain.ID(hex.EncodeToString(sum[:]))
}

func lookupErr(err error) error {
	if err == nil || errors.Is(err, portableimport.ErrKeyUnavailable) {
		return err
	}
	return ErrUnavailable
}

func writeErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, portableimport.ErrAssociationConflict) {
		return ErrConflict
	}
	if errors.Is(err, portableimport.ErrEvidenceNotCurrent) {
		return ErrSuperseded
	}
	return fmt.Errorf("portable source association was not stored: %w", err)
}
