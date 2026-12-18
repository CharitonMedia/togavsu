package portablesource

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// InstallFirmID is the destination scope inside one installation's own
// staging repository. It is independent of the firm's editable display name.
const InstallFirmID = "local-installation"

// FirmGate reports whether a principal administers one destination firm.
// An implementation must not read staged archives or evidence.
type FirmGate interface {
	Allows(ctx context.Context, principal domain.Principal, firmID string) error
}

// UserDirectory reads one user. The identity user store implements it.
type UserDirectory interface {
	Get(ctx context.Context, id domain.ID) (domain.User, error)
}

type installGate struct {
	users UserDirectory
}

// NewInstallGate checks the local installation scope and the stored user.
func NewInstallGate(users UserDirectory) (FirmGate, error) {
	if users == nil {
		return nil, errors.New("portable source firm access requires a user directory")
	}
	return installGate{users: users}, nil
}

// Allows checks the installation scope before looking up the administrator.
func (g installGate) Allows(ctx context.Context, principal domain.Principal, firmID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if firmID != InstallFirmID {
		return ErrUnavailable
	}
	user, err := g.users.Get(ctx, principal.UserID)
	if err != nil || !user.Active || user.MustChangePassword || user.ID != principal.UserID {
		return ErrUnavailable
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return ErrUnavailable
	}
	stored := domain.Principal{UserID: user.ID, Roles: roles}
	if !stored.HasRole(domain.RoleAdmin) {
		return ErrUnavailable
	}
	return nil
}
