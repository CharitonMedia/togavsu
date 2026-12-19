package portableapproval

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
)

// UserDirectory reads one user. The identity user store implements it.
type UserDirectory interface {
	Get(ctx context.Context, id domain.ID) (domain.User, error)
}

func administrator(principal domain.Principal) bool {
	return !principal.UserID.IsZero() && principal.ModuleID == "" && !principal.MustChangePassword && principal.HasRole(domain.RoleAdmin) &&
		(principal.Source == domain.SourceUI || principal.Source == domain.SourceAPIToken)
}

func (s *Service) authorizeActor(ctx context.Context, principal domain.Principal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !administrator(principal) || s.installID == "" {
		return ErrUnavailable
	}
	return s.authorizeStored(ctx, principal.UserID)
}

func (s *Service) authorizeStored(ctx context.Context, id domain.ID) error {
	if err := s.gate.Allows(ctx, domain.Principal{UserID: id}, s.installID); err != nil {
		return ErrUnavailable
	}
	stored, err := s.storedPrincipal(ctx, id)
	if err != nil {
		return ErrUnavailable
	}
	contact := domain.Decide(stored, domain.AccessInput{Resource: domain.ResContact, Action: domain.ActionWrite})
	if !contact.Allow || contact.Redact {
		return ErrUnavailable
	}
	return nil
}

func (s *Service) storedPrincipal(ctx context.Context, id domain.ID) (domain.Principal, error) {
	user, err := s.users.Get(ctx, id)
	if err != nil || !user.Active || user.MustChangePassword || user.ID != id {
		return domain.Principal{}, ErrUnavailable
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return domain.Principal{}, ErrUnavailable
	}
	return domain.Principal{UserID: user.ID, Roles: roles, Source: domain.SourceUI}, nil
}

func sensitiveAllowed(principal domain.Principal) bool {
	decision := domain.Decide(principal, domain.AccessInput{Resource: domain.ResSensitiveContact, Action: domain.ActionWrite})
	return decision.Allow && !decision.Redact
}

// installGate adapts the trusted-administrator check already used for source
// binding. Contact write is applied separately in authorizeStored.
func installGate(users UserDirectory, installID string) (portablesource.FirmGate, error) {
	return portablesource.NewInstallGate(users, installID)
}
