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

// CommitScope is the bearer scope a commit needs. Adding a file through the
// file routes needs files:write, and committing an approved original adds one.
const CommitScope = "files:write"

// RequireCommitScope refuses a bearer caller whose token does not hold
// files:write, as identity.Caller.RequireScopes does for the file routes. A
// signed-in session is authorized by role and passes. It reads nothing, so it
// can run before any staged data is read and inside the file transaction. A
// refusal is ErrUnavailable, the same response as any other unauthorized
// caller.
func RequireCommitScope(principal domain.Principal) error {
	switch principal.Source {
	case domain.SourceAPIToken, domain.SourceModule, domain.SourceService:
	default:
		return nil
	}
	for _, scope := range principal.Scopes {
		if scope == CommitScope {
			return nil
		}
	}
	return ErrUnavailable
}

// AuthorizeCaller reports whether principal is a current trusted administrator
// of this installation who may commit: a bearer token must also hold
// files:write. It does not read an upload, an approval, or a revision. A
// refusal is ErrUnavailable.
func (s *Service) AuthorizeCaller(ctx context.Context, principal domain.Principal) error {
	if s == nil {
		return ErrUnavailable
	}
	return s.authorizeCommitter(ctx, principal)
}

// authorizeCommitter is authorizeActor for a step that writes a file or
// returns one already written: the scope is checked first, before any read.
func (s *Service) authorizeCommitter(ctx context.Context, principal domain.Principal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := RequireCommitScope(principal); err != nil {
		return err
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
