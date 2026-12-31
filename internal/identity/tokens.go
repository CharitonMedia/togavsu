package identity

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// IssuedToken is the one response that contains the bearer secret.
type IssuedToken struct {
	Token  TokenView
	Secret string
}

// IssueToken mints a bearer token. Only an admin may issue one.
// Scopes cannot exceed the issuer or the bound user, or the module's approved list.
func (s *Service) IssueToken(ctx context.Context, caller Caller, in Issue) (IssuedToken, error) {
	if !caller.Principal.HasRole(domain.RoleAdmin) {
		return IssuedToken{}, domain.Forbidden("admin role is required")
	}
	if in.Name == "" || len(in.Scopes) == 0 {
		return IssuedToken{}, domain.Invalid("scopes", "name and scopes are required")
	}
	if in.UserID.IsZero() == (in.ModuleID == "") {
		return IssuedToken{}, domain.Invalid("user_id", "bind the token to a user or a module")
	}
	ceiling := map[string]struct{}{}
	if caller.Principal.Source == domain.SourceUI {
		ceiling = scopesForRoles(caller.Principal.Roles)
	} else {
		if err := caller.RequireScopes("tokens:write"); err != nil {
			return IssuedToken{}, err
		}
		for _, scope := range caller.Scopes {
			ceiling[scope] = struct{}{}
		}
	}
	allowed, err := s.allowedScopes(ctx, in)
	if err != nil {
		return IssuedToken{}, err
	}
	for _, scope := range in.Scopes {
		if !knownScope(scope) {
			return IssuedToken{}, domain.Invalid("scopes", "unknown scope")
		}
		if _, modOnly := moduleOnlyScopes[scope]; modOnly && in.ModuleID == "" {
			return IssuedToken{}, apiCode("scope_denied", "scope is for module tokens only")
		}
		if _, ok := ceiling[scope]; !ok && !viewScope(scope) {
			return IssuedToken{}, apiCode("scope_denied", "issuer cannot grant this scope")
		}
		if viewScope(scope) {
			if _, ok := ceiling[scope]; !ok && caller.Principal.Source != domain.SourceUI {
				return IssuedToken{}, apiCode("scope_denied", "issuer cannot grant this scope")
			}
		} else if _, ok := ceiling[scope]; !ok {
			return IssuedToken{}, apiCode("scope_denied", "issuer cannot grant this scope")
		}
		if _, ok := allowed[scope]; !ok {
			return IssuedToken{}, apiCode("scope_denied", "scope exceeds the owner")
		}
	}
	return s.mint(ctx, caller.Principal, in)
}

// IssueModuleToken mints the token an installed module runs with, for an admin who
// approved the module's permissions. An admin's API token with modules:write may approve
// what the admin can approve on screen, so the scopes here are not limited to the token's
// own. That holds for a module's token only: a person's token goes through IssueToken,
// where the issuer's own scopes stay the limit. No HTTP body reaches this method; the
// module service calls it with the permissions stored for the install.
func (s *Service) IssueModuleToken(ctx context.Context, caller Caller, module string, scopes []string) (IssuedToken, error) {
	if err := managesModules(caller); err != nil {
		return IssuedToken{}, err
	}
	if module == "" || len(scopes) == 0 {
		return IssuedToken{}, domain.Invalid("scopes", "module and scopes are required")
	}
	for _, scope := range scopes {
		if !knownScope(scope) {
			return IssuedToken{}, domain.Invalid("scopes", "unknown scope")
		}
	}
	return s.mint(ctx, caller.Principal, Issue{Name: "module " + module, ModuleID: module, Scopes: scopes})
}

// managesModules is who may give a module its token: an admin, signed in or through
// their own API token with modules:write. A module, or a module acting for an admin, may
// not.
func managesModules(caller Caller) error {
	p := caller.Principal
	if p.UserID.IsZero() || p.ModuleID != "" || !p.HasRole(domain.RoleAdmin) {
		return domain.Forbidden("admin role is required")
	}
	switch p.Source {
	case domain.SourceUI:
		return nil
	case domain.SourceAPIToken:
		return caller.RequireScopes("modules:write")
	default:
		return domain.Forbidden("admin role is required")
	}
}

// mint stores a token already checked by its caller and returns its secret once.
func (s *Service) mint(ctx context.Context, who domain.Principal, in Issue) (IssuedToken, error) {
	raw, err := randomToken()
	if err != nil {
		return IssuedToken{}, err
	}
	encoded, err := encodeScopes(in.Scopes)
	if err != nil {
		return IssuedToken{}, err
	}
	meta, err := s.meta(who.UserID)
	if err != nil {
		return IssuedToken{}, err
	}
	row := domain.APIToken{
		Meta: meta, UserID: in.UserID, ModuleID: in.ModuleID, Name: in.Name,
		TokenHash: digest(raw), Scopes: encoded,
	}
	if err := s.audit.Atomic(ctx, func(ctx context.Context) error {
		if err := s.tokens.Insert(ctx, row); err != nil {
			return err
		}
		return s.record(ctx, who, audit.Change{
			Entity: "api_token", EntityID: row.ID, Field: "token_hash", New: raw, Secret: true,
		})
	}); err != nil {
		return IssuedToken{}, err
	}
	return IssuedToken{Token: tokenView(row), Secret: raw}, nil
}

