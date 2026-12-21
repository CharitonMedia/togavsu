package portableapproval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

const (
	auditEntity = "portable_contact_approval"

	// ReasonHeld means a selected contact is staged as held.
	ReasonHeld = "held"
	// ReasonRejected means a selected id is not a ready supported contact.
	ReasonRejected = "rejected"
	// ReasonUnmapped means the contact depends on a destination mapping this
	// process cannot source.
	ReasonUnmapped = "unmapped"
	// ReasonUnverified means the archive has no current verified binding for
	// the requested profile and evidence.
	ReasonUnverified = "unverified"
	// ReasonUnauthorized means the contact needs authority the caller does not
	// currently have. The denial does not include the protected value.
	ReasonUnauthorized = "unauthorized"

	entityContacts    = "contacts"
	postingReady      = "not_applicable"
	dispositionReady  = "inserted"
	dispositionReplay = "unchanged"
)

var unmappedProjectionKeys = []string{"created_by", "created_module_id", "created_workflow_id"}

// ErrUnavailable is the only result returned to a caller who is not a current
// trusted administrator with contact write authority. It is also used when
// the job cannot be read. The text does not say whether an approval exists.
var ErrUnavailable = errors.New("portable contact approval is unavailable")

// ErrRevisionRequired means an authorized caller tried to approve or revalidate
// without the preview revision.
var ErrRevisionRequired = errors.New("portable contact approval requires the preview revision")

// ErrStale means the requested revision is not the revision derived now.
var ErrStale = errors.New("portable contact approval revision is stale")

// ErrConflict means a different live approval is already stored for this job.
var ErrConflict = errors.New("portable contact approval conflicts with the stored revision")

// ErrDenied means an authorized caller selected a contact this boundary will
// not approve. The error text does not include the contact.
var ErrDenied = errors.New("portable contact approval was denied")

// ErrRequiredCustomFields means the destination needs custom values that
// the portable contact writer cannot yet supply.
var ErrRequiredCustomFields = errors.New("portable contacts require destination custom fields")

// Denial is a refused selection. SourceID is the caller's own id. Reason is
// one of the Reason constants. Error does not include either field.
type Denial struct {
	Reason   string
	SourceID string
}

func (d Denial) Error() string { return ErrDenied.Error() }

func (d Denial) Is(target error) bool { return target == ErrDenied }

// ShownContact is one eligible new contact the caller may see. Name and Kind
// come from the staged projection. SensitiveOnFile reports that an identifier
// is present only when this caller may know that; the identifier value is not
// included. Disposition is the staged disposition.
type ShownContact struct {
	SourceID        string
	Name            string
	Kind            string
	Disposition     string
	SensitiveOnFile bool
}

// Offer is the authorized view of eligible new contacts. Revision is the
// preview revision for SourceIDs exactly. EligibleRevision covers the full
// eligible order, including on subset offers. Eligible and Shown list every new
// contact the caller may select. An empty Selection.SourceIDs means that
// whole list. StoredState is the seal on disk. CommitAllowed is false and
// DomainWrites is zero. Shown does not include identifier values.
type Offer struct {
	Revision         string
	EligibleRevision string
	SourceIDs        []string
	Eligible         []string
	Shown            []ShownContact
	UnmappedContacts int
	Current          bool
	StoredState      string
	StoredRevision   string
	StoredSourceIDs  []string
	CommitAllowed    bool
	DomainWrites     int
}

// Selection is the contacts an administrator asks to approve. Revision is
// required for Approve and Revalidate. Empty SourceIDs approve nothing.
// Offer treats empty SourceIDs as every eligible new contact.
type Selection struct {
	FirmID            string
	JobID             string
	ProfileID         string
	EvidenceReference string
	EvidenceRevision  string
	SourceIDs         []string
	Revision          string
}

// ContactFact identifies one approved contact without its projection.
type ContactFact struct {
	SourceID         string
	ProjectionSHA256 string
}

// Grant is the narrow contract a later transactional contacts writer may read.
// CommitAllowed is false and DomainWrites is zero. This package does not insert
// contacts. The writer is expected to call Revalidate in its own transaction
// and to refuse the grant when that call fails.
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
	FormatVersion     string
	SchemaSHA256      string
	TableVersion      string
	SourceIDs         []string
	Contacts          []ContactFact
	SensitiveContact  bool
	CommitAllowed     bool
	DomainWrites      int
}

// Service approves selected ready contacts on a verified portable preview.
type Service struct {
	repo         *portableimport.Repository
	users        UserDirectory
	gate         portablesource.FirmGate
	contracts    ContractReader
	recorder     Recorder
	installID    string
	holdEvidence func(context.Context, Selection) (func(), error)
}

// New requires staging, a user directory, and audit. A nil contract reader
// uses the installed contacts contract. A missing dependency is an error.
func New(repo *portableimport.Repository, users UserDirectory, contracts ContractReader, recorder Recorder) (*Service, error) {
	return NewWithEvidence(repo, users, contracts, recorder, nil)
}

