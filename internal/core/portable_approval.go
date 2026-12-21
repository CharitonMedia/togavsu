package core

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// openPortableApproval wires the contacts approval service to the encrypted
// staging repository. A nil contract reader uses the installed contacts
// contract. This does not add a schema migration or a domain write.
func openPortableApproval(app *App) (*portableapproval.Service, error) {
	if app.portableStaging == nil || app.Audit == nil || app.Users == nil {
		return nil, errors.New("portable contact approval requires staging, audit, and user access")
	}
	review := &portableReviewAdmin{app: app}
	return portableapproval.NewWithEvidence(app.portableStaging, app.Users, nil, app.portableAudit(), func(ctx context.Context, sel portableapproval.Selection) (func(), error) {
		if err := app.portableAudit().ready(); err != nil {
			return nil, portableapproval.ErrUnavailable
		}
		release, err := review.lockOverlapEvidence(ctx)
		if err != nil {
			return nil, portableapproval.ErrUnavailable
		}
		if cancelled, err := review.stagingCancelled(ctx, sel.JobID); err != nil || cancelled {
			release()
			return nil, portableapproval.ErrUnavailable
		}
		if err := review.reconcileSourceEvidence(ctx, sel.ProfileID, sel.EvidenceReference, sel.EvidenceRevision); err != nil {
			release()
			return nil, portableapproval.ErrStale
		}
		return release, nil
	})
}

