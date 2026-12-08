//go:build demo

package identity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	switch role {
	case domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant, domain.RoleClient:
	default:
		return LoginResult{}, domain.Forbidden("Unknown demo role")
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
		// The buttons never stand in for a second factor: the sample accounts can't
		// set one up (guardDemoTwoFactor), and one that somehow has it is refused.
		if on, err := s.TOTPConfirmed(ctx, user.ID); err != nil {
			return err
		} else if on {
			return domain.Forbidden("This sample account has two-factor turned on, so it can't be used until the next demo reset")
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
	if demo.IsSetup(ctx) {
		return nil
	}
	have, err := users.Get(ctx, next.ID)
	if err != nil {
		return err
	}
	if have.Name == next.Name && normalizeEmail(have.Email) == normalizeEmail(next.Email) && have.Roles == next.Roles &&
		have.Active == next.Active && have.ContactID == next.ContactID && (have.MustChangePassword || !next.MustChangePassword) {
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

// TestInstallInput identifies the demo's fictional installation. No credentials are accepted.
type TestInstallInput struct {
	FirmName   string
	TimeZone   string
	AdminName  string
	AdminEmail string
}

// ValidateTestInstall lets the CLI reject arguments before connecting to the core.
func ValidateTestInstall(in TestInstallInput) error {
	if strings.TrimSpace(in.FirmName) == "" || strings.TrimSpace(in.AdminName) == "" || normalizeEmail(in.AdminEmail) == "" {
		return domain.Invalid("firm_name", "firm name, admin name, and email are required")
	}
	if strings.TrimSpace(in.TimeZone) == "" {
		return domain.Invalid("time_zone", "time zone is required")
	}
	if _, err := domain.LoadZone(in.TimeZone); err != nil {
		return domain.Invalid("time_zone", "time zone is not recognized")
	}
	if !strings.HasSuffix(normalizeEmail(in.AdminEmail), "@example.test") {
		return domain.Invalid("admin_email", "the demo admin must be an @example.test address")
	}
	return nil
}

// SetupTestInstall runs the normal first-admin setup with a password and backup
// passphrase nobody ever sees. Demo visitors sign in only through the role buttons.
func (s *Service) SetupTestInstall(ctx context.Context, in TestInstallInput) error {
	if err := ValidateTestInstall(in); err != nil {
		return err
	}
	pass, err := demoSecret()
	if err != nil {
		return err
	}
	phrase, err := demoSecret()
	if err != nil {
		return err
	}
	_, err = s.Setup(demo.WithSetup(ctx), SetupInput{FirmName: in.FirmName, TimeZone: in.TimeZone, AdminName: in.AdminName, AdminEmail: in.AdminEmail, Password: pass, BackupPassphrase: phrase})
	return err
}

// CreateTestUser creates a sample account through the normal path with an unseen password.
func (s *Service) CreateTestUser(ctx context.Context, caller Caller, in NewUser) (domain.User, error) {
	pass, err := demoSecret()
	if err != nil {
		return domain.User{}, err
	}
	in.Password = pass
	return s.CreateUser(ctx, caller, in)
}

func demoSecret() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// guardDemoTwoFactor stops visitors setting up two-factor on the accounts behind
// the sign-in buttons, which would lock the next visitor out until the reset.
func guardDemoTwoFactor(ctx context.Context, users repository.Users, userID domain.ID) error {
	button, err := demoButtonAccount(ctx, users, userID)
	if err != nil || !button {
		return err
	}
	return domain.Forbidden(demo.Locked + ": two-factor sign-in can't be set up on the sample accounts behind the sign-in buttons")
}

// guardDemoButtonChange refuses, before any write, a change that the users store
// would refuse for the accounts behind the sign-in buttons.
func guardDemoButtonChange(ctx context.Context, users repository.Users, userID domain.ID) error {
	if demo.IsSetup(ctx) {
		return nil
	}
	button, err := demoButtonAccount(ctx, users, userID)
	if err != nil || !button {
		return err
	}
	return domain.Forbidden(demo.Locked + ": the sample accounts behind the sign-in buttons can't be changed")
}

func demoButtonAccount(ctx context.Context, users repository.Users, userID domain.ID) (bool, error) {
	for _, role := range []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant, domain.RoleClient} {
		sample, err := demoAccount(ctx, users, role)
		if err != nil {
			return false, err
		}
		if !sample.ID.IsZero() && sample.ID == userID {
			return true, nil
		}
	}
	return false, nil
}

// DemoButtonAccount reports whether a user is one of the accounts behind the
// demo sign-in buttons, which stay as loaded until the next reset.
func (s *Service) DemoButtonAccount(ctx context.Context, userID domain.ID) (bool, error) {
	return demoButtonAccount(ctx, s.users, userID)
}
