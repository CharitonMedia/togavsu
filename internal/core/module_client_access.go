package core

import (
	"github.com/CharitonMedia/togavsu/internal/domain"
	"net/http"
)

// Only grant admits a module without a viewer. The other operations keep the
// staff gate, and principal enforces approved scopes and public_operations.
func (a *App) clientInvitationCaller(w http.ResponseWriter, r *http.Request) (domain.Principal, bool) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return p, false
	}
	if p.ModuleID == "" || !p.UserID.IsZero() {
		return a.clientAccessPrincipal(w, r, p, true)
	}
	c, err := a.caller(r)
	if err == nil {
		err = c.RequireScopes("client_access:write")
	}
	if err != nil {
		writeErr(w, shared(err))
		return p, false
	}
	return p, true
}
