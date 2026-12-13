//go:build demo

package identity

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

func TestPublicDemoIdentityGates(t *testing.T) {
	ctx := context.Background()
	b := newDefaultBox(t)
	if !demo.Enabled {
		t.Fatal("demo tag disabled")
	}
	if _, err := b.svc.DemoSignIn(ctx, domain.RoleAdmin); err == nil {
		t.Fatal("non-test install accepted")
	}
	if err := b.svc.SetupTestInstall(ctx, TestInstallInput{FirmName: "Fictional", TimeZone: "America/Chicago", AdminName: "Fictional Admin", AdminEmail: "admin@example.test"}); err != nil {
		t.Fatal(err)
	}
	admin, err := b.svc.DemoSignIn(ctx, domain.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	caller, err := b.svc.Authenticate(ctx, Presented{SessionToken: admin.SessionToken})
	if err != nil {
		t.Fatal(err)
	}
	for role, email := range map[domain.Role]string{domain.RoleAttorney: "avery.quill@example.test", domain.RoleStaff: "casey.paper@example.test", domain.RoleAccountant: "taylor.sum@example.test", domain.RoleClient: "client1@example.test"} {
		user, err := b.svc.CreateTestUser(ctx, caller, NewUser{Name: "Fictional sample", Email: email, Roles: []domain.Role{role}})
		if err != nil {
			t.Fatal(err)
		}
		res, err := b.svc.DemoSignIn(ctx, role)
		if err != nil || res.User.ID != user.ID || res.SessionToken == "" {
			t.Fatalf("%s: %+v %v", role, res, err)
		}
		c, err := b.svc.Authenticate(ctx, Presented{SessionToken: res.SessionToken, Write: true, CSRF: res.CSRFToken})
		if err != nil || !c.Principal.HasRole(role) {
			t.Fatalf("invalid session: %+v %v", c, err)
		}
	}
	for _, password := range []string{"", "typed value"} {
		if _, err := b.svc.Login(ctx, "admin@example.test", password); err == nil {
			t.Fatal("typed sign-in accepted for the hidden demo admin password")
		}
	}
	rows, err := b.log.List(ctx, repository.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"admin", "attorney", "staff", "accountant", "client"} {
		found := false
		for _, row := range rows.Items {
			if row.Reason == "demo sign-in as "+role {
				found = true
			}
		}
		if !found {
			t.Fatal("missing demo audit", role)
		}
	}
	for _, role := range []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleClient} {
		sample, err := demoAccount(ctx, b.mem.Users(), role)
		if err != nil || sample.ID.IsZero() {
			t.Fatal(role, err)
		}
		for _, change := range []func(*domain.User){
			func(u *domain.User) { u.Active = false },
			func(u *domain.User) { u.Name = "Renamed" },
			func(u *domain.User) { u.Email = "other@example.test" },
			func(u *domain.User) { u.Roles = "[]" },
			func(u *domain.User) { u.MustChangePassword = true },
			func(u *domain.User) { u.ContactID = domain.ID("00000000-0000-7000-8000-000000000001") },
		} {
			next := sample
			change(&next)
			if err := b.mem.Users().Update(ctx, next); err == nil {
				t.Fatalf("%s: a visitor changed the account behind a demo button: %+v", role, next)
			}
		}
		before, err := b.svc.passwords.GetByUser(ctx, sample.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.svc.SetTemporaryPassword(ctx, caller.Principal, sample.ID, "Fictional temporary 123"); err == nil || !strings.Contains(err.Error(), demo.Locked) {
			t.Fatalf("%s: a temporary password was set on a demo button account: %v", role, err)
		}
		if after, err := b.svc.passwords.GetByUser(ctx, sample.ID); err != nil || after.Argon2Hash != before.Argon2Hash {
			t.Fatalf("%s: the refused temporary password still changed the stored one: %v", role, err)
		}
		if button, err := b.svc.DemoButtonAccount(ctx, sample.ID); err != nil || !button {
			t.Fatal(role, "not reported as a demo button account", err)
		}
		res, err := b.svc.DemoSignIn(ctx, role)
		if err != nil {
			t.Fatal(role, err)
		}
		c, err := b.svc.Authenticate(ctx, Presented{SessionToken: res.SessionToken, Write: true, CSRF: res.CSRFToken})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.svc.ResetTOTP(ctx, c, Factor{}); err == nil || !strings.Contains(err.Error(), "two-factor") {
			t.Fatalf("%s: a visitor started two-factor on a demo button account: %v", role, err)
		}
		if _, err := b.svc.ConfirmReset(ctx, c, "any", "000000"); err == nil || !strings.Contains(err.Error(), "two-factor") {
			t.Fatalf("%s: a visitor confirmed two-factor on a demo button account: %v", role, err)
		}
		// The email change is refused at the request, before any token goes out.
		if err := b.svc.GuardEmailChange(ctx, sample.ID); err == nil || !strings.Contains(err.Error(), demo.Locked) {
			t.Fatalf("%s: My profile's email change guard passed a demo button account: %v", role, err)
		}
		if _, err := b.svc.RequestEmailChange(ctx, c, "visitor.next@example.test"); err == nil || !strings.Contains(err.Error(), demo.Locked) {
			t.Fatalf("%s: a visitor asked to change a demo button account's email: %v", role, err)
		}
	}
	extra, err := b.svc.CreateTestUser(ctx, caller, NewUser{Name: "Visitor made", Email: "visitor@example.test", Roles: []domain.Role{domain.RoleAttorney}})
	if err != nil {
		t.Fatal(err)
	}
	if button, err := b.svc.DemoButtonAccount(ctx, extra.ID); err != nil || button {
		t.Fatal("a visitor-created account reported as a demo button account", err)
	}
	if err := b.svc.GuardEmailChange(ctx, extra.ID); err != nil {
		t.Fatal("a visitor-created account's email change was refused", err)
	}
	extra.Name = "Visitor renamed"
	extra.Active = false
	if err := b.mem.Users().Update(ctx, extra); err != nil {
		t.Fatal("a visitor-created account should stay editable", err)
	}
	user := admin.User
	user.Email = "real@example.com"
	if err := b.mem.Users().Update(demo.WithSetup(ctx), user); err != nil {
		t.Fatal(err)
	}
	if _, err := b.svc.DemoSignIn(ctx, domain.RoleAdmin); err == nil || !strings.Contains(err.Error(), "@example.test") {
		t.Fatal("nonfictional admin accepted", err)
	}
}
