package portabledocumentapproval

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A bearer caller needs files:write to commit, as the file routes require. A
// signed-in session is authorized by role. The scope is decided before any
// user, upload, or approval is read: this service has no store, gate, or
// directory, so a check that read one would panic.
func TestCommitScopeIsCheckedBeforeAnyRead(t *testing.T) {
	ctx := context.Background()
	svc := &Service{installID: "synthetic-install"}
	admin := domain.Principal{UserID: "synthetic-admin", Roles: []domain.Role{domain.RoleAdmin}}
	for name, p := range map[string]domain.Principal{
		"token with no scopes":     with(admin, domain.SourceAPIToken),
		"read-only token":          with(admin, domain.SourceAPIToken, "files:read"),
		"token with other writes":  with(admin, domain.SourceAPIToken, "files:read", "files:share", "notes:write"),
		"scope as a prefix":        with(admin, domain.SourceAPIToken, "files:write:extra", "files:writ"),
		"module without the scope": with(admin, domain.SourceModule, "files:read"),
		"service with no scopes":   with(admin, domain.SourceService),
	} {
		if err := RequireCommitScope(p); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: RequireCommitScope = %v", name, err)
		}
		for step, check := range map[string]func() error{
			"AuthorizeCaller": func() error {
				c, err := svc.AuthorizeCaller(ctx, p)
				if c.authorized || c.destination {
					return errors.New("a refused caller received an authorization")
				}
				return err
			},
			"Revalidate": func() error { return revalidateErr(ctx, svc, p) },
		} {
			if err := check(); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrStale) {
				t.Errorf("%s: %s = %v", name, step, err)
			}
		}
	}
	for name, p := range map[string]domain.Principal{
		"session":                 with(admin, domain.SourceUI),
		"token with files:write":  with(admin, domain.SourceAPIToken, "files:read", "files:write"),
		"module with files:write": with(admin, domain.SourceModule, "files:write"),
	} {
		if err := RequireCommitScope(p); err != nil {
			t.Errorf("%s: RequireCommitScope = %v", name, err)
		}
	}
}

func with(p domain.Principal, source domain.ActorSource, scopes ...string) domain.Principal {
	p.Source = source
	p.Scopes = scopes
	return p
}

func revalidateErr(ctx context.Context, svc *Service, p domain.Principal) error {
	_, err := svc.Revalidate(ctx, p, Request{FirmID: "synthetic-install", JobID: "job-1", Revision: "r"})
	return err
}

// A commit request's authorization is made only by AuthorizeCaller, bound to
// a destination only by AuthorizeCallerDestination, and given its approver
// only by AuthorizeApprover. A zero, caller-only, or approver-less Committer,
// or one bound to another destination, revalidates nothing, so revalidation
// cannot be reached without the preflight decision. This service has no
// store, gate, or directory, so a check that read one would panic.
func TestRevalidateForNeedsTheRequestStartAuthorization(t *testing.T) {
	ctx := context.Background()
	svc := &Service{installID: "synthetic-install"}
	req := Request{FirmID: "synthetic-install", JobID: "job-1", MatterID: "matter", FolderID: "folder", Revision: "r"}
	admin := with(domain.Principal{UserID: "synthetic-admin", Roles: []domain.Role{domain.RoleAdmin}}, domain.SourceUI)
	for name, c := range map[string]Committer{
		"zero":             {},
		"caller only":      {principal: admin, authorized: true},
		"no approver":      {principal: admin, authorized: true, destination: true, matterID: "matter", folderID: "folder"},
		"other matter":     {principal: admin, authorized: true, destination: true, matterID: "other", folderID: "folder", approver: "synthetic-admin"},
		"other folder":     {principal: admin, authorized: true, destination: true, matterID: "matter", folderID: "", approver: "synthetic-admin"},
		"destination only": {principal: admin, destination: true, matterID: "matter", folderID: "folder", approver: "synthetic-admin"},
	} {
		if _, err := svc.RevalidateFor(ctx, c, req); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: RevalidateFor = %v", name, err)
		}
	}
	if _, err := svc.AuthorizeCallerDestination(ctx, Committer{}, "matter", "folder"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("AuthorizeCallerDestination without a caller decision = %v", err)
	}
	for name, c := range map[string]Committer{
		"zero":        {},
		"caller only": {principal: admin, authorized: true},
	} {
		if _, err := svc.AuthorizeApprover(ctx, c, "synthetic-admin"); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: AuthorizeApprover = %v", name, err)
		}
	}
}

// ConfirmDestination reads no user row: it refuses, as stale, a held approval
// whose approver is not the one preflight decided, or a destination other
// than the one preflight was bound to, before it reads anything. This service
// has no store, gate, directory, or destination check, so a read would panic.
func TestConfirmDestinationNeedsThePreflightApprover(t *testing.T) {
	ctx := context.Background()
	svc := &Service{installID: "synthetic-install"}
	admin := with(domain.Principal{UserID: "synthetic-admin", Roles: []domain.Role{domain.RoleAdmin}}, domain.SourceUI)
	c := Committer{principal: admin, authorized: true, destination: true, matterID: "matter", folderID: "folder", approver: "synthetic-approver"}
	for name, tc := range map[string]struct {
		approver       domain.ID
		matter, folder string
	}{
		"other approver": {"synthetic-other", "matter", "folder"},
		"no approver":    {"", "matter", "folder"},
		"other matter":   {"synthetic-approver", "other", "folder"},
		"other folder":   {"synthetic-approver", "matter", ""},
	} {
		if err := svc.ConfirmDestination(ctx, c, tc.approver, tc.matter, tc.folder); !errors.Is(err, ErrStale) {
			t.Errorf("%s: ConfirmDestination = %v", name, err)
		}
	}
	if err := svc.ConfirmDestination(ctx, Committer{}, "synthetic-approver", "matter", "folder"); !errors.Is(err, ErrStale) {
		t.Errorf("zero Committer: ConfirmDestination = %v", err)
	}
}