// PortableApproval returns the contacts approval service. The review screen
// is its caller. Approval does not write firm records.
func (a *App) PortableApproval() *portableapproval.Service {
	if a == nil {
		return nil
	}
	return a.portableOwner().portableApproval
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
	a = a.forJob(r.Context(), p, job)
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
	if err := a.checkSourceEvidence(r.Context(), sel.ProfileID, sel.EvidenceReference, sel.EvidenceRevision); err != nil {
		release()
		return dashboard.PortableReviewPage{}, nil, err
	}
	all := r.PostFormValue("selection") == "all"
	if all {
		sel.SourceIDs = nil
	} else {
		ids, err := a.subsetIDs(r, p, sel)
		if err != nil {
			release()
			return dashboard.PortableReviewPage{}, nil, err
		}
		sel.SourceIDs = ids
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
		return a.withContactCommit(applyOffer(page, offer)), release, nil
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

func (a *portableReviewAdmin) decorateApproval(ctx context.Context, p domain.Principal, scope portableimport.Scope, page dashboard.PortableReviewPage) (dashboard.PortableReviewPage, []portableimport.Finding) {
	approval := a.approval()
	if !a.installOwned(scope) || approval == nil {
		return page, nil
	}
	if page.EvidenceState == dashboard.PortableEvidenceStale {
		_ = approval.RecoverPublishedOutcome(ctx, p, scope)
		return page, nil
	}
	if page.EvidenceState != dashboard.PortableEvidenceConfirmed {
		return page, nil
	}
	sel, err := a.approvalSelection(ctx, p, scope)
	if err != nil {
		page.ApprovalState = dashboard.PortableApprovalStateUnavailable
		return page, nil
	}
	if err := a.checkSourceEvidence(ctx, sel.ProfileID, sel.EvidenceReference, sel.EvidenceRevision); err != nil {
		_ = approval.RecoverPublishedOutcome(ctx, p, scope)
		page.ApprovalState = dashboard.PortableApprovalStateStale
		return page, nil
	}
	offer, err := approval.Offer(ctx, p, sel)
	if errors.Is(err, portableapproval.ErrRequiredCustomFields) {
		_ = approval.RecoverPublishedOutcome(ctx, p, scope)
		page.ApprovalState = dashboard.PortableApprovalStateRequiredCustomFields
		return page, offer.UnmappedFindings
	}
	if err != nil {
		page.ApprovalState = dashboard.PortableApprovalStateUnavailable
		return page, nil
	}
	page = a.withContactCommit(applyOffer(page, offer))
	if !page.ContactCommit {
		return page, offer.UnmappedFindings
	}
	stored, found, err := a.repo().ContactApproval(ctx, scope)
	if err != nil || !found || stored.Revision != page.ApprovalStoredRevision {
		page.ContactCommit = false
		return page, offer.UnmappedFindings
	}
	sel.Revision = stored.Revision
	for _, row := range stored.Contacts {
		sel.SourceIDs = append(sel.SourceIDs, row.SourceID)
	}
	status, err := a.commit().PriorImports(ctx, p, sel)
	if err != nil {
		page.ContactCommit = false
		return page, offer.UnmappedFindings
	}
	page.ContactHasNew = status.HasNew
	if !status.LastImport.IsZero() {
		page.ContactDuplicateCount = status.Duplicates
		page.ContactDuplicateSnapshot = status.Snapshot
		page.ContactLastImportDate = status.LastImport.UTC().Format("2006-01-02")
	}
	return page, offer.UnmappedFindings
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
	page.ApprovalUnmappedCount = offer.UnmappedContacts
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
	page.ApprovalOfferRevision = offer.EligibleRevision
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

func (a *portableReviewAdmin) subsetIDs(r *http.Request, p domain.Principal, base portableapproval.Selection) ([]string, error) {
	picks := r.PostForm["pick"]
	mask := r.PostFormValue("mask")
	rawIDs := r.PostForm["source_id"]
	if len(rawIDs) != 0 {
		return append([]string(nil), rawIDs...), nil
	}
	if len(picks) == 0 && mask == "" {
		return nil, &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableApprovalDenied}
	}
	listed := base
	listed.SourceIDs = nil
	offer, err := a.approval().Offer(r.Context(), p, listed)
	if err != nil {
		return nil, approvalFailure(err)
	}
	if !offer.Current || len(offer.Eligible) == 0 {
		return nil, approvalStale()
	}
	var chosen []string
	if mask != "" {
		if r.PostFormValue("offer_revision") != offer.EligibleRevision {
			return nil, approvalStale()
		}
		chosen, err = maskIDs(offer.Eligible, mask)
	} else {
		chosen, err = pickIDs(offer.Eligible, picks)
	}
	if err != nil {
		return nil, approvalRejected()
	}
	return chosen, nil
}

func pickIDs(eligible, picks []string) ([]string, error) {
	if len(picks) == 0 {
		return nil, errSubset
	}
	seen := make(map[string]struct{}, len(picks))
	out := make([]string, 0, len(picks))
	for _, pick := range picks {
		n, ok := decimalIndex(pick, len(eligible))
		if !ok {
			return nil, errSubset
		}
		if _, dup := seen[pick]; dup {
			return nil, errSubset
		}
		seen[pick] = struct{}{}
		out = append(out, eligible[n])
	}
	return out, nil
}

func maskIDs(eligible []string, mask string) ([]string, error) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(mask)
	if err != nil {
		return nil, errSubset
	}
	width := (len(eligible) + 7) >> 3
	if len(raw) != width {
		return nil, errSubset
	}
	used := len(eligible) & 7
	if nonzero(used) {
		var keep byte
		for i := 0; i < used; i++ {
			keep = keep<<1 | 1
		}
		var clear byte
		if raw[len(raw)-1]&^keep != clear {
			return nil, errSubset
		}
	}
	out := make([]string, 0, len(eligible))
	var unset byte
	for i, id := range eligible {
		if raw[i>>3]&(1<<(i&7)) != unset {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, errSubset
	}
	return out, nil
}

func nonzero(n int) bool {
	var zero int
	return n != zero
}

func decimalIndex(raw string, limit int) (int, bool) {
	var none int
	if raw == "" {
		return none, false
	}
	n := none
	for _, c := range raw {
		if c < '0' || c > '9' {
			return none, false
		}
		n = n*10 + int(c-'0')
	}
	if strconv.Itoa(n) != raw || n >= limit {
		return none, false
	}
	return n, true
}

var errSubset = errors.New("subset")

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
		case "csrf", "revision", "offer_revision", "source_id", "pick", "mask", "intent", "selection":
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
	ids := len(r.PostForm["source_id"]) != 0
	picks := len(r.PostForm["pick"]) != 0
	mask := r.PostFormValue("mask") != ""
	if ids && picks || ids && mask || picks && mask {
		return false
	}
	if selection == "all" && (intent != "approve" || ids || picks || mask) {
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
	case errors.Is(err, portableapproval.ErrRequiredCustomFields):
		return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableApprovalRequiredCustomFields}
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