// NewWithEvidence adds the installation's shared evidence check and exclusion.
func NewWithEvidence(repo *portableimport.Repository, users UserDirectory, contracts ContractReader, recorder Recorder, holdEvidence func(context.Context, Selection) (func(), error)) (*Service, error) {
	if repo == nil || users == nil || recorder == nil {
		return nil, errors.New("portable contact approval requires staging, users, and audit")
	}
	gate, err := installGate(users, repo.InstallationID())
	if err != nil {
		return nil, err
	}
	if contracts == nil {
		contracts = installedContract{}
	}
	svc := &Service{repo: repo, users: users, gate: gate, contracts: contracts, recorder: recorder, installID: repo.InstallationID(), holdEvidence: holdEvidence}
	repo.SetContactApprovalAbandon(func(ctx context.Context, approval portableimport.ContactApproval) error {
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

func (s *Service) lockEvidence(ctx context.Context, sel Selection) (func(), error) {
	if s.holdEvidence == nil {
		return func() {}, nil
	}
	return s.holdEvidence(ctx, sel)
}

// Recorder is the append-only audit log.
type Recorder interface {
	Get(ctx context.Context, id domain.ID) (domain.AuditEntry, error)
	Record(ctx context.Context, principal domain.Principal, change audit.Change) (domain.AuditEntry, error)
}

// Offer derives the preview revision for eligible new contacts and reads the
// stored seal. It does not store an approval and it does not write a contact.
// A requested id that is not an eligible new contact is denied. Stale evidence
// returns the stored seal with Current false when the caller did not name ids.
func (s *Service) Offer(ctx context.Context, principal domain.Principal, sel Selection) (Offer, error) {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return Offer{}, err
	}
	if sel.FirmID != s.installID {
		return Offer{}, ErrUnavailable
	}
	release, err := s.lockEvidence(ctx, sel)
	if err != nil {
		if errors.Is(err, ErrStale) && len(sel.SourceIDs) == 0 {
			return s.storedOffer(ctx, sel)
		}
		return Offer{}, err
	}
	defer release()
	if err := s.checkDestinationFields(ctx); err != nil {
		return Offer{}, err
	}
	bound, err := s.boundPreview(ctx, sel)
	if err != nil {
		if len(sel.SourceIDs) != 0 || (!errors.Is(err, ErrStale) && !errors.Is(err, ErrDenied)) {
			return Offer{}, err
		}
		offer, storedErr := s.storedOffer(ctx, sel)
		if storedErr != nil {
			return Offer{}, storedErr
		}
		return offer, nil
	}
	if err := s.ensureBindingPublished(ctx, bound.assoc); err != nil {
		return Offer{}, err
	}
	offer, err := s.storedForDigest(ctx, sel, bound.digest)
	if err != nil {
		return Offer{}, err
	}
	shown, unmapped, err := s.eligibleShown(ctx, principal, bound)
	if err != nil {
		return Offer{}, err
	}
	eligible := make([]string, len(shown))
	for i, contact := range shown {
		eligible[i] = contact.SourceID
	}
	selected := eligible
	if len(sel.SourceIDs) > 0 {
		selected, err = selectedIDs(sel.SourceIDs)
		if err != nil {
			return Offer{}, err
		}
		if !subsetIDs(selected, eligible) {
			return Offer{}, Denial{Reason: ReasonRejected}
		}
	}
	offer.Eligible = eligible
	offer.Shown = shown
	offer.UnmappedContacts = unmapped
	if len(selected) == 0 {
		offer.Current = true
		return offer, nil
	}
	sel.SourceIDs = selected
	derived, err := s.deriveFrom(ctx, sel, bound)
	if err != nil {
		return Offer{}, err
	}
	if err := s.guardSensitive(ctx, principal.UserID, derived.approval.Sensitive); err != nil {
		return Offer{}, err
	}
	offer.Current = true
	offer.Revision = derived.revision
	offer.EligibleRevision = derived.revision
	if !slices.Equal(selected, eligible) {
		sel.SourceIDs = eligible
		fullOffer, err := s.deriveFrom(ctx, sel, bound)
		if err != nil {
			return Offer{}, err
		}
		offer.EligibleRevision = fullOffer.revision
	}
	offer.SourceIDs = append([]string(nil), selected...)
	return offer, nil
}

func (s *Service) storedOffer(ctx context.Context, sel Selection) (Offer, error) {
	stored, state, err := s.repo.ReadContactApprovalState(ctx, portableimport.Scope{Owner: sel.FirmID, Job: sel.JobID})
	if err != nil {
		return Offer{}, lookupErr(err)
	}
	return s.activeStoredOffer(ctx, stored, state)
}

func (s *Service) storedForDigest(ctx context.Context, sel Selection, digest string) (Offer, error) {
	stored, state, err := s.repo.ContactApprovalForDigest(ctx, portableimport.Scope{Owner: sel.FirmID, Job: sel.JobID}, digest)
	if err != nil {
		return Offer{}, lookupErr(err)
	}
	return s.activeStoredOffer(ctx, stored, state)
}

func (s *Service) activeStoredOffer(ctx context.Context, stored portableimport.ContactApproval, state string) (Offer, error) {
	if state != portableimport.ContactApprovalNone {
		historical, err := s.historicalApproval(ctx, stored)
		if err != nil {
			return Offer{}, err
		}
		if historical {
			state = portableimport.ContactApprovalNone
		}
	}
	return offerFromStored(stored, state), nil
}

func (s *Service) historicalApproval(ctx context.Context, stored portableimport.ContactApproval) (bool, error) {
	outcome, err := s.recorder.Get(ctx, domain.ID(stored.OutcomeAuditID))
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
	for _, id := range []string{stored.IntentAuditID, stored.OutcomeAuditID} {
		historical, err := recorder.Historical(ctx, domain.ID(id))
		if historical || err != nil {
			return historical, err
		}
	}
	if _, err := s.recorder.Get(ctx, domain.ID(stored.IntentAuditID)); !errors.Is(err, repository.ErrNotFound) {
		return false, err
	}
	if errors.Is(err, repository.ErrNotFound) {
		return true, nil
	}
	return false, err
}

func offerFromStored(stored portableimport.ContactApproval, state string) Offer {
	offer := Offer{StoredState: state, CommitAllowed: false, DomainWrites: int(0)}
	if state == portableimport.ContactApprovalNone {
		return offer
	}
	offer.StoredRevision = stored.Revision
	offer.StoredSourceIDs = make([]string, len(stored.Contacts))
	for i, contact := range stored.Contacts {
		offer.StoredSourceIDs[i] = contact.SourceID
	}
	return offer
}

// Revision derives the preview revision for this selection. It does not store
// an approval.
func (s *Service) Revision(ctx context.Context, principal domain.Principal, sel Selection) (string, error) {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return "", err
	}
	if sel.FirmID != s.installID {
		return "", ErrUnavailable
	}
	release, err := s.lockEvidence(ctx, sel)
	if err != nil {
		return "", err
	}
	defer release()
	if err := s.checkDestinationFields(ctx); err != nil {
		return "", err
	}
	derived, err := s.derive(ctx, sel)
	if err != nil {
		return "", err
	}
	if err := s.guardSensitive(ctx, principal.UserID, derived.approval.Sensitive); err != nil {
		return "", err
	}
	return derived.revision, nil
}

// Approve stores the approval for the exact revision in sel. A second call
// with that same revision finishes a pending seal or returns the stored one.
func (s *Service) Approve(ctx context.Context, principal domain.Principal, sel Selection) (Grant, error) {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return Grant{}, err
	}
	if sel.FirmID != s.installID {
		return Grant{}, ErrUnavailable
	}
	if sel.Revision == "" {
		return Grant{}, ErrRevisionRequired
	}
	release, err := s.lockEvidence(ctx, sel)
	if err != nil {
		return Grant{}, err
	}
	defer release()
	if err := s.checkDestinationFields(ctx); err != nil {
		return Grant{}, err
	}
	derived, err := s.derive(ctx, sel)
	if err != nil {
		return Grant{}, err
	}
	if sel.Revision != derived.revision {
		return Grant{}, ErrStale
	}
	if err := s.guardSensitive(ctx, principal.UserID, derived.approval.Sensitive); err != nil {
		return Grant{}, err
	}
	return s.publish(ctx, principal, derived)
}

