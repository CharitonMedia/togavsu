package core

import (
	"context"
	"log"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

// changePasswordCaller is the caller when they still have a temporary password to
// replace here. Anyone else is sent on.
func (a *App) changePasswordCaller(w http.ResponseWriter, r *http.Request) (identity.Caller, bool) {
	c, err := a.caller(r)
	to := "/login"
	if err == nil {
		if to = afterSignInPath(c.Principal); to == changePasswordPath {
			return c, true
		}
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
	return c, false
}

func (a *App) changePasswordPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.changePasswordCaller(w, r); ok {
		a.front(w, r, http.StatusOK, "change_password", view{Title: "Choose a new password", CSRF: csrfOf(r)})
	}
}

func (a *App) changePasswordPost(w http.ResponseWriter, r *http.Request) {
	c, ok := a.changePasswordCaller(w, r)
	if !ok {
		return
	}
	again := func(code int, text string) {
		a.front(w, r, code, "change_password", view{Title: "Choose a new password", CSRF: csrfOf(r), Error: text})
	}
	next := r.PostFormValue("new_password")
	if next != r.PostFormValue("confirm_password") {
		again(http.StatusBadRequest, "The two passwords don't match. Type the same one in both boxes.")
		return
	}
	if err := a.Identity.ChangePassword(r.Context(), c, r.PostFormValue("current_password"), next); err != nil {
		again(status(err), message(err))
		return
	}
	http.Redirect(w, r, "/home", http.StatusSeeOther)
}

// tellUser emails one user in the background, as password reset mail goes out. A failure
// is logged without the address.
func (a *App) tellUser(to domain.User, subject, text string) {
	if to.Email == "" || a.sysMail == nil {
		return
	}
	a.bgMu.Lock()
	defer a.bgMu.Unlock()
	if a.bgClosed {
		return
	}
	spawn(&a.recoveryWG, func() {
		ctx := a.recoveryCtx
		if ctx == nil {
			ctx = context.Background()
		}
		if err := a.sysMail.Send(ctx, billing.Message{To: []string{to.Email}, Subject: subject, Text: text}); err != nil {
			log.Printf("core: account notice was not sent: %v", err)
		}
	})
}
