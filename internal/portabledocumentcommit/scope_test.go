package portabledocumentcommit

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
)

// The in-transaction authorization decision, which runs on the first write
// and on both replay exits, refuses a token without files:write as it
// authenticated before it reads the held approval or locks a row. The locked
// token row is checked after that, in the PostgreSQL tests. This service has
// no staging repository or file service: a step that read either would panic.
func TestHoldAuthorizationRefusesInsufficientScopeFirst(t *testing.T) {
	admin := domain.Principal{UserID: "synthetic-admin", Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceAPIToken}
	for name, scopes := range map[string][]string{
		"no scopes":   nil,
		"read only":   {"files:read"},
		"other write": {"files:share", "notes:write"},
	} {
		p := admin
		p.Scopes = scopes
		err := (&Service{}).holdAuthorization(context.Background(), p, Request{FirmID: "install", JobID: "job-1", Revision: "r"}, portabledocumentapproval.Grant{})
		if !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
