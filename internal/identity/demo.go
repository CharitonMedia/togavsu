package identity

import (
	"context"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// DemoSignIn uses the regular session writer, with a separate compile-time gate.
// It deliberately does not relax LoginFrom's private-network restriction.
func (s *Service) DemoSignIn(ctx context.Context, role domain.Role) (LoginResult, error) {
	if !demo.Enabled {
		return LoginResult{}, domain.NotFound("demo sign-in")
	}
	switch role {
	case domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant, domain.RoleClient:
	default:
		return LoginResult{}, domain.Forbidden("Unknown demo role")
	}
	test, err := s.flag(ctx, "install.test_install")
	if err != nil {
		return LoginResult{}, err
	}
	if !test {
		return LoginResult{}, domain.Forbidden("Demo sign-in requires a test install")
	}
	page, err := s.users.List(ctx, repository.Filter{})
	if err != nil {
		return LoginResult{}, err
	}
	sort.Slice(page.Items, func(i, j int) bool {
		if page.Items[i].CreatedAt.Equal(page.Items[j].CreatedAt) {
			return page.Items[i].ID < page.Items[j].ID
		}
		return page.Items[i].CreatedAt.Before(page.Items[j].CreatedAt)
	})
	// Admin is the setup administrator; all other choices are the sample loader's
	// first account for that role. A visitor-created user must never replace one.
	emails := map[domain.Role]string{domain.RoleAttorney: "avery.quill@example.test", domain.RoleStaff: "casey.paper@example.test", domain.RoleAccountant: "taylor.sum@example.test", domain.RoleClient: "client1@example.test"}
	var selected domain.User
	for _, user := range page.Items {
		if user.ID == domain.SystemUserID {
			continue
		}
		roles, err := rolesOf(user)
		if err != nil {
			return LoginResult{}, err
		}
		if !principalOf(user, roles).HasRole(role) {
			continue
		}
		if role != domain.RoleAdmin && normalizeEmail(user.Email) != emails[role] {
			continue
		}
		selected = user
		break
	}
	if selected.ID.IsZero() {
		return LoginResult{}, domain.Forbidden("The sample account is unavailable")
	}
	var result LoginResult
	err = s.withUser(ctx, selected.ID, func() error {
		user, err := s.users.Get(ctx, selected.ID)
		if err != nil {
			return err
		}
		if !user.Active || !strings.HasSuffix(normalizeEmail(user.Email), "@example.test") {
			return domain.Forbidden("Demo sign-in requires an active @example.test account")
		}
		roles, err := rolesOf(user)
		if err != nil {
			return err
		}
		if !principalOf(user, roles).HasRole(role) {
			return domain.Forbidden("The sample role is unavailable")
		}
		return s.audit.Atomic(ctx, func(ctx context.Context) error {
			if err := s.record(ctx, principalOf(user, roles), audit.Change{Entity: "login", EntityID: user.ID, Field: signInField, New: "succeeded", Reason: "demo sign-in as " + string(role)}); err != nil {
				return err
			}
			result, err = s.openSession(ctx, user, roles, false)
			return err
		})
	})
	return result, err
}
