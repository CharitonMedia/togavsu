package portabledocumentcommit

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
)

// The request-start caller decision refuses a token without files:write as
// it authenticated before it reads a user, a credential row, or any staged
// data; the stored token's scopes are checked after that, in the PostgreSQL
// tests. This service has no staging repository or file service, and its
// approval service has no store, gate, or directory: a step that read any of
// them would panic.
func TestAuthorizeCallerRefusesInsufficientScopeFirst(t *testing.T) {
	admin := domain.Principal{UserID: "synthetic-admin", Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceAPIToken}
	svc := &Service{approval: &portabledocumentapproval.Service{}}
	for name, scopes := range map[string][]string{
		"no scopes":   nil,
		"read only":   {"files:read"},
		"other write": {"files:share", "notes:write"},
	} {
		p := admin
		p.Scopes = scopes
		caller, err := svc.authorizeCaller(context.Background(), p)
		if !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
		if caller.Principal().UserID != "" {
			t.Errorf("%s: a refused caller received an authorization", name)
		}
	}
}
