package identity

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Helping someone sign in takes an admin on a browser. A token, a module and any other
// role are refused before anything is read or written.
func TestSignInHelpIsForASignedInAdmin(t *testing.T) {
	b := newBox(t)
	ctx := context.Background()
	u, err := b.svc.CreateClientPortalUser(ctx, domain.Principal{Source: domain.SourceService, ModuleID: "intake"}, "Synthetic Client", "help@example.com", domain.SystemUserID, "synthetic-portal-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := domain.Principal{UserID: "adm", Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI, SessionID: "s1"}
	token, module, staff, loose := admin, admin, admin, admin
	token.Source, token.TokenID, token.SessionID = domain.SourceAPIToken, "t1", ""
	module.Source, module.ModuleID = domain.SourceModule, "intake"
	staff.Roles = []domain.Role{domain.RoleStaff, domain.RoleAttorney}
	loose.SessionID = ""
	also := func(context.Context, domain.User) error { t.Error("the change ran"); return nil }
	for name, p := range map[string]domain.Principal{"token": token, "module": module, "staff": staff, "no session": loose} {
		c := Caller{Principal: p, Scopes: []string{"users:write", "profile:write"}}
		if err := b.svc.UnlockSignIn(ctx, c, "x", u.ID, also); codeOf(err) != domain.CodeForbidden {
			t.Errorf("%s unlocked: %v", name, err)
		}
		if pw, err := b.svc.GiveTemporaryPassword(ctx, c, "x", u.ID, also); codeOf(err) != domain.CodeForbidden || pw != "" {
			t.Errorf("%s set a password: %v", name, err)
		}
		if err := b.svc.RemoveTwoFactor(ctx, c, "x", u.ID, also); codeOf(err) != domain.CodeForbidden {
			t.Errorf("%s removed two-factor: %v", name, err)
		}
	}
	// An admin's session with a password that isn't theirs goes no further either.
	if err := b.svc.UnlockSignIn(ctx, Caller{Principal: admin}, "x", u.ID, also); err == nil {
		t.Error("an unproven admin unlocked an account")
	}
	for _, id := range []domain.ID{admin.UserID, domain.SystemUserID} {
		if err := b.svc.UnlockSignIn(ctx, Caller{Principal: admin}, "x", id, also); codeOf(err) != domain.CodeValidation {
			t.Errorf("%s: %v", id, err)
		}
	}
}

// A password proved right before an admin replaced it no longer counts once the change
// has the account's lock.
func TestReplacedPasswordNoLongerCounts(t *testing.T) {
	b := newBox(t)
	ctx := context.Background()
	service := domain.Principal{Source: domain.SourceService, ModuleID: "intake"}
	const old, next = "synthetic-portal-password", "synthetic-temporary-password"
	u, err := b.svc.CreateClientPortalUser(ctx, service, "Synthetic Client", "late@example.com", domain.SystemUserID, old)
	if err != nil {
		t.Fatal(err)
	}
	c := Caller{Principal: domain.Principal{UserID: u.ID, Roles: []domain.Role{domain.RoleClient}, Source: domain.SourceUI, SessionID: "s1"}}
	user, roles, hash, ok, err := b.svc.currentPassword(ctx, c, old)
	if err != nil || !ok {
		t.Fatalf("old password: %v %v", ok, err)
	}
	if err := b.svc.passwordGate(ctx, user, roles, hash, ok); err != nil {
		t.Fatal(err)
	}
	if err := b.svc.SetTemporaryPassword(ctx, service, u.ID, next); err != nil {
		t.Fatal(err)
	}
	if err := b.svc.passwordGate(ctx, user, roles, hash, ok); codeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("the replaced password still counts: %v", err)
	}
}
