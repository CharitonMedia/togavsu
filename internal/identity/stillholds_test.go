package identity

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A restore set on a countdown starts as the admin who set it, up to four hours
// later. StillHolds is the check at that moment: the user must still be active
// and an admin, and a token behind it must be live and still grant the scope.
// A session that ended in the meantime is no reason to refuse.
func TestStillHoldsRechecksUserRoleAndToken(t *testing.T) {
	ctx := context.Background()
	b := newBox(t)
	started, admin := b.enrollAdmin(t)
	p := admin.Principal
	if err := b.svc.StillHolds(ctx, p, domain.RoleAdmin, "backups:admin"); err != nil {
		t.Fatalf("active admin by session: %v", err)
	}
	if err := b.svc.DeleteSession(ctx, admin, started.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := b.svc.StillHolds(ctx, p, domain.RoleAdmin, "backups:admin"); err != nil {
		t.Fatalf("an ended session refused the admin: %v", err)
	}

	tok, err := b.svc.IssueToken(ctx, admin, Issue{Name: "backups", UserID: p.UserID, Scopes: []string{"backups:admin"}})
	if err != nil {
		t.Fatal(err)
	}
	narrow, err := b.svc.IssueToken(ctx, admin, Issue{Name: "read", UserID: p.UserID, Scopes: []string{"matters:read"}})
	if err != nil {
		t.Fatal(err)
	}
	byToken := domain.Principal{UserID: p.UserID, Roles: p.Roles, Source: domain.SourceAPIToken, TokenID: tok.Token.ID}
	if err := b.svc.StillHolds(ctx, byToken, domain.RoleAdmin, "backups:admin"); err != nil {
		t.Fatalf("live token: %v", err)
	}
	byNarrow := byToken
	byNarrow.TokenID = narrow.Token.ID
	if err := b.svc.StillHolds(ctx, byNarrow, domain.RoleAdmin, "backups:admin"); codeOf(err) != "forbidden" {
		t.Fatalf("token without backups:admin: %v", err)
	}
	if err := b.svc.RevokeToken(ctx, admin, tok.Token.ID); err != nil {
		t.Fatal(err)
	}
	if err := b.svc.StillHolds(ctx, byToken, domain.RoleAdmin, "backups:admin"); codeOf(err) != "forbidden" {
		t.Fatalf("revoked token: %v", err)
	}

	users := b.mem.Users()
	u, err := users.Get(ctx, p.UserID)
	if err != nil {
		t.Fatal(err)
	}
	demoted := u
	demoted.Roles = `["staff"]`
	if err := users.Update(ctx, demoted); err != nil {
		t.Fatal(err)
	}
	if err := b.svc.StillHolds(ctx, p, domain.RoleAdmin, "backups:admin"); codeOf(err) != "forbidden" {
		t.Fatalf("demoted admin: %v", err)
	}
	off := u
	off.Active = false
	if err := users.Update(ctx, off); err != nil {
		t.Fatal(err)
	}
	if err := b.svc.StillHolds(ctx, p, domain.RoleAdmin, "backups:admin"); codeOf(err) != "forbidden" {
		t.Fatalf("deactivated admin: %v", err)
	}
	if err := b.svc.StillHolds(ctx, domain.Principal{}, domain.RoleAdmin); codeOf(err) != "forbidden" {
		t.Fatalf("no user: %v", err)
	}
}
