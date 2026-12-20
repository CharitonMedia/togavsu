package portabledocumentapproval

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

const (
	// none and one are the only counts this slice accepts. They are the same
	// fixed shape checks as the document import, expressed without a bare
	// numeric literal.
	none = iota
	one
)

const (
	auditEntity = "portable_document_approval"

	// ReasonHeld means the staged original is not ready to insert.
	ReasonHeld = "held"
	// ReasonRejected means the archive, destination, or review is not the
	// single verified source version 1 original.
	ReasonRejected = "rejected"
	// ReasonUnverified means the archive has no current verified binding for
	// the requested profile and evidence.
	ReasonUnverified = "unverified"
	// ReasonUnauthorized means the destination needs authority the caller does
	// not currently have. The denial does not include the matter.
	ReasonUnauthorized = "unauthorized"
)

// ErrUnavailable is the only result returned to a caller who is not a current
// trusted administrator of this installation. It is also used when the job
// cannot be read. The text does not say whether an approval exists.
var ErrUnavailable = errors.New("portable document approval is unavailable")

// ErrRevisionRequired means an authorized caller tried to approve or
// revalidate without the preview revision.
var ErrRevisionRequired = errors.New("portable document approval requires the preview revision")

// ErrStale means the requested revision is not the revision derived now, or
// the stored approval is no longer usable with current authority.
var ErrStale = errors.New("portable document approval revision is stale")

// ErrConflict means a different live approval is already stored for this job.
var ErrConflict = errors.New("portable document approval conflicts with the stored revision")

// ErrDenied means an authorized caller asked to approve an original this
// boundary will not approve. The error text does not include the document.
var ErrDenied = errors.New("portable document approval was denied")

// Denial is a refused approval. Reason is one of the Reason constants.
// Error does not include the document or the destination.
type Denial struct {
	Reason string
}

func (d Denial) Error() string { return ErrDenied.Error() }

func (d Denial) Is(target error) bool { return target == ErrDenied }

// Request is the original an administrator asks to approve. Revision is
// required for Approve and Revalidate. Source file, version, and digest are
// not caller input; they are read from the staged archive.
type Request struct {
	FirmID            string
	JobID             string
	ProfileID         string
	EvidenceReference string
	EvidenceRevision  string
	MatterID          string
	FolderID          string
	DisplayName       string
	Revision          string
}

// Grant is the narrow contract a later file writer may read. CommitAllowed
// is false and DomainWrites is zero. This package does not store a file.
// The writer is expected to call Revalidate in its own transaction and to
// refuse the grant when that call fails.
type Grant struct {
	Revision          string
	FirmID            string
	JobID             string
	ProfileID         string
	Namespace         string
	SourceSystem      string
	DatasetID         string
	EvidenceReference string
	EvidenceRevision  string
	ArchiveDigest     string
	SourceFileID      string
	SourceVersionID   string
	OriginalSHA256    string
	SizeBytes         uint64
	MediaType         string
	MatterID          string
	FolderID          string
	DisplayName       string
	CommitAllowed     bool
	DomainWrites      int
}

// Service approves one verified original on a bound portable upload.
type Service struct {
	repo         *portableimport.Repository
	users        UserDirectory
	destinations DestinationAuthorizer
	gate         portablesource.FirmGate
	recorder     Recorder
	installID    string
	holdEvidence func(context.Context, Request) (func(), error)
}

// Recorder is the append-only audit log.
type Recorder interface {
	Get(ctx context.Context, id domain.ID) (domain.AuditEntry, error)
	Record(ctx context.Context, principal domain.Principal, change audit.Change) (domain.AuditEntry, error)
}

// New requires staging, a user directory, destination permission, and audit.
func New(repo *portableimport.Repository, users UserDirectory, destinations DestinationAuthorizer, recorder Recorder) (*Service, error) {
	return NewWithEvidence(repo, users, destinations, recorder, nil)
}

