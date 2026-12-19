package portabledocumentcommit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

const (
	// none and one are the only counts this writer accepts. They match the
	// single verified original, expressed without a bare numeric literal.
	none = iota
	one
)

var (
	// ErrUnavailable means the commit cannot run. The caller was not a current
	// trusted administrator when the request started, the upload cannot be
	// read, or the write would join a transaction this call does not own.
	ErrUnavailable = errors.New("portable document commit is unavailable")

	// ErrConflict means the approved original was already stored for different
	// facts, or the approval grant is not a non-writing approval.
	ErrConflict = errors.New("portable document commit conflicts with the stored original")
)

// Request is the upload and the exact approval revision to commit. The archive,
// source identity, original, and destination are read from the staged upload
// and the stored approval. They are not fields of this request.
type Request struct {
	FirmID   string
	JobID    string
	Revision string
}

// Result is the destination file for one commit. Repeated is true when that
// original was already stored and this call wrote nothing.
type Result struct {
	Revision        string
	FileID          domain.ID
	VersionID       domain.ID
	SourceFileID    string
	SourceVersionID string
	SHA256          string
	SizeBytes       int64
	Repeated        bool
}

// Service commits one approved original. It has no HTTP route.
type Service struct {
	repo      *portableimport.Repository
	approval  *portabledocumentapproval.Service
	documents *files.Service
}

// New requires the staging repository, the document approval service, and the
// file service that stores the original.
func New(repo *portableimport.Repository, approval *portabledocumentapproval.Service, documents *files.Service) (*Service, error) {
	if repo == nil || approval == nil || documents == nil {
		return nil, errors.New("portable document commit requires staging, approval, and files")
	}
	return &Service{repo: repo, approval: approval, documents: documents}, nil
}

