package dashboard

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

// The three things an admin can do for someone who can't sign in. Each needs the admin's
// own password, and there is no API or MCP route for them: an agent never opens a
// person's account.
const (
	helpUnlock       = "unlock"
	helpTempPassword = "temporary_password"
	helpTwoFactor    = "remove_two_factor"
)

// SignInState is what the user page shows about id's way in.
func (a *Accounts) SignInState(ctx context.Context, p domain.Principal, id domain.ID) (identity.SignInState, error) {
	if err := admin(p); err != nil {
		return identity.SignInState{}, err
	}
	return a.Identity.SignInState(ctx, caller(p), id)
}

// HelpSignIn does one of those things for the user and emails them that it happened. It
// returns the notice for the admin and, for a temporary password, the password, which
// exists nowhere else.
func (a *Accounts) HelpSignIn(ctx context.Context, p domain.Principal, id domain.ID, what, password string) (notice, temporary string, err error) {
	if err := admin(p); err != nil {
		return "", "", err
	}
	var who domain.User
	note := func(summary, devices string) func(context.Context, domain.User) error {
		return func(ctx context.Context, u domain.User) error {
			who = u
			if devices != "" {
				if err := a.revokeDevices(ctx, p, id, devices); err != nil {
					return err
				}
			}
			return a.updated(ctx, p, id, summary+" "+u.Name)
		}
	}
	// These write the users row, as UpdateUser does under the same lock.
	a.mu.Lock()
	defer a.mu.Unlock()
	var told string
	switch what {
	case helpUnlock:
		err = a.Identity.UnlockSignIn(ctx, caller(p), password, id, note("Unlocked", ""))
		notice, told = "Unlocked. They can sign in now.", "unlocked your Togavsu account. You can sign in now with the password you had."
	case helpTempPassword:
		temporary, err = a.Identity.GiveTemporaryPassword(ctx, caller(p), password, id, note("Set a temporary password for", "user.temporary_password"))
		told = "set a temporary password for your Togavsu account and will give it to you. You were signed out everywhere, and you choose your own password when you sign in."
	case helpTwoFactor:
		err = a.Identity.RemoveTwoFactor(ctx, caller(p), password, id, note("Removed two-factor for", "user.two_factor_removed"))
		notice = "Two-factor is off for them, and their old recovery codes don't work any more."
		told = "turned off two-factor sign-in for your Togavsu account. You were signed out everywhere, and your old recovery codes don't work any more. You can turn two-factor on again after you sign in."
	default:
		return "", "", domain.Invalid("what", "choose what to do")
	}
	if isCode(err, "locked_out") {
		return "", "", domain.Forbidden("too many wrong passwords, so your own account is locked for now; wait and try again")
	}
	if isCode(err, domain.CodeUnauthenticated) {
		return "", "", domain.Forbidden("your password is not correct")
	}
	if err != nil {
		return "", "", err
	}
	if a.Tell != nil {
		by := "An admin"
		if me, err := a.Users.Get(ctx, p.UserID); err == nil && strings.TrimSpace(me.Name) != "" {
			by = me.Name
		}
		a.Tell(who, "Your Togavsu sign-in was changed", by+" "+told+"\n\nIf you didn't ask for this, tell the firm.")
	}
	return notice, temporary, nil
}

// signInHelpPost draws the page itself after a temporary password, which shows once.
func (h *Handler) signInHelpPost(w http.ResponseWriter, r *http.Request, p domain.Principal) (string, string, any, error) {
	back := "/admin/users/" + url.PathEscape(r.PathValue("user_id"))
	if err := admin(p); err != nil {
		return "", "", nil, err
	}
	a, err := h.accounts()
	if err != nil {
		return redirectErr(w, r, back, err)
	}
	notice, temporary, err := a.HelpSignIn(r.Context(), p, domain.ID(r.PathValue("user_id")), r.PostFormValue("what"), r.PostFormValue("password"))
	if err != nil {
		return redirectErr(w, r, back, err)
	}
	if temporary == "" {
		http.Redirect(w, r, withParam(back, "notice", notice), http.StatusSeeOther)
		return "", "", nil, nil
	}
	name, title, page, err := h.userPage(w, r, p)
	if err != nil {
		return redirectErr(w, r, back, domain.Conflict("a temporary password was set, but Togavsu couldn't show it; set another one"))
	}
	v := page.(userPageView)
	v.Temporary = temporary
	return name, title, v, nil
}
