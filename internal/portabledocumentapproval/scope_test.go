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
			"AuthorizeCaller": func() error { return svc.AuthorizeCaller(ctx, p) },
			"AuthorizeCommit": func() error { return svc.AuthorizeCommit(ctx, p, "synthetic-approver", "matter", "") },
			"Revalidate":      func() error { return revalidateErr(ctx, svc, p) },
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
