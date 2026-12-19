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
	// ErrUnavailable means the commit cannot run. The caller is not a current
	// trusted administrator, the upload cannot be read, or the write would join
	// a transaction this call does not own.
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
// Order:
//  1. Check this installation and the caller's current authority, including
//     files:write for a bearer token, both as it authenticated and as its
//     stored token reads now, and for a signed-in caller that its browser
//     session is still live (not signed out, deleted, or expired). An unauthorized caller gets the uniform
//     unavailable response and no revision-specific result. This step does
//     not read the upload.
//  2. Revalidate on a detached context. A missing approval audit commits in
//     its own transaction before the file write, so a later file rollback
//     cannot remove that audit. The grant keeps that operation's identity.
//  3. HoldEvidenceAndScope. Nothing after this takes those locks again.
//  4. Recheck authority, the evidence pointer, the approval, the held
//     operation, and its publication audit without writing.
//  5. Import through the file service while the exclusion is held. The file
//     transaction locks the caller's API token or browser session, the
//     caller, the approver, and the folder, decides from those rows, and rechecks the held operation
//     once more before it commits. Both replay exits make the same decision in
//     their own transaction before they return a stored file.
//
// Steps 2 to 5 can wait: on the staging scope lock, on the evidence and scope
// exclusion, and on database row locks. Every refusal they return, whether the
// approval is missing, unverified, stale, replaced, conflicting, cancelled,
// or could not be read, passes the step 1 check once more after the
// exclusion is released (refuseEnded). A caller whose role, account, token,
// or browser session ended while the commit waited or worked gets the
// uniform unavailable response, never a result that describes the approval.
// A stored or replayed original is returned only after the locked decision
// inside the file transaction.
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
	if err := s.approval.AuthorizeCaller(ctx, principal); err != nil {
		return Result{}, err
	}
	if err := s.currentToken(ctx, principal); err != nil {
		return Result{}, err
	}
	if req.Revision == "" {
		return Result{}, ErrUnavailable
	}
	result, err := s.commitApproved(ctx, principal, req)
	if err != nil {
		return Result{}, s.refuseEnded(ctx, principal, err)
	}
	return result, nil
}

