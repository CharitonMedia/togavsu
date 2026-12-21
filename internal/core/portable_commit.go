package core

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portablecommit"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// openPortableCommit wires the new-contact writer to the same staging
// repository, approval service, practice service, durable store, and audit log
// the running core already opened. It does not add a schema migration.
func openPortableCommit(app *App, durable *practice.Durable) (*portablecommit.Service, error) {
	review := &portableReviewAdmin{app: app}
	evidence := &portablecommit.EvidencePolicy{
		LockAdministrators: func(ctx context.Context, actor domain.Principal, approver domain.ID) error {
			if err := app.lockImportAdministrator(ctx, actor); err != nil {
				return err
			}
			if approver != actor.UserID {
				return app.lockImportAdministrator(ctx, domain.Principal{UserID: approver})
			}
			return nil
		},
		OwnsJob: func(ctx context.Context, principal domain.Principal, selection portableapproval.Selection) bool {
			scope, ok := review.ownedScope(ctx, principal, selection.JobID)
			return ok && scope.Owner == selection.FirmID && review.installOwned(scope)
		},
		Lock: func(ctx context.Context, selection portableapproval.Selection) (*portableimport.Repository, func(), error) {
			if err := app.portableAudit().ready(); err != nil {
				return nil, nil, err
			}
			release, err := review.lockOverlapEvidence(ctx)
			if err != nil {
				return nil, nil, err
			}
			if err := review.checkSourceEvidence(ctx, selection.ProfileID, selection.EvidenceReference, selection.EvidenceRevision); err != nil {
				release()
				return nil, nil, portableapproval.ErrStale
			}
			return review.overlapPeer(), release, nil
		},
		Check: func(ctx context.Context, selection portableapproval.Selection) error {
			return review.checkHeldCommitEvidence(ctx, selection.ProfileID, selection.EvidenceReference, selection.EvidenceRevision)
		},
	}
	return portablecommit.New(app.portableStaging, app.portableApproval, app.Practice, durable, app.portableAudit(), evidence)
}

func (a *portableReviewAdmin) commit() *portablecommit.Service {
	if a == nil || a.app == nil {
		return nil
	}
	return a.app.portableOwner().portableCommit
}

// withContactCommit offers the separate commit action only when this process
// can write and the page is showing a current published approval. The staging
// preview's CommitAllowed flag stays false.
func (a *portableReviewAdmin) withContactCommit(page dashboard.PortableReviewPage) dashboard.PortableReviewPage {
	page.CommitAllowed = false
	page.ContactCommit = false
	if a.commit() == nil || page.ApprovalState != dashboard.PortableApprovalStateOpen {
		return page
	}
	if page.ApprovalStored != dashboard.PortableApprovalPublished || page.ApprovalStoredRevision == "" || len(page.ApprovalStoredIDs) == 0 {
		return page
	}
	page.ContactCommit = true
	return page
}

// CommitContacts writes the durable approval for this upload. The posted
// revision must be that approval's revision. The selection comes from the
// stored seal, not from the form. Approval remains a separate call.
func (a *portableReviewAdmin) CommitContacts(r *http.Request, p domain.Principal, job string) (bool, error) {
	a = a.forJob(r.Context(), p, job)
	if err := reviewAdmin(p); err != nil {
		return false, err
	}
	if a.commit() == nil || a.approval() == nil {
		return false, reviewUnavailable()
	}
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok || !a.installOwned(scope) {
		return false, reviewUnavailable()
	}
	if err := r.ParseForm(); err != nil {
		return false, commitRejected()
	}
	if !acceptedCommitForm(r) {
		return false, commitRejected()
	}
	release, err := a.lockUpload(r.Context(), scope)
	if err != nil {
		return false, err
	}
	defer release()
	page, err := a.Review(r, p, job)
	if err != nil {
		return false, err
	}
	if page.Unavailable || page.Cancelled || !page.Staged || page.EvidenceState != dashboard.PortableEvidenceConfirmed {
		return false, reviewUnavailable()
	}
	stored, found, err := a.repo().ContactApproval(r.Context(), scope)
	if err != nil {
		return false, commitRejected()
	}
	if !found || stored.Revision == "" || len(stored.Contacts) == 0 {
		return false, commitMissing()
	}
	if r.PostFormValue("revision") != stored.Revision || stored.FirmID != scope.Owner || stored.JobID != scope.Job {
		return false, commitStale()
	}
	sel, err := a.approvalSelection(r.Context(), p, scope)
	if err != nil {
		return false, commitRejected()
	}
	if stored.ProfileID != sel.ProfileID || stored.EvidenceReference != sel.EvidenceReference || stored.EvidenceRevision != sel.EvidenceRevision {
		return false, commitStale()
	}
	ids := make([]string, len(stored.Contacts))
	for i, contact := range stored.Contacts {
		if contact.SourceID == "" {
			return false, commitRejected()
		}
		ids[i] = contact.SourceID
	}
	sel.SourceIDs = ids
	sel.Revision = stored.Revision
	decision := portablecommit.RequireDuplicateDecision
	switch r.PostFormValue("intent") {
	case "commit_duplicates":
		decision = portablecommit.CreateDuplicates
	case "commit_new_only":
		decision = portablecommit.ImportNewOnly
	}
	result, err := a.commit().CommitWithDuplicateDecision(r.Context(), p, sel, decision, r.PostFormValue("duplicate_snapshot"))
	if err != nil {
		return false, commitFailure(err)
	}
	return result.Repeated, nil
}

