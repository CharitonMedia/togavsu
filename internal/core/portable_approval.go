package core

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// openPortableApproval wires the contacts approval service to the encrypted
// staging repository. A nil contract reader uses the installed contacts
// contract. This does not add a schema migration or a domain write.
func openPortableApproval(repo *portableimport.Repository, aud *audit.Service, users interface {
	Get(context.Context, domain.ID) (domain.User, error)
}) (*portableapproval.Service, error) {
	if repo == nil || aud == nil || users == nil {
		return nil, errors.New("portable contact approval requires staging, audit, and user access")
	}
	return portableapproval.New(repo, users, nil, aud)
}

// PortableApproval returns the contacts approval service. The review screen
// is its caller. Commit stays closed.
func (a *App) PortableApproval() *portableapproval.Service {
	if a == nil {
		return nil
	}
	return a.portableApproval
}

func (a *portableReviewAdmin) approval() *portableapproval.Service {
	if a == nil || a.app == nil {
		return nil
	}
	return a.app.PortableApproval()
}

// PreviewContacts shows the revision for the posted eligible selection.
// Installation, owner, and job come from the server. The form cannot rename them.
func (a *portableReviewAdmin) PreviewContacts(r *http.Request, p domain.Principal, job string) (dashboard.PortableReviewPage, error) {
	page, release, err := a.lockedApprovalPage(r, p, job, "preview")
	if release != nil {
		defer release()
	}
	if err != nil {
		return dashboard.PortableReviewPage{}, err
	}
	return page, nil
}

// ApproveContacts stores the approval for the revision and selection on the
// page. A different selection, a stale revision, or an extra form field stops
// the call. The grant cannot commit or write a firm record.
func (a *portableReviewAdmin) ApproveContacts(r *http.Request, p domain.Principal, job string) error {
	_, release, err := a.lockedApprovalPage(r, p, job, "approve")
	if release != nil {
		defer release()
	}
	return err
}

func (a *portableReviewAdmin) lockedApprovalPage(r *http.Request, p domain.Principal, job, intent string) (dashboard.PortableReviewPage, func(), error) {
	if err := reviewAdmin(p); err != nil {
		return dashboard.PortableReviewPage{}, nil, err
	}
	if a.approval() == nil {
		return dashboard.PortableReviewPage{}, nil, reviewUnavailable()
	}
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok || !a.installOwned(scope) {
		return dashboard.PortableReviewPage{}, nil, reviewUnavailable()
	}
	if err := r.ParseForm(); err != nil {
		return dashboard.PortableReviewPage{}, nil, approvalRejected()
	}
	if !acceptedContactForm(r, intent) {
		return dashboard.PortableReviewPage{}, nil, approvalRejected()
	}
	release, err := a.lockUpload(r.Context(), scope)
	if err != nil {
		return dashboard.PortableReviewPage{}, nil, err
	}
	page, err := a.Review(r, p, job)
	if err != nil {
		release()
		return dashboard.PortableReviewPage{}, nil, err
	}
	if page.Unavailable || page.Cancelled || !page.Staged || page.EvidenceState != dashboard.PortableEvidenceConfirmed {
		release()
		return dashboard.PortableReviewPage{}, nil, reviewUnavailable()
	}
	sel, err := a.approvalSelection(r.Context(), p, scope)
	if err != nil {
		release()
		return dashboard.PortableReviewPage{}, nil, approvalFailure(err)
	}
	all := r.PostFormValue("selection") == "all"
	if all {
		sel.SourceIDs = nil
	} else {
		sel.SourceIDs = append([]string(nil), r.PostForm["source_id"]...)
		if len(sel.SourceIDs) == 0 {
			release()
			return dashboard.PortableReviewPage{}, nil, &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableApprovalDenied}
		}
	}
	if intent == "preview" {
		if all {
			release()
			return dashboard.PortableReviewPage{}, nil, approvalRejected()
		}
		offer, err := a.approval().Offer(r.Context(), p, sel)
		if err != nil {
			release()
			return dashboard.PortableReviewPage{}, nil, approvalFailure(err)
		}
		return applyOffer(page, offer), release, nil
	}
	sel.Revision = r.PostFormValue("revision")
	offer, err := a.approval().Offer(r.Context(), p, sel)
	if err != nil {
		release()
		return dashboard.PortableReviewPage{}, nil, approvalFailure(err)
	}
	if !offer.Current || offer.Revision == "" || offer.Revision != sel.Revision {
		release()
		return dashboard.PortableReviewPage{}, nil, approvalStale()
	}
	sel.SourceIDs = append([]string(nil), offer.SourceIDs...)
	sel.Revision = offer.Revision
	grant, err := a.approval().Approve(r.Context(), p, sel)
	if err != nil {
		release()
		return dashboard.PortableReviewPage{}, nil, approvalFailure(err)
	}
	if grant.CommitAllowed || !noDomainWrites(grant.DomainWrites) || grant.Revision != sel.Revision || grant.FirmID != scope.Owner || grant.JobID != scope.Job {
		release()
		return dashboard.PortableReviewPage{}, nil, approvalRejected()
	}
	return dashboard.PortableReviewPage{}, release, nil
}

