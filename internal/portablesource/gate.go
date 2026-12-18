package portablesource

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const firmNameKey = "firm.name"

// FirmGate reports whether a principal administers one destination firm.
// An implementation must not read staged archives or evidence.
type FirmGate interface {
	Allows(ctx context.Context, principal domain.Principal, firmID string) error
}

// FirmName reads the install firm name. *settings.Registry implements it.
type FirmName interface {
	Get(ctx context.Context, key string) (string, error)
}

// UserDirectory reads one user. The identity user store implements it.
type UserDirectory interface {
	Get(ctx context.Context, id domain.ID) (domain.User, error)
}

type installGate struct {
	names FirmName
	users UserDirectory
}

// NewInstallGate checks the settings firm name and the stored user.
// A nil dependency is refused. There is no mode that skips either check.
func NewInstallGate(names FirmName, users UserDirectory) (FirmGate, error) {
	if names == nil || users == nil {
		return nil, errors.New("portable source firm access requires the firm name setting and user directory")
	}
	return installGate{names: names, users: users}, nil
}

// Allows compares firmID with firm.name before it reads the user. A mismatch
// or an unavailable setting returns ErrUnavailable and does not read the user.
func (g installGate) Allows(ctx context.Context, principal domain.Principal, firmID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !acceptable(firmID) {
		return ErrUnavailable
	}
	name, err := g.names.Get(ctx, firmNameKey)
	if err != nil || name == "" || name != firmID {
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