// Commit writes the approved original or replays it. Approval grants stay
// non-committing. A failed revalidation writes nothing.
//
// The people are authorized once, in the request's preflight, and that
// decision holds until this call returns: through revalidation, the file
// write, either replay exit, and the result, including an unknown-outcome
// answer. Preflight decides the caller and, for the approved destination, the
// original approver. A sign-out, session expiry, token revocation,
// deactivation, password-change requirement, or role change of the caller or
// of the approver that lands while the request runs does not stop it, whether
// they are the same person or not. Every request that starts after that
// change is refused in preflight. What the request writes is still checked
// throughout: the exact approval revision and evidence, the approval operation
// and its publication audit, the destination folder's placement under a row
// lock, the file service's matter-wall rule for the write, and the verified
// original.
//
// Order:
//  1. Authorize the caller, before any staged data is read: this
//     installation; a current trusted administrator (active, not required to
//     change password, admin role, stored user row); files:write for a bearer
//     token, both as it authenticated and as its stored token reads now; and a
//     live credential owned by the caller (a browser session not signed out,
//     deleted, or past its absolute or idle expiry, or an API token not
//     revoked). An unauthorized caller gets the uniform unavailable response
//     and no revision-specific result.
//  2. Read the stored approval's destination and approver. Add the caller's
//     permission, including matter walls, to add a file there, then the
//     original approver's authority and permission for that same destination.
//     This ends preflight: no later step reads either person's user row,
//     role, account state, session, token, or scopes.
//  3. Revalidate the approved operation on a detached context. A missing
//     approval audit commits in its own transaction before the file write, so
//     a later file rollback cannot remove that audit. The grant keeps that
//     operation's identity, which must name the approver preflight decided.
//  4. HoldEvidenceAndScope. Nothing after this takes those locks again.
//  5. Recheck the evidence pointer, the approval, the held operation, its
//     publication audit, and the destination without writing.
//  6. Import through the file service while the exclusion is held. The file
//     transaction locks the destination folder, decides its placement from
//     that row, and rechecks the held operation once more before it commits.
//     Both replay exits make the same decision in their own transaction before
//     they return a stored file.
func (s *Service) Commit(ctx context.Context, principal domain.Principal, req Request) (Result, error) {
	if s == nil || s.documents == nil {
		return Result{}, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if s.documents.TransactionOpen(ctx) {
		return Result{}, ErrUnavailable
	}
	if req.FirmID == "" || req.FirmID != s.repo.InstallationID() || req.JobID == "" {
		return Result{}, ErrUnavailable
	}
	caller, err := s.authorizeCaller(ctx, principal)
	if err != nil {
		return Result{}, err
	}
	if req.Revision == "" {
		return Result{}, ErrUnavailable
	}
	scope := portableimport.Scope{Owner: req.FirmID, Job: req.JobID}
	stored, err := s.storedApproval(ctx, scope)
	if err != nil {
		return Result{}, err
	}
	caller, err = s.approval.AuthorizeCallerDestination(ctx, caller, stored.MatterID, stored.FolderID)
	if err != nil {
		return Result{}, err
	}
	caller, err = s.approval.AuthorizeApprover(ctx, caller, domain.ID(stored.AdministratorID))
	if err != nil {
		return Result{}, err
	}
	if stored.Revision != req.Revision || stored.FirmID != req.FirmID || stored.JobID != req.JobID {
		return Result{}, portabledocumentapproval.ErrStale
	}
	grant, err := s.approval.RevalidateFor(audit.Detach(ctx), caller, approvalRequest(stored))
	if err != nil {
		return Result{}, err
	}
	if err := grantReady(grant, req); err != nil {
		return Result{}, err
	}
	if err := fireBeforeHold(); err != nil {
		return Result{}, err
	}
	unlock, err := s.repo.HoldEvidenceAndScope(scope, grant.EvidenceReference)
	if err != nil {
		return Result{}, holdErr(err)
	}
	defer unlock()
	if _, _, err := s.recheck(ctx, caller, req, grant); err != nil {
		return Result{}, err
	}
	if err := fireBeforeWrite(); err != nil {
		return Result{}, err
	}
	return s.write(ctx, caller, req, grant)
}

// authorizeCaller is the request-start caller decision: the approval
// service's administrator, role, and scope check, and the caller's credential
// as it is stored now. It reads no staged data. It runs once per request.
func (s *Service) authorizeCaller(ctx context.Context, principal domain.Principal) (portabledocumentapproval.Committer, error) {
	caller, err := s.approval.AuthorizeCaller(ctx, principal)
	if err != nil {
		return portabledocumentapproval.Committer{}, err
	}
	live, scopes, err := s.documents.PortableCallerCredential(ctx, principal)
	if err != nil {
		return portabledocumentapproval.Committer{}, refuseLookup(err)
	}
	if !live {
		return portabledocumentapproval.Committer{}, portabledocumentapproval.ErrUnavailable
	}
	stored := principal
	stored.Scopes = scopes
	if err := portabledocumentapproval.RequireCommitScope(stored); err != nil {
		return portabledocumentapproval.Committer{}, err
	}
	return caller, nil
}

func (s *Service) storedApproval(ctx context.Context, scope portableimport.Scope) (portableimport.DocumentApproval, error) {
	stored, ok, err := s.repo.DocumentApproval(ctx, scope)
	if err != nil {
		return portableimport.DocumentApproval{}, refuseLookup(err)
	}
	if !ok {
		return portableimport.DocumentApproval{}, portabledocumentapproval.Denial{Reason: portabledocumentapproval.ReasonUnverified}
	}
	// A seal from before the current source id, source name, and media type
	// rules stays readable for its lifecycle and audit, but is never written.
	if !portableimport.CommittableDocumentApproval(stored) {
		return portableimport.DocumentApproval{}, portabledocumentapproval.ErrStale
	}
	return stored, nil
}

func approvalRequest(stored portableimport.DocumentApproval) portabledocumentapproval.Request {
	return portabledocumentapproval.Request{
		FirmID: stored.FirmID, JobID: stored.JobID, ProfileID: stored.ProfileID,
		EvidenceReference: stored.EvidenceReference, EvidenceRevision: stored.EvidenceRevision,
		MatterID: stored.MatterID, FolderID: stored.FolderID, DisplayName: stored.DisplayName,
		Revision: stored.Revision,
	}
}

// write stores the original as the caller authorized in this request's
// preflight. The file service attributes the file to that caller and applies
// its own placement and matter-wall rule for the write and for a replayed
// file. BeforeCommit decides what is written, never the caller or the
// approver.
func (s *Service) write(ctx context.Context, caller portabledocumentapproval.Committer, req Request, grant portabledocumentapproval.Grant) (Result, error) {
	principal := caller.Principal()
	mappings, snapshot, err := s.recheck(ctx, caller, req, grant)
	if err != nil {
		return Result{}, err
	}
	imported, err := portabledocuments.Import(ctx, s.documents, principal, portabledocuments.ImportRequest{
		Archive: bytes.NewReader(snapshot), Size: int64(len(snapshot)), Mappings: mappings,
		Identity: portabledocuments.Identity{
			InstallationID: grant.FirmID, SourceSystem: grant.SourceSystem, DatasetID: grant.DatasetID,
		},
		Review: portabledocuments.Review{
			Confirmed: true, DisplayName: grant.DisplayName, MatterID: grant.MatterID, FolderID: grant.FolderID,
		},
		BeforeCommit: func(ctx context.Context) error {
			if err := s.holdDestination(ctx, caller, req, grant); err != nil {
				return err
			}
			if _, _, err := s.recheck(ctx, caller, req, grant); err != nil {
				return err
			}
			fireAuthorizationBarrier()
			return ctx.Err()
		},
		// The approved original is a new arrival: once its own transaction
		// has durably committed, the file service runs the normal
		// file.version_created subscriber (Doc Tender) exactly once. A replay
		// or a rollback does not.
		NotifyArrival: true,
	})
	if err != nil {
		return Result{}, writeErr(err)
	}
	if imported.FileID == "" || imported.VersionID == "" || imported.SHA256 != grant.OriginalSHA256 || imported.SourceFileID != grant.SourceFileID || imported.SourceVersionID != grant.SourceVersionID || imported.SizeBytes < int64(none) || uint64(imported.SizeBytes) != grant.SizeBytes {
		return Result{}, ErrConflict
	}
	return Result{
		Revision: grant.Revision, FileID: imported.FileID, VersionID: imported.VersionID,
		SourceFileID: imported.SourceFileID, SourceVersionID: imported.SourceVersionID,
		SHA256: imported.SHA256, SizeBytes: imported.SizeBytes, Repeated: imported.Repeated,
	}, nil
}

// holdDestination locks the destination folder for the rest of the open file
// transaction and decides its placement from that locked row. A folder move or
// deletion waits until this transaction commits, or it has already committed
// and this decision sees it. The held approval, which this call already holds
// against replacement, must name the approver this request's preflight
// decided. Neither the caller nor the approver is decided again here, and
// neither person's user row is read or locked.
func (s *Service) holdDestination(ctx context.Context, caller portabledocumentapproval.Committer, req Request, grant portabledocumentapproval.Grant) error {
	held, err := s.repo.ReadHeldDocument(portableimport.Scope{Owner: req.FirmID, Job: req.JobID}, grant.EvidenceReference)
	if err != nil || held.Cancelled || !held.ApprovalOK || held.Approval.AdministratorID == "" {
		return ErrUnavailable
	}
	if !caller.ApprovedBy(domain.ID(held.Approval.AdministratorID)) || held.Approval.AdministratorID != grant.AdministratorID {
		return portabledocumentapproval.ErrStale
	}
	placed, err := s.documents.LockPortableDestination(ctx, domain.ID(grant.MatterID), domain.ID(grant.FolderID))
	if err != nil {
		return err
	}
	if !placed {
		return portabledocumentapproval.Denial{Reason: portabledocumentapproval.ReasonRejected}
	}
	return nil
}

func grantReady(grant portabledocumentapproval.Grant, req Request) error {
	if grant.CommitAllowed || grant.DomainWrites != none || grant.Revision != req.Revision || grant.FirmID != req.FirmID || grant.JobID != req.JobID {
		return ErrConflict
	}
	if grant.SourceSystem == "" || grant.DatasetID == "" || grant.ArchiveDigest == "" || grant.SourceFileID == "" || grant.SourceVersionID == "" || grant.OriginalSHA256 == "" || grant.MatterID == "" || grant.DisplayName == "" || grant.EvidenceReference == "" || grant.EvidenceRevision == "" {
		return portabledocumentapproval.ErrStale
	}
	if grant.AdministratorID == "" || grant.OperationID == "" || grant.IntentAuditID == "" || grant.OutcomeAuditID == "" {
		return portabledocumentapproval.ErrStale
	}
	return nil
}

// recheck decides what is written again: the grant, the held evidence and
// approval, its publication audit, the staged original, and the destination's
// placement and matter walls. It decides neither the caller nor the approver:
// the held approval must only name the approver preflight decided.
func (s *Service) recheck(ctx context.Context, caller portabledocumentapproval.Committer, req Request, grant portabledocumentapproval.Grant) (portabledocuments.Mappings, []byte, error) {
	if err := ctx.Err(); err != nil {
		return portabledocuments.Mappings{}, nil, err
	}
	if err := grantReady(grant, req); err != nil {
		return portabledocuments.Mappings{}, nil, err
	}
	held, err := s.repo.ReadHeldDocument(portableimport.Scope{Owner: req.FirmID, Job: req.JobID}, grant.EvidenceReference)
	if err != nil {
		return portabledocuments.Mappings{}, nil, ErrUnavailable
	}
	if held.Cancelled || !held.ApprovalOK || !held.AssociationOK || len(held.Snapshot) == none {
		return portabledocuments.Mappings{}, nil, ErrUnavailable
	}
	if !portableimport.CommittableDocumentApproval(held.Approval) {
		return portabledocuments.Mappings{}, nil, portabledocumentapproval.ErrStale
	}
	if !held.CurrentOK || held.CurrentRevision != grant.EvidenceRevision || held.Approval.Revision != grant.Revision || held.Approval.EvidenceRevision != grant.EvidenceRevision || held.SnapshotDigest != grant.ArchiveDigest {
		return portabledocuments.Mappings{}, nil, portabledocumentapproval.ErrStale
	}
	if !sameHeld(held.Approval, grant) {
		return portabledocuments.Mappings{}, nil, portabledocumentapproval.ErrStale
	}
	if err := s.approval.ConfirmHeldPublication(ctx, grant, held.Approval); err != nil {
		return portabledocuments.Mappings{}, nil, err
	}
	assoc := held.Association
	if assoc.OutcomeAuditID == "" || assoc.SourceSystem != grant.SourceSystem || assoc.DatasetID != grant.DatasetID || assoc.ProfileID != grant.ProfileID || assoc.Namespace != grant.Namespace || assoc.EvidenceReference != grant.EvidenceReference || assoc.EvidenceRevision != grant.EvidenceRevision || assoc.ArchiveDigest != grant.ArchiveDigest {
		return portabledocuments.Mappings{}, nil, portabledocumentapproval.ErrStale
	}
	sum := sha256.Sum256(held.Snapshot)
	if hex.EncodeToString(sum[:]) != grant.ArchiveDigest {
		return portabledocuments.Mappings{}, nil, portabledocumentapproval.ErrStale
	}
	if err := s.approval.ConfirmDestination(ctx, caller, domain.ID(held.Approval.AdministratorID), grant.MatterID, grant.FolderID); err != nil {
		return portabledocuments.Mappings{}, nil, err
	}
	mappings, err := planApproved(ctx, held.Snapshot, grant)
	if err != nil {
		return portabledocuments.Mappings{}, nil, err
	}
	return mappings, held.Snapshot, nil
}

func planApproved(ctx context.Context, snapshot []byte, grant portabledocumentapproval.Grant) (portabledocuments.Mappings, error) {
	probe, err := portabledocuments.Plan(ctx, bytes.NewReader(snapshot), int64(len(snapshot)), portabledocuments.Mappings{})
	if err != nil {
		return portabledocuments.Mappings{}, planErr(err)
	}
	if probe == nil || len(probe.Documents) != one || probe.CommitAllowed || probe.DomainWrites != none {
		return portabledocuments.Mappings{}, portabledocumentapproval.ErrStale
	}
	source := probe.Documents[0]
	if source.Contact.SourceID != "" || source.Contact.Withheld != "" || source.Matter.Withheld != "" || source.Folder.Withheld != "" || source.Matter.SourceID == "" {
		return portabledocuments.Mappings{}, portabledocumentapproval.ErrStale
	}
	mappings := portabledocuments.Mappings{Matters: []portabledocuments.Mapping{{SourceID: source.Matter.SourceID, DestinationID: grant.MatterID}}}
	if source.Folder.SourceID != "" {
		if grant.FolderID == "" {
			return portabledocuments.Mappings{}, portabledocumentapproval.ErrStale
		}
		mappings.Folders = []portabledocuments.Mapping{{SourceID: source.Folder.SourceID, DestinationID: grant.FolderID}}
	} else if grant.FolderID != "" {
		return portabledocuments.Mappings{}, portabledocumentapproval.ErrStale
	}
	handoff, err := portabledocuments.Plan(ctx, bytes.NewReader(snapshot), int64(len(snapshot)), mappings)
	if err != nil {
		return portabledocuments.Mappings{}, planErr(err)
	}
	review := portabledocuments.Review{Confirmed: true, DisplayName: grant.DisplayName, MatterID: grant.MatterID, FolderID: grant.FolderID}
	document, version, err := portabledocuments.SupportedOriginal(handoff, review)
	if err != nil {
		return portabledocuments.Mappings{}, portabledocumentapproval.ErrStale
	}
	if document.SourceID != grant.SourceFileID || version.SourceID != grant.SourceVersionID || version.SHA256 != grant.OriginalSHA256 || version.SizeBytes != grant.SizeBytes || version.MediaType != grant.MediaType || version.Number != uint64(one) {
		return portabledocuments.Mappings{}, portabledocumentapproval.ErrStale
	}
	if document.Matter.DestinationID != grant.MatterID || document.Folder.DestinationID != grant.FolderID {
		return portabledocuments.Mappings{}, portabledocumentapproval.ErrStale
	}
	return mappings, nil
}

func sameHeld(stored portableimport.DocumentApproval, grant portabledocumentapproval.Grant) bool {
	return stored.FirmID == grant.FirmID && stored.JobID == grant.JobID && stored.ProfileID == grant.ProfileID &&
		stored.Namespace == grant.Namespace && stored.SourceSystem == grant.SourceSystem && stored.DatasetID == grant.DatasetID &&
		stored.EvidenceReference == grant.EvidenceReference && stored.EvidenceRevision == grant.EvidenceRevision &&
		stored.ArchiveDigest == grant.ArchiveDigest && stored.SourceFileID == grant.SourceFileID &&
		stored.SourceVersionID == grant.SourceVersionID && stored.OriginalSHA256 == grant.OriginalSHA256 &&
		stored.SizeBytes == grant.SizeBytes && stored.MediaType == grant.MediaType && stored.MatterID == grant.MatterID &&
		stored.FolderID == grant.FolderID && stored.DisplayName == grant.DisplayName && stored.Revision == grant.Revision &&
		stored.AdministratorID == grant.AdministratorID && stored.OperationID == grant.OperationID &&
		stored.IntentAuditID == grant.IntentAuditID && stored.OutcomeAuditID == grant.OutcomeAuditID
}

func planErr(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return portabledocumentapproval.ErrStale
}

func holdErr(err error) error {
	if err == nil {
		return nil
	}
	return ErrUnavailable
}

func refuseLookup(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return ErrUnavailable
}

func writeErr(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, ErrUnavailable) || errors.Is(err, ErrConflict) || errors.Is(err, portabledocumentapproval.ErrStale) || errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrDenied) || errors.Is(err, portabledocumentapproval.ErrConflict) || errors.Is(err, portabledocumentapproval.ErrRevisionRequired) {
		return err
	}
	var denial portabledocumentapproval.Denial
	if errors.As(err, &denial) {
		return err
	}
	if errors.Is(err, files.ErrPortableConflict) {
		return ErrConflict
	}
	if errors.Is(err, files.ErrCommitUnknown) {
		// The original may be stored. Retrying the same request replays it
		// when it is, or writes it when it is not.
		return fmt.Errorf("portable document commit outcome is unknown; retry the same request to settle it: %w", err)
	}
	if errors.Is(err, files.ErrPortableTransaction) {
		return ErrUnavailable
	}
	if errors.Is(err, portabledocuments.ErrRejected) {
		return ErrUnavailable
	}
	var api *domain.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case domain.CodeNotFound, domain.CodeForbidden:
			return portabledocumentapproval.Denial{Reason: portabledocumentapproval.ReasonUnauthorized}
		case domain.CodeValidation:
			return portabledocumentapproval.Denial{Reason: portabledocumentapproval.ReasonRejected}
		}
	}
	return fmt.Errorf("portable document commit was not stored: %w", err)
}
