package identity

import (
	"context"
	"errors"
	"slices"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// StillHolds checks, now, a principal captured earlier (a restore set on a
// countdown keeps the admin who set it). Its user must still be active and hold
// role, and a bearer token behind it must be unrevoked and still grant every
// scope in need. A browser session that ended since does not matter: signing
// out or idling past the timeout is not a reason to call off the restore.
func (s *Service) StillHolds(ctx context.Context, p domain.Principal, role domain.Role, need ...string) error {
	if !p.TokenID.IsZero() {
		row, err := s.tokens.Get(ctx, p.TokenID)
		if errors.Is(err, repository.ErrNotFound) || (err == nil && row.RevokedAt != nil) {
			return domain.Forbidden("the token that set this was revoked")
		}
		if err != nil {
			return err
		}
		scopes, err := decodeScopes(row.Scopes)
		if err != nil {
			return err
		}
		for _, scope := range need {
			if !slices.Contains(scopes, scope) {
				return domain.Forbidden("the token that set this no longer grants " + scope)
			}
		}
	}
	if p.UserID.IsZero() {
		return domain.Forbidden("no user set this")
	}
	user, err := s.users.Get(ctx, p.UserID)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Forbidden("the user who set this is gone")
	}
	if err != nil {
		return err
	}
	if !user.Active {
		return domain.Forbidden("the user who set this is no longer active")
	}
	roles, err := rolesOf(user)
	if err != nil {
		return err
	}
	if !slices.Contains(roles, role) {
		return domain.Forbidden("the user who set this no longer holds the " + string(role) + " role")
	}
	return nil
}