func (a *portableReviewAdmin) decorateApproval(ctx context.Context, p domain.Principal, scope portableimport.Scope, page dashboard.PortableReviewPage) dashboard.PortableReviewPage {
	if page.EvidenceState != dashboard.PortableEvidenceConfirmed || !a.installOwned(scope) || a.approval() == nil {
		return page
	}
	sel, err := a.approvalSelection(ctx, p, scope)
	if err != nil {
		page.ApprovalState = dashboard.PortableApprovalStateUnavailable
		return page
	}
	offer, err := a.approval().Offer(ctx, p, sel)
	if err != nil {
		page.ApprovalState = dashboard.PortableApprovalStateUnavailable
		return page
	}
	return applyOffer(page, offer)
}

func (a *portableReviewAdmin) approvalSelection(ctx context.Context, p domain.Principal, scope portableimport.Scope) (portableapproval.Selection, error) {
	binding, bound, err := a.recallClosed(ctx, p, scope.Owner, scope.Job)
	if err != nil || !bound || binding.FirmID != scope.Owner || binding.JobID != scope.Job {
		return portableapproval.Selection{}, portableapproval.ErrUnavailable
	}
	return portableapproval.Selection{
		FirmID: scope.Owner, JobID: scope.Job, ProfileID: binding.ProfileID,
		EvidenceReference: binding.EvidenceReference, EvidenceRevision: binding.EvidenceRevision,
	}, nil
}

func applyOffer(page dashboard.PortableReviewPage, offer portableapproval.Offer) dashboard.PortableReviewPage {
	if offer.CommitAllowed || !noDomainWrites(offer.DomainWrites) {
		page.ApprovalState = dashboard.PortableApprovalStateUnavailable
		return page
	}
	page.CommitAllowed = false
	switch offer.StoredState {
	case portableimport.ContactApprovalPublished:
		page.ApprovalStored = dashboard.PortableApprovalPublished
		page.ApprovalStoredRevision = offer.StoredRevision
		page.ApprovalStoredIDs = append([]string(nil), offer.StoredSourceIDs...)
	case portableimport.ContactApprovalPending:
		page.ApprovalStored = dashboard.PortableApprovalPending
		page.ApprovalStoredRevision = offer.StoredRevision
		page.ApprovalStoredIDs = append([]string(nil), offer.StoredSourceIDs...)
	default:
		page.ApprovalStored = dashboard.PortableApprovalNone
	}
	if !offer.Current {
		page.ApprovalState = dashboard.PortableApprovalStateStale
		return page
	}
	if len(offer.Eligible) == 0 || offer.Revision == "" {
		page.ApprovalState = dashboard.PortableApprovalStateEmpty
		return page
	}
	selected := map[string]struct{}{}
	for _, id := range offer.SourceIDs {
		selected[id] = struct{}{}
	}
	page.ApprovalState = dashboard.PortableApprovalStateOpen
	page.ApprovalRevision = offer.Revision
	page.ApprovalAll = sameIDs(offer.SourceIDs, offer.Eligible)
	page.ApprovalContacts = make([]dashboard.PortableApprovalContact, len(offer.Shown))
	for i, contact := range offer.Shown {
		_, ok := selected[contact.SourceID]
		disposition := ""
		if contact.Disposition == "inserted" {
			disposition = "new"
		}
		page.ApprovalContacts[i] = dashboard.PortableApprovalContact{
			SourceID: contact.SourceID, Name: contact.Name, Kind: contact.Kind,
			Disposition: disposition, SensitiveOnFile: contact.SensitiveOnFile, Selected: ok && !page.ApprovalAll,
		}
	}
	return page
}

func sameIDs(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func acceptedContactForm(r *http.Request, intent string) bool {
	if r.PostFormValue("intent") != intent {
		return false
	}
	for key := range r.Form {
		switch key {
		case "csrf", "revision", "source_id", "intent", "selection":
		default:
			return false
		}
	}
	revision := r.PostFormValue("revision")
	if strings.Contains(revision, "\x00") || len(revision) > 1<<8 {
		return false
	}
	selection := r.PostFormValue("selection")
	if selection != "" && selection != "all" {
		return false
	}
	if selection == "all" && (intent != "approve" || len(r.PostForm["source_id"]) != 0) {
		return false
	}
	if intent == "approve" && revision == "" {
		return false
	}
	for _, id := range r.PostForm["source_id"] {
		if id == "" || len(id) > 1<<10 || id != strings.TrimSpace(id) || strings.Contains(id, "\x00") {
			return false
		}
	}
	return true
}

func approvalFailure(err error) error {
	switch {
	case errors.Is(err, portableapproval.ErrUnavailable):
		return reviewUnavailable()
	case errors.Is(err, portableapproval.ErrStale):
		return approvalStale()
	case errors.Is(err, portableapproval.ErrDenied):
		return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableApprovalDenied}
	case errors.Is(err, portableapproval.ErrConflict):
		return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableApprovalConflict}
	case errors.Is(err, portableapproval.ErrRevisionRequired):
		return approvalRejected()
	default:
		return approvalRejected()
	}
}

func approvalStale() error {
	return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableApprovalStale}
}

func approvalRejected() error {
	return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableApprovalRejected}
}
