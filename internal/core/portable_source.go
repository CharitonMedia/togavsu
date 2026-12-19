package core

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
)

// openPortableSource wires the association service to the encrypted staging
// repository, the audit log, and the user directory.
// A missing dependency fails startup. This does not add an HTTP route or a
// schema migration.
func openPortableSource(repo *portableimport.Repository, aud *audit.Service, users interface {
	Get(context.Context, domain.ID) (domain.User, error)
}) (*portablesource.Service, error) {
	if repo == nil || aud == nil || users == nil {
		return nil, errors.New("portable source association requires staging, audit, and user access")
	}
	installID := repo.InstallationID()
	gate, err := portablesource.NewInstallGate(users, installID)
	if err != nil {
		return nil, err
	}
	return portablesource.New(repo, gate, aud)
}

// PortableSource returns the association service. The administrator review
// screen is its caller. Commit stays closed, and this method adds no route.
func (a *App) PortableSource() *portablesource.Service {
	if a == nil {
		return nil
	}
	return a.portableSource
}