// Called under both evidence exclusions. A previous core can have finished
// publishing while the commit was still acquiring those locks.
func (a *portableReviewAdmin) checkHeldCommitEvidence(ctx context.Context, profileID, reference, revision string) error {
	stale, peerPublished, err := a.overlapEvidenceHistory(ctx, reference, revision)
	if err != nil || stale {
		return portableapproval.ErrStale
	}
	evidence, ok, _, err := a.repo().HeldEvidence(reference, revision)
	if err != nil || !ok || a.checkEvidencePublication(ctx, evidence, true) != nil ||
		a.checkEvidenceProfile(ctx, profileID, evidence) != nil {
		return portableapproval.ErrStale
	}
	peer := a.overlapPeer()
	if peer == nil {
		return nil
	}
	owned, err := a.hasPeerEvidenceAudit(ctx, peer.InstallationID(), reference)
	if err != nil {
		return portableapproval.ErrStale
	}
	if !owned {
		return nil
	}
	other, found, current, err := peer.HeldEvidence(reference, revision)
	if err != nil || (peerPublished && !found) {
		return portableapproval.ErrStale
	}
	if current != "" && current != revision {
		// An interrupted writer may have advanced the pointer before recording
		// publication. Only a known superseded or outgoing peer pointer is safe to ignore.
		superseded, onPeer, err := a.overlapEvidenceHistory(ctx, reference, current)
		if err != nil {
			return portableapproval.ErrStale
		}
		if !superseded || !onPeer {
			recoverable, _, err := a.canRestoreEvidencePointer(ctx, peer.InstallationID(), reference, revision, current)
			if err != nil || !recoverable || !found {
				return portableapproval.ErrStale
			}
		}
	}
	if found && !sameOverlapEvidence(evidence, other) {
		return portableapproval.ErrStale
	}
	return nil
}

func acceptedCommitForm(r *http.Request) bool {
	if intent := r.PostFormValue("intent"); intent != "commit" && intent != "commit_duplicates" && intent != "commit_new_only" {
		return false
	}
	for key := range r.PostForm {
		switch key {
		case "csrf", "intent", "revision", "duplicate_snapshot":
		default:
			return false
		}
	}
	if r.PostFormValue("intent") == "commit_duplicates" && r.PostFormValue("duplicate_snapshot") == "" {
		return false
	}
	revision := r.PostFormValue("revision")
	if revision == "" || strings.Contains(revision, "\x00") || len(revision) > 1<<8 {
		return false
	}
	return true
}

func commitFailure(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch {
	case errors.Is(err, portablecommit.ErrDuplicateDecision):
		return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableContactCommitDuplicateDecision}
	case errors.Is(err, portableapproval.ErrStale):
		return commitStale()
	case errors.Is(err, portablecommit.ErrConflict), errors.Is(err, portableapproval.ErrConflict):
		return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableContactCommitConflict}
	default:
		return commitRejected()
	}
}

func commitMissing() error {
	return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableContactCommitMissing}
}

func commitStale() error {
	return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableContactCommitStale}
}

func commitRejected() error {
	return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableContactCommitRejected}
}