// commitApproved is steps 2 to 5 of Commit for a caller step 1 authorized.
// It returns only after it has released the evidence and scope exclusion.
func (s *Service) commitApproved(ctx context.Context, principal domain.Principal, req Request) (Result, error) {
	scope := portableimport.Scope{Owner: req.FirmID, Job: req.JobID}
	stored, err := s.storedApproval(ctx, scope)
	if err != nil {
		return Result{}, err
	}
	if stored.Revision != req.Revision || stored.FirmID != req.FirmID || stored.JobID != req.JobID {
		return Result{}, portabledocumentapproval.ErrStale
	}
	grant, err := s.approval.Revalidate(audit.Detach(ctx), principal, approvalRequest(stored))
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
	if _, _, err := s.recheck(ctx, principal, req, grant); err != nil {
		return Result{}, err
	}
	if err := fireBeforeWrite(); err != nil {
		return Result{}, err
	}
	return s.write(ctx, principal, req, grant)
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

func (s *Service) write(ctx context.Context, principal domain.Principal, req Request, grant portabledocumentapproval.Grant) (Result, error) {
	mappings, snapshot, err := s.recheck(ctx, principal, req, grant)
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
			if err := s.holdAuthorization(ctx, principal, req, grant); err != nil {
				return err
			}
			if _, _, err := s.recheck(ctx, principal, req, grant); err != nil {
				return err
			}
			fireAuthorizationBarrier()
			// The locked decision is made before the recheck, which reads
			// the staged archive and the approval audit. A revocation waits
			// on the held session or token row, but a signed-in session can
			// still expire meanwhile, so the credential is decided once more
			// at a fresh clock, after every other check and just before the
			// transaction commits or the replay verifies the stored file. The
			// read is a plain select on this transaction's connection, so it
			// takes no row lock and cannot wait on one.
			if err := s.currentToken(ctx, principal); err != nil {
				return err
			}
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

// refuseEnded decides the caller again before Commit returns a refusal from
// work that may have waited. It runs after commitApproved has released the
// staging exclusion and outside any transaction, so it holds no staging lock
// and no row lock, and reads neither the upload nor the approval. A context
// error and the uniform unavailable response already reveal nothing and pass
// through unchanged. Any other refusal is returned only while the caller is
// still a current administrator of this installation whose stored token, or
// browser session, is still live; otherwise the caller gets that check's
// refusal, the same one Commit gives an unauthorized caller before it reads
// anything.
func (s *Service) refuseEnded(ctx context.Context, principal domain.Principal, refused error) error {
	if errors.Is(refused, context.Canceled) || errors.Is(refused, context.DeadlineExceeded) || errors.Is(refused, portabledocumentapproval.ErrUnavailable) {
		return refused
	}
	if err := s.approval.AuthorizeCaller(ctx, principal); err != nil {
		return err
	}
	if err := s.currentToken(ctx, principal); err != nil {
		return err
	}
	return refused
}

// currentToken refuses a bearer caller whose stored API token is no longer
// live or no longer holds files:write, and a signed-in caller whose browser
// session was signed out, deleted, or has expired, before any staged data is
// read or any byte is written. It does not lock; holdAuthorization makes the
// decision that counts, under the token or session row lock.
func (s *Service) currentToken(ctx context.Context, principal domain.Principal) error {
	live, scopes, err := s.documents.PortableTokenScopes(ctx, principal)
	if err != nil {
		return refuseLookup(err)
	}
	if !live {
		return portabledocumentapproval.ErrUnavailable
	}
	stored := principal
	stored.Scopes = scopes
	return portabledocumentapproval.RequireCommitScope(stored)
}

// holdAuthorization locks the caller's API token or browser session, the
// caller, the original approver, and the destination folder for the rest of
// the open file transaction, and decides from those locked rows. A later token
// or session revocation, user update, or folder change waits until this transaction commits, or it
// has already committed and this decision sees it. The approver id comes from
// the staged approval, which this call already holds against replacement.
func (s *Service) holdAuthorization(ctx context.Context, principal domain.Principal, req Request, grant portabledocumentapproval.Grant) error {
	// A bearer caller without files:write as it authenticated is refused
	// before any row is locked, on the write and on both replay exits. The
	// token's stored scopes are checked again below, under its lock.
	if err := portabledocumentapproval.RequireCommitScope(principal); err != nil {
		return err
	}
	held, err := s.repo.ReadHeldDocument(portableimport.Scope{Owner: req.FirmID, Job: req.JobID}, grant.EvidenceReference)
	if err != nil || held.Cancelled || !held.ApprovalOK || held.Approval.AdministratorID == "" {
		return ErrUnavailable
	}
	auth, err := s.documents.LockPortableAuthorization(ctx, principal, domain.ID(held.Approval.AdministratorID), domain.ID(grant.MatterID), domain.ID(grant.FolderID))
	if err != nil {
		return err
	}
	if !auth.CallerAllowed {
		return portabledocumentapproval.ErrUnavailable
	}
	stored := principal
	stored.Scopes = auth.CallerScopes
	if err := portabledocumentapproval.RequireCommitScope(stored); err != nil {
		return err
	}
	if !auth.ApproverAllowed {
		return portabledocumentapproval.ErrStale
	}
	if !auth.DestinationOK {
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

func (s *Service) recheck(ctx context.Context, principal domain.Principal, req Request, grant portabledocumentapproval.Grant) (portabledocuments.Mappings, []byte, error) {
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
	if err := s.approval.AuthorizeCommit(ctx, principal, domain.ID(held.Approval.AdministratorID), grant.MatterID, grant.FolderID); err != nil {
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
	if errors.Is(err, files.ErrPortableSessionEnded) {
		// The same answer as a session refused under the lock.
		return portabledocumentapproval.ErrUnavailable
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
