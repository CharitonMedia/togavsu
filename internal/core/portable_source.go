package core

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// openPortableSource wires the association service to the encrypted staging
// repository, the audit log, the firm name setting, and the user directory.
// A missing dependency fails startup. This does not add an HTTP route or a
// schema migration.
func openPortableSource(repo *portableimport.Repository, aud *audit.Service, reg *settings.Registry, users interface {
	Get(context.Context, domain.ID) (domain.User, error)
}) (*portablesource.Service, error) {
	if repo == nil || aud == nil || reg == nil || users == nil {
		return nil, errors.New("portable source association requires staging, audit, settings, and user access")
	}
	gate, err := portablesource.NewInstallGate(reg, users)
	if err != nil {
		return nil, err
	}
	return portablesource.New(repo, gate, aud)
}

// PortableSource returns the association service. It has no HTTP route.
func (a *App) PortableSource() *portablesource.Service {
	if a == nil {
		return nil
	}
	return a.portableSource
}