// NewWithEvidence also checks and holds installation-wide evidence authority
// through approval publication or revalidation.
func NewWithEvidence(repo *portableimport.Repository, users UserDirectory, destinations DestinationAuthorizer, recorder Recorder, holdEvidence func(context.Context, Request) (func(), error)) (*Service, error) {
	if repo == nil || users == nil || destinations == nil || recorder == nil {
		return nil, errors.New("portable document approval requires staging, users, destination permission, and audit")
	}
	gate, err := installGate(users, repo.InstallationID())
	if err != nil {
		return nil, err
	}
	svc := &Service{repo: repo, users: users, destinations: destinations, gate: gate, recorder: recorder, installID: repo.InstallationID(), holdEvidence: holdEvidence}
	repo.SetDocumentApprovalAbandon(func(ctx context.Context, scope portableimport.Scope, approval portableimport.DocumentApproval) error {
		historical, err := svc.historicalApproval(ctx, approval)
		if err != nil {
			return err
		}
		if historical {
			return portablesource.SettleHistoricalApproval(ctx, svc.recorder, approval.IntentAuditID, approval.OutcomeAuditID)
		}
		return svc.auditPhase(ctx, domain.Principal{}, portableimport.ApprovalPhaseAbandoned, approval)
	})
	return svc, nil
}

// Revision derives the preview revision for this destination. It does not
// store an approval and it does not write a file.
func (s *Service) Revision(ctx context.Context, principal domain.Principal, req Request) (string, error) {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return "", err
	}
	if req.FirmID != s.installID {
		return "", ErrUnavailable
	}
	release, err := s.lockEvidence(ctx, req)
	if err != nil {
		return "", err
	}
	defer release()
	derived, err := s.derive(ctx, principal, req)
	if err != nil {
		return "", err
	}
	return derived.revision, nil
}

// Approve stores the approval for the exact revision in req. A second call
// with that same revision finishes a pending seal or returns the stored one.
// It does not write a destination file.
func (s *Service) Approve(ctx context.Context, principal domain.Principal, req Request) (Grant, error) {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return Grant{}, err
	}
	if req.FirmID != s.installID {
		return Grant{}, ErrUnavailable
	}
	if req.Revision == "" {
		return Grant{}, ErrRevisionRequired
	}
	release, err := s.lockEvidence(ctx, req)
	if err != nil {
		return Grant{}, err
	}
	defer release()
	derived, err := s.derive(ctx, principal, req)
	if err != nil {
		return Grant{}, err
	}
	if req.Revision != derived.revision {
		return Grant{}, ErrStale
	}
	return s.publish(ctx, principal, derived)
}

// Revalidate checks the stored approval against a freshly derived revision,
// the current authority of both the caller and the original approver, and
// the current destination permission. A missing publication audit row is
// appended from the stored outcome id before the grant is returned. It does
// not write an approval seal and it does not write a file.
func (s *Service) Revalidate(ctx context.Context, principal domain.Principal, req Request) (Grant, error) {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return Grant{}, err
	}
	if req.FirmID != s.installID {
		return Grant{}, ErrUnavailable
	}
	if req.Revision == "" {
		return Grant{}, ErrRevisionRequired
	}
	release, evidenceErr := s.lockEvidence(ctx, req)
	if evidenceErr != nil && !errors.Is(evidenceErr, ErrStale) {
		return Grant{}, evidenceErr
	}
	if release != nil {
		defer release()
	}
	// A stale selection can finish recording an earlier publication. A
	// cancelled upload stops before recovery.
	stored, ok, err := s.recoverPublishedOutcome(ctx, principal, portableimport.Scope{Owner: req.FirmID, Job: req.JobID})
	if errors.Is(err, ErrStale) {
		return Grant{}, ErrStale
	}
	if err != nil {
		return Grant{}, lookupErr(err)
	}
	if !ok {
		return Grant{}, Denial{Reason: ReasonUnverified}
	}
	if evidenceErr != nil {
		return Grant{}, evidenceErr
	}
	derived, err := s.derive(ctx, principal, req)
	if err != nil {
		return Grant{}, err
	}
	if req.Revision != derived.revision || stored.Revision != derived.revision || !sameFacts(stored, derived.approval) {
		return Grant{}, ErrStale
	}
	if err := s.authorizeStored(ctx, domain.ID(stored.AdministratorID)); err != nil {
		return Grant{}, ErrStale
	}
	approver, err := s.storedPrincipal(ctx, domain.ID(stored.AdministratorID))
	if err != nil {
		return Grant{}, ErrStale
	}
	if err := s.authorizeDestination(ctx, approver, derived.approval.MatterID, derived.approval.FolderID); err != nil {
		return Grant{}, ErrStale
	}
	return grantFrom(derived), nil
}

