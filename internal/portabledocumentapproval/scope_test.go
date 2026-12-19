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

// A commit request's caller authorization is made only by AuthorizeCaller and
// bound to a destination only by AuthorizeCallerDestination. A zero, or a
// caller-only, Committer, or one bound to another destination, revalidates
// nothing, so revalidation cannot be reached without the request-start
// decision. This service has no store, gate, or directory, so a check that
// read one would panic.
func TestRevalidateForNeedsTheRequestStartAuthorization(t *testing.T) {
	ctx := context.Background()
	svc := &Service{installID: "synthetic-install"}
	req := Request{FirmID: "synthetic-install", JobID: "job-1", MatterID: "matter", FolderID: "folder", Revision: "r"}
	admin := with(domain.Principal{UserID: "synthetic-admin", Roles: []domain.Role{domain.RoleAdmin}}, domain.SourceUI)
	for name, c := range map[string]Committer{
		"zero":             {},
		"caller only":      {principal: admin, authorized: true},
		"other matter":     {principal: admin, authorized: true, destination: true, matterID: "other", folderID: "folder"},
		"other folder":     {principal: admin, authorized: true, destination: true, matterID: "matter", folderID: ""},
		"destination only": {principal: admin, destination: true, matterID: "matter", folderID: "folder"},
	} {
		if _, err := svc.RevalidateFor(ctx, c, req); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: RevalidateFor = %v", name, err)
		}
	}
	if _, err := svc.AuthorizeCallerDestination(ctx, Committer{}, "matter", "folder"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("AuthorizeCallerDestination without a caller decision = %v", err)
	}
}
