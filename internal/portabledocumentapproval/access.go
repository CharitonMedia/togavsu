package portabledocumentapproval

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
)

// UserDirectory reads one user. The identity user store implements it.
type UserDirectory interface {
	Get(ctx context.Context, id domain.ID) (domain.User, error)
}

// DestinationAuthorizer checks the current permission to add a file at a
// matter and folder. An implementation must apply matter walls and must not
// store a file or a byte.
type DestinationAuthorizer interface {
	AuthorizeDestination(ctx context.Context, principal domain.Principal, matterID, folderID domain.ID) error
}

func administrator(principal domain.Principal) bool {
	return !principal.UserID.IsZero() && principal.ModuleID == "" && principal.PublicWorkflowID == "" && !principal.MustChangePassword && principal.HasRole(domain.RoleAdmin) &&
		(principal.Source == domain.SourceUI || principal.Source == domain.SourceAPIToken)
}

// AuthorizeCaller reports whether principal is a current trusted administrator
// of this installation. It does not read an upload, an approval, or a
// revision. A refusal is ErrUnavailable.
func (s *Service) AuthorizeCaller(ctx context.Context, principal domain.Principal) error {
	if s == nil {
		return ErrUnavailable
	}
	return s.authorizeActor(ctx, principal)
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
	if _, err := s.storedPrincipal(ctx, id); err != nil {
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

func installGate(users UserDirectory, installID string) (portablesource.FirmGate, error) {
	return portablesource.NewInstallGate(users, installID)
}

func destinationErr(err error) error {
	if err == nil {
		return nil
	}
	var api *domain.APIError
	if !errors.As(err, &api) {
		return ErrUnavailable
	}
	switch api.Code {
	case domain.CodeNotFound, domain.CodeForbidden:
		return Denial{Reason: ReasonUnauthorized}
	case domain.CodeValidation:
		return Denial{Reason: ReasonRejected}
	default:
		return ErrUnavailable
	}
}
