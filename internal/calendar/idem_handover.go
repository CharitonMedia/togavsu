package calendar

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// idemScope is the key a stored response is kept under: the person, the token, the
// module, the route and the Idempotency-Key. A module gets a new token when it is updated
// or enabled again, so for a caller acting through a module the token is left empty, and
// its repeat after either still finds the stored response.
func idemScope(user, token domain.ID, module, method, path, key string) string {
	if module != "" {
		token = ""
	}
	return string(user) + "|" + string(token) + "|" + module + "|" + method + " " + path + "|" + key
}

// IdemHolder is one stored response for a route and Idempotency-Key, and who holds it.
type IdemHolder struct {
	Scope  string
	User   domain.ID
	Module string
	Rec    IdemRecord
}

// IdemLock takes the lock every Idempotency-Key request holds while it runs, so no such
// request is in flight until the returned func is called.
func (s *Service) IdemLock() (unlock func()) {
	s.idemMu.Lock()
	return s.idemMu.Unlock
}

// IdemHolders lists every stored response for method, path and key, whoever holds it. The
// caller holds IdemLock.
func (s *Service) IdemHolders(ctx context.Context, method, path, key string) ([]IdemHolder, error) {
	rows, err := s.d.Store.IdemEnding(ctx, "|"+method+" "+path+"|"+key)
	if err != nil {
		return nil, err
	}
	var out []IdemHolder
	for scope, rec := range rows {
		// User and token ids and module ids hold no "|"; the route and key come last.
		user, rest, _ := strings.Cut(scope, "|")
		_, rest, _ = strings.Cut(rest, "|")
		module, rest, _ := strings.Cut(rest, "|")
		if rest != method+" "+path+"|"+key {
			continue
		}
		out = append(out, IdemHolder{Scope: scope, User: domain.ID(user), Module: module, Rec: rec})
	}
	return out, nil
}

// IdemScope is the key a response for this caller, route and Idempotency-Key is kept under.
func IdemScope(user, token domain.ID, module, method, path, key string) string {
	return idemScope(user, token, module, method, path, key)
}

// IdemSet stores rec under scope, replacing what is there. The caller holds IdemLock.
func (s *Service) IdemSet(ctx context.Context, scope string, rec IdemRecord) error {
	return s.d.Store.IdemSet(ctx, scope, rec)
}

// IdemDelete removes the response under scope. The caller holds IdemLock.
func (s *Service) IdemDelete(ctx context.Context, scope string) error {
	return s.d.Store.IdemDelete(ctx, scope)
}
