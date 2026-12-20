package core

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// openPortableDocumentApproval wires the single-original approval service to
// the encrypted staging repository and the file service's destination check.
// It does not add a route, a schema migration, or a destination file write.
func openPortableDocumentApproval(repo *portableimport.Repository, aud *audit.Service, users interface {
	Get(context.Context, domain.ID) (domain.User, error)
}, documents *files.Service) (*portabledocumentapproval.Service, error) {
	if repo == nil || aud == nil || users == nil || documents == nil {
		return nil, errors.New("portable document approval requires staging, audit, users, and file access")
	}
	return portabledocumentapproval.New(repo, users, portableDestinationGate{documents}, aud)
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
	return a.portableDocumentApproval
}