func (s *Service) checkDestinationFields(ctx context.Context) error {
	destination, ok := s.recorder.(interface {
		ContactDestinationNeedsCustomFields(context.Context) (bool, error)
	})
	if !ok {
		return nil
	}
	required, err := destination.ContactDestinationNeedsCustomFields(ctx)
	if err != nil {
		return ErrUnavailable
	}
	if required {
		return ErrRequiredCustomFields
	}
	return nil
}

// Revalidate checks the stored approval against a freshly derived revision
// and the current authority of both the caller and the original approver.
// A missing publication audit row is appended from the stored outcome id
// before the grant is returned. If that append fails, the call returns an
// error and no grant. It does not write an approval seal and it does not
// write a contact.
func (s *Service) Revalidate(ctx context.Context, principal domain.Principal, sel Selection) (Grant, error) {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return Grant{}, err
	}
	if sel.FirmID != s.installID {
		return Grant{}, ErrUnavailable
	}
	if sel.Revision == "" {
		return Grant{}, ErrRevisionRequired
	}
	release, evidenceErr := s.lockEvidence(ctx, sel)
	if evidenceErr != nil && !errors.Is(evidenceErr, ErrStale) {
		return Grant{}, evidenceErr
	}
	if release != nil {
		defer release()
	}
	// A stale selection can finish recording an earlier publication. A
	// cancelled upload stops before recovery.
	stored, ok, err := s.recoverPublishedOutcome(ctx, principal, portableimport.Scope{Owner: sel.FirmID, Job: sel.JobID})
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
	derived, err := s.derive(ctx, sel)
	if err != nil {
		return Grant{}, err
	}
	if sel.Revision != derived.revision || stored.Revision != derived.revision || !sameSelection(stored, derived.approval) {
		return Grant{}, ErrStale
	}
	if err := s.authorizeStored(ctx, domain.ID(stored.AdministratorID)); err != nil {
		return Grant{}, ErrStale
	}
	if err := s.guardSensitive(ctx, principal.UserID, derived.approval.Sensitive); err != nil {
		return Grant{}, err
	}
	if derived.approval.Sensitive {
		if err := s.guardSensitive(ctx, domain.ID(stored.AdministratorID), true); err != nil {
			return Grant{}, ErrStale
		}
	}
	return grantFrom(derived), nil
}

// RecoverPublishedOutcome records the outcome of an already sealed approval.
// The caller verifies upload ownership. This method issues no commit grant.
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

