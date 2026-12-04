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
	selected, err := demoAccount(ctx, s.users, role)
	if err != nil {
		return LoginResult{}, err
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

// demoSampleEmails are the accounts behind the non-admin demo buttons.
var demoSampleEmails = map[domain.Role]string{domain.RoleAttorney: "avery.quill@example.test", domain.RoleStaff: "casey.paper@example.test", domain.RoleAccountant: "taylor.sum@example.test", domain.RoleClient: "client1@example.test"}

// demoAccount picks the account a demo button signs in to. Admin is the setup
// administrator; every other role is the sample loader's first account for that
// role. A visitor-created user must never replace one.
func demoAccount(ctx context.Context, users repository.Users, role domain.Role) (domain.User, error) {
	page, err := users.List(ctx, repository.Filter{})
	if err != nil {
		return domain.User{}, err
	}
	sort.Slice(page.Items, func(i, j int) bool {
		if page.Items[i].CreatedAt.Equal(page.Items[j].CreatedAt) {
			return page.Items[i].ID < page.Items[j].ID
		}
		return page.Items[i].CreatedAt.Before(page.Items[j].CreatedAt)
	})
	for _, user := range page.Items {
		if user.ID == domain.SystemUserID {
			continue
		}
		roles, err := rolesOf(user)
		if err != nil {
			return domain.User{}, err
		}
		if !principalOf(user, roles).HasRole(role) {
			continue
		}
		if role != domain.RoleAdmin && normalizeEmail(user.Email) != demoSampleEmails[role] {
			continue
		}
		return user, nil
	}
	return domain.User{}, nil
}

// guardDemoSample stops a visitor from breaking a demo button for everyone until
// the next reset: the accounts behind the buttons keep their name, email, roles
// and active state, and can't be made to change their password. Every other
// account, including ones visitors create, stays fully editable. The host-only
// setup commands carry demo.WithSetup and are not limited.
func guardDemoSample(ctx context.Context, users repository.Users, next domain.User) error {
	if !demo.Enabled || demo.IsSetup(ctx) {
		return nil
	}
	have, err := users.Get(ctx, next.ID)
	if err != nil {
		return err
	}
	if have.Name == next.Name && normalizeEmail(have.Email) == normalizeEmail(next.Email) && have.Roles == next.Roles &&
		have.Active == next.Active && (have.MustChangePassword || !next.MustChangePassword) {
		return nil
	}
	for _, role := range []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant, domain.RoleClient} {
		sample, err := demoAccount(ctx, users, role)
		if err != nil {
			return err
		}
		if sample.ID == have.ID {
			return domain.Forbidden(demo.Locked + ": the sample accounts behind the sign-in buttons can't be changed")
		}
	}
	return nil
}
