package dashboard

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

// tokenForm is the Issue a token form on Agents and API and on My profile
// (web/templates/dashboard/token_form.html). It offers the scopes the chosen user's token
// can hold, and after a refusal it keeps what the admin entered.
type tokenForm struct {
	// ID starts the form's element ids: the two forms never share a page, but their
	// labels, tests and links name them apart.
	ID     string
	Name   string
	Owners []tokenOwner
	Scopes []tokenScope
	// Offered and Ticked count the scopes of the chosen owner.
	Offered, Ticked int
	Error           string
	// ErrorField is the control the error is about: name, owner_user_id or scopes.
	ErrorField string
}

// tokenOwner is a user a token can act as. Roles are what app.js matches scopes against
// when the admin picks someone else.
type tokenOwner struct {
	ID          domain.ID
	Name, Email string
	Roles       string
	Chosen      bool
}

// tokenScope is one checkbox. Roles are the roles whose tokens can hold it.
type tokenScope struct {
	ScopeInfo
	Roles           string
	Offered, Ticked bool
}

// tokenInput is what the form sent.
type tokenInput struct {
	Name   string
	Owner  domain.ID
	Scopes []string
}

func readTokenForm(r *http.Request, owner domain.ID) tokenInput {
	return tokenInput{Name: r.PostForm.Get("name"), Owner: owner, Scopes: r.PostForm["scopes"]}
}

// newTokenForm is the empty form for owners, with chosen picked, or the first when chosen
// isn't one of them.
func newTokenForm(id string, owners []domain.User, chosen domain.ID) *tokenForm {
	f := &tokenForm{ID: id}
	for _, u := range owners {
		roles, err := domain.ParseRoles(u.Roles)
		if err != nil {
			continue // identity refuses a token for a user with no readable role
		}
		words := make([]string, len(roles))
		for i, r := range roles {
			words[i] = string(r)
		}
		f.Owners = append(f.Owners, tokenOwner{ID: u.ID, Name: u.Name, Email: u.Email, Roles: strings.Join(words, " ")})
	}
	holders := map[string][]string{}
	for _, role := range AllRoles {
		for _, scope := range identity.UserScopes([]domain.Role{role}) {
			holders[scope] = append(holders[scope], string(role))
		}
	}
	for _, info := range TokenScopes {
		if roles := holders[info.Scope]; len(roles) > 0 {
			f.Scopes = append(f.Scopes, tokenScope{ScopeInfo: info, Roles: strings.Join(roles, " ")})
		}
	}
	f.choose(chosen, nil)
	return f
}

// choose picks owner and ticks the scopes in ticked that owner's token can hold.
func (f *tokenForm) choose(owner domain.ID, ticked []string) {
	var roles []string
	known := slices.ContainsFunc(f.Owners, func(o tokenOwner) bool { return o.ID == owner })
	for i := range f.Owners {
		o := &f.Owners[i]
		o.Chosen = o.ID == owner || !known && roles == nil
		if o.Chosen {
			roles = strings.Fields(o.Roles)
		}
	}
	var offered, tickedNow int
	for i := range f.Scopes {
		s := &f.Scopes[i]
		s.Offered = slices.ContainsFunc(strings.Fields(s.Roles), func(r string) bool { return slices.Contains(roles, r) })
		s.Ticked = s.Offered && slices.Contains(ticked, s.Scope)
		if s.Offered {
			offered++
		}
		if s.Ticked {
			tickedNow++
		}
	}
	f.Offered, f.Ticked = offered, tickedNow
}

// refuse puts what the admin entered back in the form with why it was refused.
func (f *tokenForm) refuse(in tokenInput, err error) {
	f.Name = in.Name
	f.choose(in.Owner, in.Scopes)
	f.Error = errorMessage(err)
	var api *domain.APIError
	if errors.As(err, &api) {
		f.ErrorField = api.Field
	}
}

// status is 422 for a form that came back refused.
func (f *tokenForm) status() int {
	if f != nil && f.Error != "" {
		return http.StatusUnprocessableEntity
	}
	return http.StatusOK
}

func (v adminView) pageStatus() int       { return v.TokenForm.status() }
func (v profilePageView) pageStatus() int { return v.TokenForm.status() }

// beyondOwner refuses scopes that owner's token can't hold, naming them. The form offers
// none of these, so it happens when the owner's role changed after the page was drawn, or
// when the owner was changed without the page's script.
func beyondOwner(owner domain.User, scopes []string) error {
	roles, err := domain.ParseRoles(owner.Roles)
	if err != nil {
		return err
	}
	can := identity.UserScopes(roles)
	var not []string
	for _, s := range scopes {
		if !slices.Contains(can, s) {
			not = append(not, s)
		}
	}
	if len(not) == 0 {
		return nil
	}
	return domain.Invalid("scopes", "A token for "+owner.Name+" can't hold "+strings.Join(not, ", ")+". Check the scopes below, then click Issue token again.")
}