func (s *Service) recoverPublishedOutcome(ctx context.Context, principal domain.Principal, scope portableimport.Scope) (portableimport.ContactApproval, bool, error) {
	return s.repo.RecoverContactApprovalOutcome(ctx, scope, func(phase string, approval portableimport.ContactApproval) error {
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

// AuthorizeSelection checks the caller and the recorded approver again. It
// does not read or write the staged job, so a caller that already holds the
// evidence and scope locks can use it without taking those locks a second time.
func (s *Service) AuthorizeSelection(ctx context.Context, principal domain.Principal, approver domain.ID, sensitive bool) error {
	if err := s.authorizeActor(ctx, principal); err != nil {
		return err
	}
	if approver.IsZero() {
		return ErrUnavailable
	}
	if err := s.authorizeStored(ctx, approver); err != nil {
		return ErrStale
	}
	if err := s.guardSensitive(ctx, principal.UserID, sensitive); err != nil {
		return err
	}
	if sensitive {
		if err := s.guardSensitive(ctx, approver, true); err != nil {
			return ErrStale
		}
	}
	return nil
}

type material struct {
	revision string
	approval portableimport.ContactApproval
}

func (s *Service) publish(ctx context.Context, principal domain.Principal, derived material) (Grant, error) {
	approval, err := newOperation(derived.approval, principal)
	if err != nil {
		return Grant{}, err
	}
	expected := Contract{FormatVersion: approval.FormatVersion, SchemaSHA256: approval.SchemaSHA256, TableVersion: approval.TableVersion}
	authorize := func() error {
		if err := s.authorizeActor(ctx, principal); err != nil {
			return err
		}
		if err := s.checkDestinationFields(ctx); err != nil {
			return err
		}
		contract, err := s.contracts.ContactsContract(ctx)
		if err != nil || contract != expected {
			return ErrStale
		}
		return nil
	}
	stored, err := s.repo.PublishContactApproval(ctx, portableimport.Scope{Owner: approval.FirmID, Job: approval.JobID}, approval, func(phase string, got portableimport.ContactApproval) error {
		return s.auditPhase(ctx, principal, phase, got)
	}, authorize, func(pending portableimport.ContactApproval) (bool, error) {
		return s.canAbandonPending(ctx, pending)
	}, func(stored portableimport.ContactApproval) (bool, error) {
		historical, err := s.historicalApproval(ctx, stored)
		if err == nil && historical {
			err = portablesource.SettleHistoricalApproval(ctx, s.recorder, stored.IntentAuditID, stored.OutcomeAuditID)
		}
		return historical, err
	})
	if err != nil {
		return Grant{}, storeErr(err)
	}
	derived.approval = stored
	return grantFrom(derived), nil
}

// canAbandonPending distinguishes a revoked approver from an identity-store
// failure. It runs under the staging lock before the old intent is abandoned.
func (s *Service) canAbandonPending(ctx context.Context, pending portableimport.ContactApproval) (bool, error) {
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
	principal := domain.Principal{UserID: id, Roles: roles}
	return !principal.HasRole(domain.RoleAdmin) || (pending.Sensitive && !sensitiveAllowed(principal)), nil
}

func (s *Service) derive(ctx context.Context, sel Selection) (material, error) {
	if err := ctx.Err(); err != nil {
		return material{}, err
	}
	ids, err := selectedIDs(sel.SourceIDs)
	if err != nil {
		return material{}, err
	}
	bound, err := s.boundPreview(ctx, sel)
	if err != nil {
		return material{}, err
	}
	sel.SourceIDs = ids
	return s.deriveFrom(ctx, sel, bound)
}

type boundPreviewResult struct {
	scope       portableimport.Scope
	assoc       portableimport.Association
	preview     portableimport.Preview
	digest      string
	projections map[string][]byte
}

func (s *Service) deriveFrom(ctx context.Context, sel Selection, bound boundPreviewResult) (material, error) {
	contract, err := s.contracts.ContactsContract(ctx)
	if err != nil {
		return material{}, ErrUnavailable
	}
	if contract.FormatVersion == "" || len(contract.SchemaSHA256) != hex.EncodedLen(sha256.Size) || contract.TableVersion == "" {
		return material{}, ErrUnavailable
	}
	contacts, sensitive, err := readyContacts(bound.preview, bound.projections, sel.SourceIDs)
	if err != nil {
		return material{}, err
	}
	approval := portableimport.ContactApproval{
		ArchiveDigest: bound.digest, FirmID: sel.FirmID, JobID: sel.JobID, ProfileID: bound.assoc.ProfileID,
		Namespace: bound.assoc.Namespace, SourceSystem: bound.assoc.SourceSystem, DatasetID: bound.assoc.DatasetID,
		EvidenceReference: bound.assoc.EvidenceReference, EvidenceRevision: bound.assoc.EvidenceRevision,
		FormatVersion: contract.FormatVersion, SchemaSHA256: contract.SchemaSHA256, TableVersion: contract.TableVersion,
		Sensitive: sensitive, Contacts: contacts,
	}
	revision, err := revisionOf(approval)
	if err != nil {
		return material{}, err
	}
	approval.Revision = revision
	return material{revision: revision, approval: approval}, nil
}

func (s *Service) boundPreview(ctx context.Context, sel Selection) (boundPreviewResult, error) {
	scope := portableimport.Scope{Owner: sel.FirmID, Job: sel.JobID}
	preview, digest, projections, err := s.repo.StagedContacts(ctx, scope)
	if err != nil {
		return boundPreviewResult{}, lookupErr(err)
	}
	assoc, ok, err := s.repo.AssociationForDigest(ctx, scope, digest)
	if err != nil {
		return boundPreviewResult{}, lookupErr(err)
	}
	if !ok || !bindingMatches(assoc, sel) || digest != assoc.ArchiveDigest {
		return boundPreviewResult{}, Denial{Reason: ReasonUnverified}
	}
	current, currentOK, err := s.repo.CurrentEvidenceRevision(ctx, sel.FirmID, sel.EvidenceReference)
	if err != nil {
		return boundPreviewResult{}, lookupErr(err)
	}
	if !currentOK || current != assoc.EvidenceRevision {
		return boundPreviewResult{}, ErrStale
	}
	evidence, evidenceOK, err := s.repo.Evidence(ctx, sel.FirmID, sel.EvidenceReference, sel.EvidenceRevision)
	if err != nil {
		return boundPreviewResult{}, lookupErr(err)
	}
	if !evidenceOK || evidence.SourceSystem != assoc.SourceSystem || evidence.DatasetID != assoc.DatasetID || evidence.Namespace != assoc.Namespace || evidence.Revision != assoc.EvidenceRevision {
		return boundPreviewResult{}, Denial{Reason: ReasonUnverified}
	}
	profile, profileOK, err := s.repo.Profile(ctx, sel.FirmID, sel.ProfileID)
	if err != nil {
		return boundPreviewResult{}, lookupErr(err)
	}
	if !profileOK || profile.ID != assoc.ProfileID || profile.SourceSystem != assoc.SourceSystem || profile.DatasetID != assoc.DatasetID || profile.Namespace != assoc.Namespace {
		return boundPreviewResult{}, Denial{Reason: ReasonUnverified}
	}
	return boundPreviewResult{scope: scope, assoc: assoc, preview: preview, digest: digest, projections: projections}, nil
}

// eligibleShown lists staged contacts that are new, ready, and free of unmapped
// fields. A sensitive contact is omitted when the caller cannot write it.
// The projection value of an identifier is not copied out.
func (s *Service) eligibleShown(ctx context.Context, principal domain.Principal, bound boundPreviewResult) ([]ShownContact, int, error) {
	if archiveIntegrityBlocked(bound.preview) {
		return nil, 0, nil
	}
	stored, err := s.storedPrincipal(ctx, principal.UserID)
	if err != nil {
		return nil, 0, ErrUnavailable
	}
	mention := sensitiveReadable(stored)
	findings := map[string]struct{}{}
	for _, finding := range bound.preview.Findings {
		if finding.Entity == entityContacts && finding.SourceID != "" {
			findings[finding.SourceID] = struct{}{}
		}
	}
	var shown []ShownContact
	var unmappedCount int
	for _, record := range bound.preview.Records {
		if record.Identity.Entity != entityContacts || record.Disposition != dispositionReady {
			continue
		}
		id := record.Identity.SourceID
		if _, found := findings[id]; found || record.Posting != postingReady || len(record.ExportIDs) == 0 {
			continue
		}
		projection := bound.projections[id]
		if len(projection) == 0 {
			continue
		}
		sensitive, unmapped, err := classifyProjection(projection)
		if err != nil {
			continue
		}
		if sensitive {
			if err := s.guardSensitive(ctx, principal.UserID, true); err != nil {
				if errors.Is(err, ErrUnavailable) {
					return nil, 0, err
				}
				continue
			}
		}
		if unmapped {
			// The count follows the same visibility rules as the contact list.
			if !sensitive || mention {
				unmappedCount++
			}
			continue
		}
		contact := shownContact(id, record.Disposition, projection, sensitive && mention)
		shown = append(shown, contact)
	}
	slices.SortFunc(shown, func(a, b ShownContact) int { return strings.Compare(a.SourceID, b.SourceID) })
	out := shown[:0]
	var previous string
	for _, contact := range shown {
		if contact.SourceID == previous {
			continue
		}
		previous = contact.SourceID
		out = append(out, contact)
	}
	return out, unmappedCount, nil
}

func shownContact(id, disposition string, projection []byte, mention bool) ShownContact {
	var body struct {
		Kind     string `json:"kind"`
		FullName string `json:"full_name"`
	}
	_ = json.Unmarshal(projection, &body)
	contact := ShownContact{SourceID: id, Disposition: disposition, SensitiveOnFile: mention}
	if body.Kind == "person" || body.Kind == "organization" {
		contact.Kind = body.Kind
	}
	if displayableName(body.FullName) {
		contact.Name = body.FullName
	}
	return contact
}

func displayableName(name string) bool {
	if name == "" || strings.Contains(name, "\x00") || strings.TrimSpace(name) == "" {
		return false
	}
	return utf8.ValidString(name)
}

func sensitiveReadable(principal domain.Principal) bool {
	decision := domain.Decide(principal, domain.AccessInput{Resource: domain.ResSensitiveContact, Action: domain.ActionRead})
	return decision.Allow && !decision.Redact
}

func subsetIDs(ids, eligible []string) bool {
	seen := make(map[string]struct{}, len(eligible))
	for _, id := range eligible {
		seen[id] = struct{}{}
	}
	for _, id := range ids {
		if _, ok := seen[id]; !ok {
			return false
		}
	}
	return true
}

// Archive integrity failures prevent approval of every record in the upload.
// An unsupported projection can still leave an independent contact eligible.
func archiveIntegrityBlocked(preview portableimport.Preview) bool {
	for _, finding := range preview.Findings {
		switch finding.Code {
		case "checksum_mismatch", "size_mismatch", "reconciliation_mismatch", "unreferenced_document":
			return true
		case "malformed_record":
			// Staged previews use this code when a quarantined version
			// includes bytes, alongside other invalid file-version shapes.
			if finding.Entity == "file_versions" {
				return true
			}
		}
	}
	return false
}

func readyContacts(preview portableimport.Preview, projections map[string][]byte, ids []string) ([]portableimport.ApprovedContact, bool, error) {
	if archiveIntegrityBlocked(preview) {
		return nil, false, Denial{Reason: ReasonRejected}
	}
	staged := map[string]portableimport.StagedRecord{}
	for _, record := range preview.Records {
		if record.Identity.Entity == entityContacts {
			staged[record.Identity.SourceID] = record
		}
	}
	findings := map[string]struct{}{}
	for _, finding := range preview.Findings {
		if finding.Entity == entityContacts && finding.SourceID != "" {
			findings[finding.SourceID] = struct{}{}
		}
	}
	contacts := make([]portableimport.ApprovedContact, 0, len(ids))
	sensitive := false
	for _, id := range ids {
		record, ok := staged[id]
		if !ok {
			return nil, false, Denial{Reason: ReasonRejected, SourceID: id}
		}
		switch record.Disposition {
		case dispositionReady, dispositionReplay:
		case "held":
			return nil, false, Denial{Reason: ReasonHeld, SourceID: id}
		default:
			return nil, false, Denial{Reason: ReasonRejected, SourceID: id}
		}
		if _, found := findings[id]; found || record.Posting != postingReady || record.Identity.Entity != entityContacts {
			return nil, false, Denial{Reason: ReasonRejected, SourceID: id}
		}
		projection := projections[id]
		if len(projection) == 0 {
			return nil, false, Denial{Reason: ReasonRejected, SourceID: id}
		}
		hasSensitive, unmapped, err := classifyProjection(projection)
		if err != nil {
			return nil, false, Denial{Reason: ReasonRejected, SourceID: id}
		}
		if unmapped {
			return nil, false, Denial{Reason: ReasonUnmapped, SourceID: id}
		}
		if hasSensitive {
			sensitive = true
		}
		sum := sha256.Sum256(projection)
		exports := append([]string(nil), record.ExportIDs...)
		slices.Sort(exports)
		if len(exports) == 0 {
			return nil, false, Denial{Reason: ReasonRejected, SourceID: id}
		}
		contacts = append(contacts, portableimport.ApprovedContact{
			SourceID: id, ProjectionSHA256: hex.EncodeToString(sum[:]), Disposition: record.Disposition, ExportIDs: exports,
		})
	}
	return contacts, sensitive, nil
}

func classifyProjection(raw []byte) (sensitive, unmapped bool, err error) {
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil {
		return false, false, errors.New("projection")
	}
	var name string
	if json.Unmarshal(body["full_name"], &name) != nil || !portabledata.ValidContactName(name) {
		return false, false, errors.New("invalid contact name projection")
	}
	if _, ok := body["ssn_ein"]; ok {
		sensitive = true
	}
	for _, key := range unmappedProjectionKeys {
		// Exports include optional provenance fields as empty strings. Only
		// a claimed source identifier needs a destination mapping.
		if value, ok := body[key]; ok && string(value) != `""` {
			return sensitive, true, nil
		}
	}
	if _, ok := body["unresolved_source_fields"]; ok {
		return sensitive, true, nil
	}
	if _, ok := body["history"]; ok {
		// Withheld history means the channel lists are not the retained rows.
		return sensitive, true, nil
	}
	if value, ok := body["custom_fields"]; ok {
		var fields []json.RawMessage
		if err := json.Unmarshal(value, &fields); err != nil {
			return false, false, errors.New("custom fields projection")
		}
		unmapped = len(fields) != 0
	}
	if unmapped || unsupportedChannels(body["emails"], false) || unsupportedChannels(body["phones"], false) ||
		unsupportedChannels(body["addresses"], true) {
		return sensitive, true, nil
	}
	return sensitive, unmapped, nil
}

// The contact writer can retain one primary row per channel. Only addresses
// can also retain an end date.
func unsupportedChannels(raw json.RawMessage, supportsEndDate bool) bool {
	if len(raw) == 0 {
		return false
	}
	var rows []struct {
		Primary     bool    `json:"primary"`
		EffectiveTo *string `json:"effective_to"`
	}
	if json.Unmarshal(raw, &rows) != nil {
		return true
	}
	var primarySeen bool
	for _, row := range rows {
		if !supportsEndDate && row.EffectiveTo != nil && *row.EffectiveTo != "" {
			return true
		}
		if row.Primary {
			if primarySeen {
				return true
			}
			primarySeen = true
		}
	}
	return false
}

func selectedIDs(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, Denial{Reason: ReasonRejected}
	}
	out := append([]string(nil), ids...)
	slices.Sort(out)
	var previous string
	for _, id := range out {
		if id == "" || len(id) > 1<<10 || id != strings.TrimSpace(id) || strings.Contains(id, "\x00") || id == previous {
			return nil, Denial{Reason: ReasonRejected, SourceID: id}
		}
		previous = id
	}
	return out, nil
}

func bindingMatches(assoc portableimport.Association, sel Selection) bool {
	return assoc.FirmID == sel.FirmID && assoc.JobID == sel.JobID && assoc.ProfileID == sel.ProfileID &&
		assoc.EvidenceReference == sel.EvidenceReference && assoc.EvidenceRevision == sel.EvidenceRevision &&
		assoc.ArchiveDigest != "" && assoc.SourceSystem != "" && assoc.DatasetID != "" && assoc.Namespace != ""
}

func revisionOf(approval portableimport.ContactApproval) (string, error) {
	contacts := make([]revisionContact, len(approval.Contacts))
	for i, contact := range approval.Contacts {
		contacts[i] = revisionContact{
			SourceID: contact.SourceID, ProjectionSHA256: contact.ProjectionSHA256,
			Disposition: contact.Disposition, ExportIDs: append([]string(nil), contact.ExportIDs...),
		}
	}
	raw, err := json.Marshal(revisionDocument{
		ArchiveDigest: approval.ArchiveDigest, FirmID: approval.FirmID, JobID: approval.JobID,
		ProfileID: approval.ProfileID, Namespace: approval.Namespace, SourceSystem: approval.SourceSystem,
		DatasetID: approval.DatasetID, EvidenceReference: approval.EvidenceReference, EvidenceRevision: approval.EvidenceRevision,
		FormatVersion: approval.FormatVersion, SchemaSHA256: approval.SchemaSHA256, TableVersion: approval.TableVersion,
		Contacts: contacts,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

type revisionDocument struct {
	ArchiveDigest     string            `json:"archive_digest"`
	FirmID            string            `json:"firm_id"`
	JobID             string            `json:"job_id"`
	ProfileID         string            `json:"profile_id"`
	Namespace         string            `json:"namespace"`
	SourceSystem      string            `json:"source_system"`
	DatasetID         string            `json:"dataset_id"`
	EvidenceReference string            `json:"evidence_reference"`
	EvidenceRevision  string            `json:"evidence_revision"`
	FormatVersion     string            `json:"destination_format_version"`
	SchemaSHA256      string            `json:"destination_schema_sha256"`
	TableVersion      string            `json:"destination_table_version"`
	Contacts          []revisionContact `json:"contacts"`
}

type revisionContact struct {
	SourceID         string   `json:"source_id"`
	ProjectionSHA256 string   `json:"projection_sha256"`
	Disposition      string   `json:"disposition"`
	ExportIDs        []string `json:"export_ids"`
}

func (s *Service) guardSensitive(ctx context.Context, id domain.ID, sensitive bool) error {
	if !sensitive {
		return nil
	}
	stored, err := s.storedPrincipal(ctx, id)
	if err != nil {
		return ErrUnavailable
	}
	if !sensitiveAllowed(stored) {
		return Denial{Reason: ReasonUnauthorized}
	}
	return nil
}

func grantFrom(derived material) Grant {
	facts := make([]ContactFact, len(derived.approval.Contacts))
	ids := make([]string, len(derived.approval.Contacts))
	for i, contact := range derived.approval.Contacts {
		ids[i] = contact.SourceID
		facts[i] = ContactFact{SourceID: contact.SourceID, ProjectionSHA256: contact.ProjectionSHA256}
	}
	approval := derived.approval
	return Grant{
		Revision: approval.Revision, FirmID: approval.FirmID, JobID: approval.JobID, ProfileID: approval.ProfileID,
		Namespace: approval.Namespace, SourceSystem: approval.SourceSystem, DatasetID: approval.DatasetID,
		EvidenceReference: approval.EvidenceReference, EvidenceRevision: approval.EvidenceRevision,
		ArchiveDigest: approval.ArchiveDigest, FormatVersion: approval.FormatVersion, SchemaSHA256: approval.SchemaSHA256,
		TableVersion: approval.TableVersion, SourceIDs: ids, Contacts: facts, SensitiveContact: approval.Sensitive,
		CommitAllowed: false, DomainWrites: int(0),
	}
}

func sameSelection(stored portableimport.ContactApproval, want portableimport.ContactApproval) bool {
	stored.OperationID, stored.IntentAuditID, stored.OutcomeAuditID = "", "", ""
	stored.AdministratorID = ""
	want.AdministratorID = ""
	left, err := json.Marshal(stored)
	if err != nil {
		return false
	}
	right, err := json.Marshal(want)
	if err != nil {
		return false
	}
	return bytesEqual(left, right)
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func newOperation(approval portableimport.ContactApproval, principal domain.Principal) (portableimport.ContactApproval, error) {
	approval.AdministratorID = string(principal.UserID)
	operation, err := domain.NewID()
	if err != nil {
		return portableimport.ContactApproval{}, err
	}
	intent, err := domain.NewID()
	if err != nil {
		return portableimport.ContactApproval{}, err
	}
	outcome, err := domain.NewID()
	if err != nil {
		return portableimport.ContactApproval{}, err
	}
	approval.OperationID = string(operation)
	approval.IntentAuditID = string(intent)
	approval.OutcomeAuditID = string(outcome)
	return approval, nil
}

func (s *Service) auditPhase(ctx context.Context, principal domain.Principal, phase string, approval portableimport.ContactApproval) error {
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
	reason := "contact import approval"
	if phase != portableimport.ApprovalPhaseIntent {
		intent, err := s.recorder.Get(ctx, domain.ID(approval.IntentAuditID))
		if phase == portableimport.ApprovalPhaseAbandoned && errors.Is(err, repository.ErrNotFound) {
			// The process can stop after sealing the pending request but before
			// its intent is recorded. There is no audit entry to close in that case.
			return nil
		}
		if err != nil {
			return fmt.Errorf("portable contact approval audit intent unavailable: %w", err)
		}
		// Older intents stored the preview revision, or the JSON binding written
		// before the trace format. Both stay as first written.
		if intent.ActorID != domain.ID(approval.AdministratorID) || intent.Entity != auditEntity ||
			intent.EntityID != entityID || intent.Field != "approval_intent" ||
			!matchesApprovalIntent(intent.NewValue, trace, approval) {
			return errors.New("portable contact approval audit intent does not match the seal")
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

// matchesApprovalIntent supports each append-only intent format already used
// by the approval service. Legacy JSON must match all sealed coordinates.
func matchesApprovalIntent(value, trace string, approval portableimport.ContactApproval) bool {
	if value == trace || value == approval.Revision {
		return true
	}
	var binding legacyApprovalAuditBinding
	dec := json.NewDecoder(strings.NewReader(value))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&binding); err != nil || dec.Decode(new(any)) != io.EOF {
		return false
	}
	return binding == legacyApprovalAuditBinding{
		PreviewRevision:   approval.Revision,
		ArchiveDigest:     approval.ArchiveDigest,
		ProfileID:         approval.ProfileID,
		SourceSystem:      approval.SourceSystem,
		DatasetID:         approval.DatasetID,
		EvidenceReference: approval.EvidenceReference,
		EvidenceRevision:  approval.EvidenceRevision,
	}
}

// legacyApprovalAuditBinding is the JSON audit value written before the trace format.
type legacyApprovalAuditBinding struct {
	PreviewRevision   string `json:"preview_revision"`
	ArchiveDigest     string `json:"archive_digest"`
	ProfileID         string `json:"profile_id"`
	SourceSystem      string `json:"source_system"`
	DatasetID         string `json:"dataset_id"`
	EvidenceReference string `json:"evidence_reference"`
	EvidenceRevision  string `json:"evidence_revision"`
}

func approvalEntityID(firmID, jobID string) domain.ID {
	sum := sha256.Sum256([]byte(auditEntity + "\x00" + firmID + "\x00" + jobID))
	return domain.ID(hex.EncodeToString(sum[:]))
}

func principalFromAudit(row domain.AuditEntry) domain.Principal {
	principal := domain.Principal{UserID: row.ActorID, Source: domain.ActorSource(row.Source)}
	for _, role := range strings.Split(row.Role, ",") {
		principal.Roles = append(principal.Roles, domain.Role(role))
	}
	return principal
}

// approvalTrace is the plaintext approval audit value. It names the revision,
// profile id, and evidence reference, and points at the published source-binding
// audit row. Source system, dataset, and evidence payload stay on that row.
// Approval does not write that row. A source retry must append it first.
func (s *Service) approvalTrace(ctx context.Context, approval portableimport.ContactApproval) (string, error) {
	assoc, ok, err := s.repo.LockedAssociation(portableimport.Scope{Owner: approval.FirmID, Job: approval.JobID})
	if err != nil || !ok || assoc.OutcomeAuditID == "" {
		return "", fmt.Errorf("portable contact approval audit failed: verified binding is unavailable")
	}
	if assoc.ProfileID != approval.ProfileID || assoc.EvidenceReference != approval.EvidenceReference ||
		assoc.EvidenceRevision != approval.EvidenceRevision || assoc.ArchiveDigest != approval.ArchiveDigest ||
		assoc.SourceSystem != approval.SourceSystem || assoc.DatasetID != approval.DatasetID {
		return "", errors.New("portable contact approval audit failed: verified binding does not match the seal")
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
		return fmt.Errorf("portable contact approval audit failed: source binding publication is not durable: %w", err)
	}
	if !portablesource.MatchesPublishedAssociationAudit(row, assoc) {
		return errors.New("portable contact approval audit failed: source binding outcome does not match the seal")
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
		return fmt.Errorf("portable contact approval audit failed: %w", err)
	}
	if _, err := s.recorder.Record(ctx, principal, change); err != nil {
		if row, getErr := s.recorder.Get(ctx, change.ID); getErr == nil {
			return check(row)
		}
		return fmt.Errorf("portable contact approval audit failed: %w", err)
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
	case errors.Is(err, ErrUnavailable), errors.Is(err, ErrStale), errors.Is(err, ErrConflict), errors.Is(err, ErrDenied),
		errors.Is(err, ErrRevisionRequired), errors.Is(err, ErrRequiredCustomFields):
		return err
	case errors.Is(err, portableimport.ErrApprovalConflict):
		return ErrConflict
	case errors.Is(err, portableimport.ErrEvidenceNotCurrent):
		return ErrStale
	case errors.Is(err, portableimport.ErrNotPublished), errors.Is(err, portableimport.ErrCancelled), errors.Is(err, portableimport.ErrScope), errors.Is(err, portableimport.ErrCorrupt):
		return ErrUnavailable
	default:
		return fmt.Errorf("portable contact approval was not stored: %w", err)
	}
}
