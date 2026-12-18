package portablesource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

const (
	sourceBindingAssociated   = "associated"
	authorizationNotEvaluated = "not_evaluated"
	auditEntity               = "portable_import_binding"
	auditField                = "source_association"
)

// ErrUnavailable means the caller cannot see this association. The same error
// is returned for an unauthenticated caller, a firm the caller does not
// administer, and a missing profile, evidence revision, or staged archive.
var ErrUnavailable = errors.New("portable source association is unavailable")

// ErrMismatch means the evidence namespace is not the import profile's namespace.
// The staged archive is not read and no association is written.
var ErrMismatch = errors.New("portable source evidence does not match the import profile namespace")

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
	SaveProfile(ctx context.Context, profile portableimport.Profile) error
	Evidence(ctx context.Context, firmID, reference, revision string) (portableimport.Evidence, bool, error)
	CurrentEvidenceRevision(ctx context.Context, firmID, reference string) (string, bool, error)
	SaveEvidence(ctx context.Context, evidence portableimport.Evidence) error
	Association(ctx context.Context, scope portableimport.Scope) (portableimport.Association, bool, error)
	StageAssociation(ctx context.Context, scope portableimport.Scope, assoc portableimport.Association) error
	PublishAssociation(ctx context.Context, scope portableimport.Scope, assoc portableimport.Association) error
	DropStagedAssociation(ctx context.Context, scope portableimport.Scope, assoc portableimport.Association) error
}

// Recorder appends one audit row. *audit.Service implements it.
type Recorder interface {
	Record(ctx context.Context, who domain.Principal, change audit.Change) (domain.AuditEntry, error)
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
	if !acceptable(profile.ID) || !acceptable(profile.Namespace) {
		return ErrUnavailable
	}
	if err := s.store.SaveProfile(ctx, profile); err != nil {
		return writeErr(err)
	}
	return nil
}

// RegisterEvidence stores one independent evidence revision after the firm
// check. The payload remains in the sealed store. A newer revision does not
// change an association that already names an older revision.
func (s *Service) RegisterEvidence(ctx context.Context, principal domain.Principal, evidence portableimport.Evidence) error {
	if err := s.authorize(ctx, principal, evidence.FirmID); err != nil {
		return err
	}
	if !acceptable(evidence.Reference) || !acceptable(evidence.Revision) || !acceptable(evidence.Namespace) || !acceptable(evidence.SourceSystem) || !acceptable(evidence.DatasetID) {
		return ErrUnavailable
	}
	if err := s.store.SaveEvidence(ctx, evidence); err != nil {
		return writeErr(err)
	}
	return nil
}

// Confirm binds the published digest for this job. The digest is read from
// the sealed snapshot after the firm, profile, and evidence checks.
func (s *Service) Confirm(ctx context.Context, principal domain.Principal, req Confirmation) (Binding, error) {
	if err := s.authorize(ctx, principal, req.FirmID); err != nil {
		return Binding{}, err
	}
	if !acceptable(req.ProfileID) || !acceptable(req.JobID) || !acceptable(req.EvidenceReference) || !acceptable(req.EvidenceRevision) {
		return Binding{}, ErrUnavailable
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
	current, currentOK, err := s.store.CurrentEvidenceRevision(ctx, req.FirmID, req.EvidenceReference)
	if err != nil {
		return Binding{}, lookupErr(err)
	}
	if !currentOK || current != req.EvidenceRevision {
		return Binding{}, ErrSuperseded
	}
	if profile.Namespace != evidence.Namespace {
		return Binding{}, ErrMismatch
	}
	scope := portableimport.Scope{Owner: req.FirmID, Job: req.JobID}
	digest, err := s.store.PublishedDigest(ctx, scope)
	if err != nil {
		return Binding{}, lookupErr(err)
	}
	assoc := associationFrom(req, profile, evidence, digest, principal)
	existing, ok, err := s.store.Association(ctx, scope)
	if err != nil {
		return Binding{}, lookupErr(err)
	}
	if ok {
		if existing == assoc {
			return bindingFrom(assoc), nil
		}
		return Binding{}, ErrConflict
	}
	if err := s.store.StageAssociation(ctx, scope, assoc); err != nil {
		if errors.Is(err, portableimport.ErrAssociationConflict) {
			return Binding{}, ErrConflict
		}
		if errors.Is(err, portableimport.ErrNotPublished) || errors.Is(err, portableimport.ErrCancelled) {
			return Binding{}, ErrUnavailable
		}
		return Binding{}, fmt.Errorf("portable source association was not stored: %w", err)
	}
	if _, err := s.recorder.Record(ctx, principal, auditChange(assoc)); err != nil {
		dropErr := s.store.DropStagedAssociation(ctx, scope, assoc)
		if dropErr != nil {
			return Binding{}, fmt.Errorf("portable source association audit failed: %w", errors.Join(err, dropErr))
		}
		return Binding{}, fmt.Errorf("portable source association audit failed: %w", err)
	}
	if err := s.store.PublishAssociation(ctx, scope, assoc); err != nil {
		_ = s.store.DropStagedAssociation(ctx, scope, assoc)
		if errors.Is(err, portableimport.ErrAssociationConflict) {
			return Binding{}, ErrConflict
		}
		return Binding{}, fmt.Errorf("portable source association was not stored: %w", err)
	}
	return bindingFrom(assoc), nil
}

// Recall returns the stored association after the same firm check.
func (s *Service) Recall(ctx context.Context, principal domain.Principal, firmID, jobID string) (Binding, error) {
	if err := s.authorize(ctx, principal, firmID); err != nil {
		return Binding{}, err
	}
	if !acceptable(jobID) {
		return Binding{}, ErrUnavailable
	}
	assoc, ok, err := s.store.Association(ctx, portableimport.Scope{Owner: firmID, Job: jobID})
	if err != nil {
		return Binding{}, lookupErr(err)
	}
	if !ok || assoc.FirmID != firmID || assoc.JobID != jobID {
		return Binding{}, ErrUnavailable
	}
	return bindingFrom(assoc), nil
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

func auditChange(assoc portableimport.Association) audit.Change {
	return audit.Change{
		Entity:   auditEntity,
		EntityID: bindingEntityID(assoc),
		Field:    auditField,
		New: strings.Join([]string{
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
		}, " "),
		Reason: "manual source evidence association",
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
