package core

import (
	"errors"

	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// openPortableDocumentCommit wires the single-original writer to the approval
// service and the file service. It does not add a route or a schema migration.
// Approval remains a separate call and still cannot write a file.
func openPortableDocumentCommit(repo *portableimport.Repository, approval *portabledocumentapproval.Service, documents *files.Service) (*portabledocumentcommit.Service, error) {
	if repo == nil || approval == nil || documents == nil {
		return nil, errors.New("portable document commit requires staging, approval, and files")
	}
	return portabledocumentcommit.New(repo, approval, documents)
}

// PortableDocumentCommit returns the single-original commit service.
// It has no HTTP route. Approval does not write a destination file.
func (a *App) PortableDocumentCommit() *portabledocumentcommit.Service {
	if a == nil {
		return nil
	}
	return a.portableDocumentCommit
}