// RecoverPublishedOutcome records the audit for a document approval already
// published to staging. The caller verifies upload ownership.
func (s *Service) RecoverPublishedOutcome(ctx context.Context, principal domain.Principal, scope portableimport.Scope) error {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return err
	}
	if scope.Owner != s.installID {
		return ErrUnavailable
	}
	_, _, err := s.recoverPublishedOutcome(ctx, principal, scope)
	return err
}

func (s *Service) recoverPublishedOutcome(ctx context.Context, principal domain.Principal, scope portableimport.Scope) (portableimport.DocumentApproval, bool, error) {
	return s.repo.RecoverDocumentApprovalOutcome(ctx, scope, func(phase string, approval portableimport.DocumentApproval) error {
		historical, err := s.historicalApproval(ctx, approval)
		if err != nil {
			return err
		}
		if historical {
			if err := portablesource.SettleHistoricalApproval(ctx, s.recorder, approval.IntentAuditID, approval.OutcomeAuditID); err != nil {
				return err
			}
			return ErrStale
		}
		return s.auditPhase(ctx, principal, phase, approval)
	})
}

func (s *Service) lockEvidence(ctx context.Context, req Request) (func(), error) {
	if s.holdEvidence == nil {
		return func() {}, nil
	}
	return s.holdEvidence(ctx, req)
}

type material struct {
	revision string
	approval portableimport.DocumentApproval
}

func (s *Service) publish(ctx context.Context, principal domain.Principal, derived material) (Grant, error) {
	approval, err := newOperation(derived.approval, principal)
	if err != nil {
		return Grant{}, err
	}
	authorize := func() error {
		if err := s.authorizeActor(ctx, principal); err != nil {
			return err
		}
		return s.authorizeDestination(ctx, principal, approval.MatterID, approval.FolderID)
	}
	stored, err := s.repo.PublishDocumentApproval(ctx, portableimport.Scope{Owner: approval.FirmID, Job: approval.JobID}, approval, func(phase string, got portableimport.DocumentApproval) error {
		return s.auditPhase(ctx, principal, phase, got)
	}, authorize, func(pending portableimport.DocumentApproval) (bool, error) {
		return s.canAbandonPending(ctx, pending)
	}, func(previous portableimport.DocumentApproval) (bool, error) {
		historical, err := s.historicalApproval(ctx, previous)
		if err == nil && historical {
			err = portablesource.SettleHistoricalApproval(ctx, s.recorder, previous.IntentAuditID, previous.OutcomeAuditID)
		}
		return historical, err
	})
	if err != nil {
		return Grant{}, storeErr(err)
	}
	derived.approval = stored
	derived.revision = stored.Revision
	return grantFrom(derived), nil
}

func (s *Service) historicalApproval(ctx context.Context, previous portableimport.DocumentApproval) (bool, error) {
	outcome, err := s.recorder.Get(ctx, domain.ID(previous.OutcomeAuditID))
	if err == nil && outcome.Field == "approval_abandoned" {
		return true, nil
	}
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return false, err
	}
	recorder, ok := s.recorder.(interface {
		Historical(context.Context, domain.ID) (bool, error)
	})
	if !ok {
		return false, nil
	}
	for _, id := range []string{previous.IntentAuditID, previous.OutcomeAuditID} {
		historical, err := recorder.Historical(ctx, domain.ID(id))
		if historical || err != nil {
			return historical, err
		}
	}
	if _, err := s.recorder.Get(ctx, domain.ID(previous.IntentAuditID)); !errors.Is(err, repository.ErrNotFound) {
		return false, err
	}
	if errors.Is(err, repository.ErrNotFound) {
		return true, nil
	}
	return false, err
}

