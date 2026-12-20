package core

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
)

// openPortableDocumentApproval wires the single-original approval service to
// the encrypted staging repository and the file service's destination check.
// It does not add a route, a schema migration, or a destination file write.
func openPortableDocumentApproval(app *App, documents *files.Service) (*portabledocumentapproval.Service, error) {
	if app.portableStaging == nil || app.Audit == nil || app.Users == nil || documents == nil {
		return nil, errors.New("portable document approval requires staging, audit, users, and file access")
	}
	review := &portableReviewAdmin{app: app}
	return portabledocumentapproval.NewWithEvidence(app.portableStaging, app.Users, portableDestinationGate{documents}, app.portableAudit(), func(ctx context.Context, req portabledocumentapproval.Request) (func(), error) {
		if err := app.portableAudit().ready(); err != nil {
			return nil, portabledocumentapproval.ErrUnavailable
		}
		release, err := review.lockOverlapEvidence(ctx)
		if err != nil {
			return nil, portabledocumentapproval.ErrUnavailable
		}
		if cancelled, err := review.stagingCancelled(ctx, req.JobID); err != nil || cancelled {
			release()
			return nil, portabledocumentapproval.ErrUnavailable
		}
		if err := review.reconcileSourceEvidence(ctx, req.ProfileID, req.EvidenceReference, req.EvidenceRevision); err != nil {
			release()
			return nil, portabledocumentapproval.ErrStale
		}
		return release, nil
	})
}

// portableDestinationGate checks matter access and folder placement without
// storing a file. The file service keeps that check under its own name.
type portableDestinationGate struct {
	files *files.Service
}

func (g portableDestinationGate) AuthorizeDestination(ctx context.Context, principal domain.Principal, matterID, folderID domain.ID) error {
	return g.files.AuthorizePortableDestination(ctx, principal, matterID, folderID)
}

// PortableDocumentApproval returns the single-original approval service.
// Approval does not write a destination file. Commit stays a later action.
func (a *App) PortableDocumentApproval() *portabledocumentapproval.Service {
	if a == nil {
		return nil
	}
	return a.portableOwner().portableDocumentApproval
}