func (s *Service) allowedScopes(ctx context.Context, in Issue) (map[string]struct{}, error) {
	if in.ModuleID != "" {
		if len(in.Approved) == 0 {
			return nil, apiCode("scope_denied", "module approval list is empty")
		}
		out := map[string]struct{}{}
		for _, scope := range in.Approved {
			if knownScope(scope) {
				out[scope] = struct{}{}
			}
		}
		return out, nil
	}
	user, err := s.users.Get(ctx, in.UserID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, domain.NotFound("user")
	}
	if err != nil {
		return nil, err
	}
	roles, err := rolesOf(user)
	if err != nil {
		return nil, err
	}
	return scopesForRoles(roles), nil
}

// ListTokens returns the caller's tokens. An admin sees every token.
func (s *Service) ListTokens(ctx context.Context, caller Caller) ([]TokenView, error) {
	if err := caller.RequireScopes("tokens:read"); err != nil {
		return nil, err
	}
	filter := repository.Filter{}
	if !caller.Principal.HasRole(domain.RoleAdmin) {
		if caller.Principal.UserID.IsZero() {
			return nil, domain.Unauthenticated("sign in is required")
		}
		filter.UserID = caller.Principal.UserID
	}
	page, err := s.tokens.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	var out []TokenView
	for _, row := range page.Items {
		if !caller.Principal.HasRole(domain.RoleAdmin) && row.UserID != caller.Principal.UserID {
			continue
		}
		out = append(out, tokenView(row))
	}
	return out, nil
}

// GetToken returns one token. Another user's token is not found.
func (s *Service) GetToken(ctx context.Context, caller Caller, id domain.ID) (TokenView, error) {
	if err := caller.RequireScopes("tokens:read"); err != nil {
		return TokenView{}, err
	}
	row, err := s.visibleToken(ctx, caller, id)
	if err != nil {
		return TokenView{}, err
	}
	return tokenView(row), nil
}

// RevokeToken spends a token. Another user's token is not found.
func (s *Service) RevokeToken(ctx context.Context, caller Caller, id domain.ID) error {
	if err := caller.RequireScopes("tokens:write"); err != nil {
		return err
	}
	row, err := s.visibleToken(ctx, caller, id)
	if err != nil {
		return err
	}
	if row.RevokedAt != nil {
		return nil
	}
	return s.revokeToken(ctx, row, caller.Principal)
}

// RevokeModuleToken spends a module's token when the module is updated, disabled or
// removed. An API token needs modules:write for it, the scope those operations take.
func (s *Service) RevokeModuleToken(ctx context.Context, caller Caller, id domain.ID) error {
	if err := caller.RequireScopes("modules:write"); err != nil {
		return err
	}
	row, err := s.visibleToken(ctx, caller, id)
	if err != nil {
		return err
	}
	if row.ModuleID == "" {
		return domain.NotFound("api token")
	}
	if row.RevokedAt != nil {
		return nil
	}
	return s.revokeToken(ctx, row, caller.Principal)
}

func (s *Service) revokeToken(ctx context.Context, row domain.APIToken, who domain.Principal) error {
	now := s.now().UTC()
	row.RevokedAt = &now
	row.UpdatedAt = now
	return s.audit.Atomic(ctx, func(ctx context.Context) error {
		if err := s.tokens.Update(ctx, row); err != nil {
			return err
		}
		return s.record(ctx, who, audit.Change{
			Entity: "api_token", EntityID: row.ID, Field: "revoked_at", New: "revoked",
		})
	})
}

func (s *Service) visibleToken(ctx context.Context, caller Caller, id domain.ID) (domain.APIToken, error) {
	row, err := s.tokens.Get(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.APIToken{}, domain.NotFound("api token")
	}
	if err != nil {
		return domain.APIToken{}, err
	}
	if caller.Principal.HasRole(domain.RoleAdmin) {
		return row, nil
	}
	if row.UserID.IsZero() || row.UserID != caller.Principal.UserID {
		return domain.APIToken{}, domain.NotFound("api token")
	}
	return row, nil
}

func tokenView(row domain.APIToken) TokenView {
	scopes, _ := decodeScopes(row.Scopes)
	return TokenView{
		ID: row.ID, Name: row.Name, UserID: row.UserID, ModuleID: row.ModuleID,
		Scopes: scopes, Revoked: row.RevokedAt != nil, CreatedAt: row.CreatedAt,
	}
}