func (s *Service) canAbandonPending(ctx context.Context, pending portableimport.DocumentApproval) (bool, error) {
	id := domain.ID(pending.AdministratorID)
	user, err := s.users.Get(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if user.ID != id {
		return false, ErrUnavailable
	}
	if !user.Active || user.MustChangePassword {
		return true, nil
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return false, err
	}
	return !domain.Principal{UserID: id, Roles: roles}.HasRole(domain.RoleAdmin), nil
}

func (s *Service) derive(ctx context.Context, principal domain.Principal, req Request) (material, error) {
	if err := ctx.Err(); err != nil {
		return material{}, err
	}
	if !portableimportDisplay(req.DisplayName) {
		return material{}, Denial{Reason: ReasonRejected}
	}
	if _, err := domain.ParseID(req.MatterID); err != nil {
		return material{}, Denial{Reason: ReasonRejected}
	}
	if req.FolderID != "" {
		if _, err := domain.ParseID(req.FolderID); err != nil {
			return material{}, Denial{Reason: ReasonRejected}
		}
	}
	scope := portableimport.Scope{Owner: req.FirmID, Job: req.JobID}
	snapshot, digest, err := s.repo.OpenSnapshot(ctx, scope)
	if err != nil {
		return material{}, lookupErr(err)
	}
	assoc, ok, err := s.repo.AssociationForDigest(ctx, scope, digest)
	if err != nil {
		return material{}, lookupErr(err)
	}
	if !ok || !bindingMatches(assoc, req) || digest != assoc.ArchiveDigest {
		return material{}, Denial{Reason: ReasonUnverified}
	}
	current, currentOK, err := s.repo.CurrentEvidenceRevision(ctx, req.FirmID, req.EvidenceReference)
	if err != nil {
		return material{}, lookupErr(err)
	}
	if !currentOK || current != assoc.EvidenceRevision {
		return material{}, ErrStale
	}
	evidence, evidenceOK, err := s.repo.Evidence(ctx, req.FirmID, req.EvidenceReference, req.EvidenceRevision)
	if err != nil {
		return material{}, lookupErr(err)
	}
	if !evidenceOK || evidence.SourceSystem != assoc.SourceSystem || evidence.DatasetID != assoc.DatasetID || evidence.Namespace != assoc.Namespace || evidence.Revision != assoc.EvidenceRevision {
		return material{}, Denial{Reason: ReasonUnverified}
	}
	profile, profileOK, err := s.repo.Profile(ctx, req.FirmID, req.ProfileID)
	if err != nil {
		return material{}, lookupErr(err)
	}
	if !profileOK || profile.ID != assoc.ProfileID || profile.SourceSystem != assoc.SourceSystem || profile.DatasetID != assoc.DatasetID || profile.Namespace != assoc.Namespace {
		return material{}, Denial{Reason: ReasonUnverified}
	}
	document, version, err := s.plannedOriginal(ctx, snapshot, req)
	if err != nil {
		return material{}, err
	}
	if err := s.authorizeDestination(ctx, principal, req.MatterID, req.FolderID); err != nil {
		return material{}, err
	}
	approval := portableimport.DocumentApproval{
		ArchiveDigest: digest, FirmID: req.FirmID, JobID: req.JobID, ProfileID: assoc.ProfileID,
		Namespace: assoc.Namespace, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID,
		EvidenceReference: assoc.EvidenceReference, EvidenceRevision: assoc.EvidenceRevision,
		SourceFileID: document.SourceID, SourceVersionID: version.SourceID, OriginalSHA256: version.SHA256,
		SizeBytes: version.SizeBytes, MediaType: version.MediaType, MatterID: document.Matter.DestinationID,
		FolderID: document.Folder.DestinationID, DisplayName: req.DisplayName,
	}
	revision, err := revisionOf(approval)
	if err != nil {
		return material{}, err
	}
	approval.Revision = revision
	return material{revision: revision, approval: approval}, nil
}

func (s *Service) plannedOriginal(ctx context.Context, snapshot []byte, req Request) (portabledocuments.DocumentPlan, portabledocuments.VersionPlan, error) {
	probe, err := portabledocuments.Plan(ctx, bytes.NewReader(snapshot), int64(len(snapshot)), portabledocuments.Mappings{})
	if err != nil {
		return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, planErr(err)
	}
	if probe == nil || len(probe.Documents) != one || probe.CommitAllowed || probe.DomainWrites != none {
		return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, Denial{Reason: ReasonRejected}
	}
	source := probe.Documents[0]
	if source.Contact.SourceID != "" || source.Contact.Withheld != "" || source.Matter.Withheld != "" || source.Folder.Withheld != "" {
		return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, Denial{Reason: ReasonHeld}
	}
	mappings := portabledocuments.Mappings{}
	if source.Matter.SourceID != "" {
		mappings.Matters = []portabledocuments.Mapping{{SourceID: source.Matter.SourceID, DestinationID: req.MatterID}}
	}
	if source.Folder.SourceID != "" {
		if req.FolderID == "" {
			return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, Denial{Reason: ReasonRejected}
		}
		mappings.Folders = []portabledocuments.Mapping{{SourceID: source.Folder.SourceID, DestinationID: req.FolderID}}
	} else if req.FolderID != "" {
		return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, Denial{Reason: ReasonRejected}
	}
	handoff, err := portabledocuments.Plan(ctx, bytes.NewReader(snapshot), int64(len(snapshot)), mappings)
	if err != nil {
		return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, planErr(err)
	}
	review := portabledocuments.Review{Confirmed: true, DisplayName: req.DisplayName, MatterID: req.MatterID, FolderID: req.FolderID}
	document, version, err := portabledocuments.SupportedOriginal(handoff, review)
	if err != nil {
		if handoff != nil && len(handoff.Documents) == one && handoff.Documents[0].Disposition == portabledocuments.DispositionHeld {
			return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, Denial{Reason: ReasonHeld}
		}
		return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, Denial{Reason: ReasonRejected}
	}
	if document.SourceID != source.SourceID || version.SHA256 == "" || version.Number != one {
		return portabledocuments.DocumentPlan{}, portabledocuments.VersionPlan{}, Denial{Reason: ReasonRejected}
	}
	return document, version, nil
}

func planErr(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return Denial{Reason: ReasonRejected}
}

func (s *Service) authorizeDestination(ctx context.Context, principal domain.Principal, matterID, folderID string) error {
	matter, err := domain.ParseID(matterID)
	if err != nil {
		return Denial{Reason: ReasonRejected}
	}
	var folder domain.ID
	if folderID != "" {
		folder, err = domain.ParseID(folderID)
		if err != nil {
			return Denial{Reason: ReasonRejected}
		}
	}
	return destinationErr(s.destinations.AuthorizeDestination(ctx, principal, matter, folder))
}

func bindingMatches(assoc portableimport.Association, req Request) bool {
	return assoc.FirmID == req.FirmID && assoc.JobID == req.JobID && assoc.ProfileID == req.ProfileID &&
		assoc.EvidenceReference == req.EvidenceReference && assoc.EvidenceRevision == req.EvidenceRevision &&
		assoc.ArchiveDigest != "" && assoc.SourceSystem != "" && assoc.DatasetID != "" && assoc.Namespace != ""
}

func revisionOf(approval portableimport.DocumentApproval) (string, error) {
	raw, err := json.Marshal(revisionDocument{
		ArchiveDigest: approval.ArchiveDigest, FirmID: approval.FirmID, JobID: approval.JobID,
		ProfileID: approval.ProfileID, Namespace: approval.Namespace, SourceSystem: approval.SourceSystem,
		DatasetID: approval.DatasetID, EvidenceReference: approval.EvidenceReference, EvidenceRevision: approval.EvidenceRevision,
		SourceFileID: approval.SourceFileID, SourceVersionID: approval.SourceVersionID, OriginalSHA256: approval.OriginalSHA256,
		SizeBytes: approval.SizeBytes, MediaType: approval.MediaType, MatterID: approval.MatterID,
		FolderID: approval.FolderID, DisplayName: approval.DisplayName,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

type revisionDocument struct {
	ArchiveDigest     string `json:"archive_digest"`
	FirmID            string `json:"firm_id"`
	JobID             string `json:"job_id"`
	ProfileID         string `json:"profile_id"`
	Namespace         string `json:"namespace"`
	SourceSystem      string `json:"source_system"`
	DatasetID         string `json:"dataset_id"`
	EvidenceReference string `json:"evidence_reference"`
	EvidenceRevision  string `json:"evidence_revision"`
	SourceFileID      string `json:"source_file_id"`
	SourceVersionID   string `json:"source_version_id"`
	OriginalSHA256    string `json:"original_sha256"`
	SizeBytes         uint64 `json:"size_bytes"`
	MediaType         string `json:"media_type"`
	MatterID          string `json:"matter_id"`
	FolderID          string `json:"folder_id"`
	DisplayName       string `json:"display_name"`
}

func grantFrom(derived material) Grant {
	approval := derived.approval
	return Grant{
		Revision: approval.Revision, FirmID: approval.FirmID, JobID: approval.JobID, ProfileID: approval.ProfileID,
		Namespace: approval.Namespace, SourceSystem: approval.SourceSystem, DatasetID: approval.DatasetID,
		EvidenceReference: approval.EvidenceReference, EvidenceRevision: approval.EvidenceRevision,
		ArchiveDigest: approval.ArchiveDigest, SourceFileID: approval.SourceFileID, SourceVersionID: approval.SourceVersionID,
		OriginalSHA256: approval.OriginalSHA256, SizeBytes: approval.SizeBytes, MediaType: approval.MediaType,
		MatterID: approval.MatterID, FolderID: approval.FolderID, DisplayName: approval.DisplayName,
		CommitAllowed: false, DomainWrites: int(0),
	}
}

func sameFacts(stored, want portableimport.DocumentApproval) bool {
	stored.OperationID, stored.IntentAuditID, stored.OutcomeAuditID, stored.AdministratorID = "", "", "", ""
	want.AdministratorID = ""
	left, err := json.Marshal(stored)
	if err != nil {
		return false
	}
	right, err := json.Marshal(want)
	if err != nil {
		return false
	}
	return bytes.Equal(left, right)
}

func newOperation(approval portableimport.DocumentApproval, principal domain.Principal) (portableimport.DocumentApproval, error) {
	approval.AdministratorID = string(principal.UserID)
	operation, err := domain.NewID()
	if err != nil {
		return portableimport.DocumentApproval{}, err
	}
	intent, err := domain.NewID()
	if err != nil {
		return portableimport.DocumentApproval{}, err
	}
	outcome, err := domain.NewID()
	if err != nil {
		return portableimport.DocumentApproval{}, err
	}
	approval.OperationID = string(operation)
	approval.IntentAuditID = string(intent)
	approval.OutcomeAuditID = string(outcome)
	return approval, nil
}

func portableimportDisplay(name string) bool {
	if name == "" || len(name) > 1<<8-1 || strings.TrimSpace(name) != name {
		return false
	}
	return utf8.ValidString(name) && !strings.ContainsAny(name, "/\\\x00")
}

func (s *Service) auditPhase(ctx context.Context, principal domain.Principal, phase string, approval portableimport.DocumentApproval) error {
	id := domain.ID(approval.IntentAuditID)
	field := "approval_intent"
	switch phase {
	case portableimport.ApprovalPhaseOutcome:
		id = domain.ID(approval.OutcomeAuditID)
		field = "approval_published"
	case portableimport.ApprovalPhaseAbandoned:
		id = domain.ID(approval.OutcomeAuditID)
		field = "approval_abandoned"
	}
	entityID := approvalEntityID(approval.FirmID, approval.JobID)
	trace, err := s.approvalTrace(ctx, approval)
	if err != nil {
		return err
	}
	reason := "document import approval"
	if phase != portableimport.ApprovalPhaseIntent {
		intent, err := s.recorder.Get(ctx, domain.ID(approval.IntentAuditID))
		if phase == portableimport.ApprovalPhaseAbandoned && errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("portable document approval audit intent unavailable: %w", err)
		}
		if intent.ActorID != domain.ID(approval.AdministratorID) || intent.Entity != auditEntity ||
			intent.EntityID != entityID || intent.Field != "approval_intent" || intent.NewValue != trace {
			return errors.New("portable document approval audit intent does not match the seal")
		}
		principal = principalFromAudit(intent)
		reason = intent.Reason
	}
	var intentLink string
	if phase != portableimport.ApprovalPhaseIntent {
		intentLink = approval.IntentAuditID
	}
	return s.record(ctx, principal, audit.Change{
		ID: id, Entity: auditEntity, EntityID: entityID, Field: field,
		Old: intentLink, New: trace, Reason: reason,
	})
}

func approvalEntityID(firmID, jobID string) domain.ID {
	sum := sha256.Sum256([]byte(auditEntity + "\x00" + firmID + "\x00" + jobID))
	return domain.ID(hex.EncodeToString(sum[:]))
}

func principalFromAudit(row domain.AuditEntry) domain.Principal {
	principal := domain.Principal{UserID: row.ActorID, Source: domain.ActorSource(row.Source)}
	for _, role := range strings.Split(row.Role, ",") {
		if role == "" {
			continue
		}
		principal.Roles = append(principal.Roles, domain.Role(role))
	}
	return principal
}

func (s *Service) approvalTrace(ctx context.Context, approval portableimport.DocumentApproval) (string, error) {
	assoc, ok, err := s.repo.LockedAssociation(portableimport.Scope{Owner: approval.FirmID, Job: approval.JobID})
	if err != nil || !ok || assoc.OutcomeAuditID == "" {
		return "", fmt.Errorf("portable document approval audit failed: verified binding is unavailable")
	}
	if assoc.ProfileID != approval.ProfileID || assoc.EvidenceReference != approval.EvidenceReference ||
		assoc.EvidenceRevision != approval.EvidenceRevision || assoc.ArchiveDigest != approval.ArchiveDigest ||
		assoc.SourceSystem != approval.SourceSystem || assoc.DatasetID != approval.DatasetID {
		return "", errors.New("portable document approval audit failed: verified binding does not match the seal")
	}
	if err := s.ensureBindingPublished(ctx, assoc); err != nil {
		return "", err
	}
	return strings.Join([]string{
		"revision=" + approval.Revision,
		"profile=" + assoc.ProfileID,
		"evidence=" + assoc.EvidenceReference,
		"evidence_revision=" + assoc.EvidenceRevision,
		"binding=" + assoc.OutcomeAuditID,
	}, " "), nil
}

func (s *Service) ensureBindingPublished(ctx context.Context, assoc portableimport.Association) error {
	row, err := s.recorder.Get(ctx, domain.ID(assoc.OutcomeAuditID))
	if err != nil {
		return fmt.Errorf("portable document approval audit failed: source binding publication is not durable: %w", err)
	}
	if !portablesource.MatchesPublishedAssociationAudit(row, assoc) {
		return errors.New("portable document approval audit failed: source binding outcome does not match the seal")
	}
	return nil
}

func (s *Service) record(ctx context.Context, principal domain.Principal, change audit.Change) error {
	check := func(row domain.AuditEntry) error {
		if row.Entity != change.Entity || row.EntityID != change.EntityID || row.Field != change.Field {
			return ErrConflict
		}
		return nil
	}
	if row, err := s.recorder.Get(ctx, change.ID); err == nil {
		return check(row)
	} else if !errors.Is(err, repository.ErrNotFound) {
		return fmt.Errorf("portable document approval audit failed: %w", err)
	}
	if _, err := s.recorder.Record(ctx, principal, change); err != nil {
		if row, getErr := s.recorder.Get(ctx, change.ID); getErr == nil {
			return check(row)
		}
		return fmt.Errorf("portable document approval audit failed: %w", err)
	}
	return nil
}

func lookupErr(err error) error {
	if err == nil || errors.Is(err, portableimport.ErrKeyUnavailable) {
		return err
	}
	return ErrUnavailable
}

func storeErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrUnavailable), errors.Is(err, ErrStale), errors.Is(err, ErrConflict), errors.Is(err, ErrDenied), errors.Is(err, ErrRevisionRequired):
		return err
	case errors.Is(err, portableimport.ErrDocumentApprovalConflict):
		return ErrConflict
	case errors.Is(err, portableimport.ErrEvidenceNotCurrent):
		return ErrStale
	case errors.Is(err, portableimport.ErrNotPublished), errors.Is(err, portableimport.ErrCancelled), errors.Is(err, portableimport.ErrScope), errors.Is(err, portableimport.ErrCorrupt):
		return ErrUnavailable
	default:
		return fmt.Errorf("portable document approval was not stored: %w", err)
	}
}
