package portablesource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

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
	users     UserDirectory
	installID string
}

// NewInstallGate checks the persisted installation identity and the stored user.
// installID is the repository's installation identity, not an editable firm name.
func NewInstallGate(users UserDirectory, installID string) (FirmGate, error) {
	if users == nil {
		return nil, errors.New("portable source firm access requires a user directory")
	}
	if !validInstallID(installID) {
		return nil, errors.New("portable source firm access requires the installation identity")
	}
	return installGate{users: users, installID: installID}, nil
}

func validInstallID(id string) bool {
	if strings.TrimSpace(id) != id {
		return false
	}
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == sha256.Size>>1
}

// Allows checks the installation identity before looking up the administrator.
func (g installGate) Allows(ctx context.Context, principal domain.Principal, firmID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if firmID != g.installID {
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

// AllowsJob authorizes one administrator to resume an existing job in this
// installation. A different firm or an empty job is not a takeover.
func (g installGate) AllowsJob(ctx context.Context, principal domain.Principal, firmID, jobID string) error {
	if jobID == "" || len(jobID) > 1<<8 || strings.TrimSpace(jobID) != jobID || strings.Contains(jobID, "\x00") {
		return ErrUnavailable
	}
	return g.Allows(ctx, principal, firmID)
}
