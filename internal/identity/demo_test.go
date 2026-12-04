//go:build demo

package identity

import (
	"context"
	"net/netip"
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
	if _, err := b.svc.LoginFrom(ctx, "admin@example.test", "", netip.MustParseAddr("8.8.8.8")); err == nil {
		t.Fatal("typed public email-only sign-in relaxed")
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
	user := admin.User
	user.Email = "real@example.com"
	if err := b.mem.Users().Update(ctx, user); err != nil {
		t.Fatal(err)
	}
	if _, err := b.svc.DemoSignIn(ctx, domain.RoleAdmin); err == nil || !strings.Contains(err.Error(), "@example.test") {
		t.Fatal("nonfictional admin accepted", err)
	}
}
