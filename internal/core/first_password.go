package core

import (
	"html/template"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// firstPasswordPath is where a client who was just given portal access chooses their own
// password, instead of waiting for the temporary one to arrive by email (CORE-14).
const firstPasswordPath = "/choose-password"

// firstPasswordLink is the one-use address a public page sends its visitor to once the
// module behind it gave them access. Only the browser that is on that page gets it: a
// module acting on its own, or for a member of staff, does not.
func (a *App) firstPasswordLink(r *http.Request, user domain.ID) string {
	if r.Header.Get(modules.PublicStepHeader) == "" {
		return ""
	}
	token, err := a.Identity.OfferFirstPassword(r.Context(), user, nil)
	if err != nil {
		return ""
	}
	return firstPasswordPath + "?" + url.Values{"token": {token}}.Encode()
}

// portalPath keeps a path in the client portal and drops anything else, so the address of
// this page can't lead a client off the site.
func portalPath(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.IsAbs() || u.Host != "" || u.Path != path.Clean(u.Path) || !strings.HasPrefix(u.Path, "/portal/") {
		return "/portal"
	}
	return (&url.URL{Path: u.Path, RawQuery: u.RawQuery}).String()
}

func (a *App) firstPasswordPage(w http.ResponseWriter, r *http.Request) {
	// There is nothing left to choose, so go on to the portal, which asks them to sign in.
	if a.Identity.FirstPasswordChosen(r.Context(), r.URL.Query().Get("token")) {
		http.Redirect(w, r, portalPath(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	a.renderFirstPassword(w, r, http.StatusOK, r.URL.Query().Get("token"), r.URL.Query().Get("next"), "")
}

func (a *App) firstPasswordPost(w http.ResponseWriter, r *http.Request) {
	token, next, password := r.PostFormValue("token"), r.PostFormValue("next"), r.PostFormValue("new_password")
	if password != r.PostFormValue("confirm_password") {
		a.renderFirstPassword(w, r, http.StatusBadRequest, token, next, "The two passwords don't match. Please type the same one in both boxes.")
		return
	}
	res, err := a.Identity.ChooseFirstPassword(r.Context(), token, password)
	if err != nil {
		a.renderFirstPassword(w, r, status(err), token, next, message(err))
		return
	}
	if res.SessionToken == "" {
		a.loginStep(w, r, res)
		return
	}
	signIn(w, r, res)
	http.Redirect(w, r, portalPath(next), http.StatusSeeOther)
}

func (a *App) renderFirstPassword(w http.ResponseWriter, r *http.Request, code int, token, next, problem string) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	firm, _ := a.Settings.Get(r.Context(), "firm.name")
	view := struct {
		Firm, Token, Next, Problem, SignedIn, Color string
		Look                                        template.CSS
	}{Firm: strings.TrimSpace(firm), Token: token, Next: portalPath(next), Problem: problem}
	// The page they came from can pass on its color, so this one looks like the next step of it.
	color := r.FormValue("color")
	if directoryHexColor.MatchString("#" + color) {
		view.Color, color = color, "#"+color
	} else {
		color = clientPortalHeader(func(key string) string { v, _ := a.Settings.Get(r.Context(), key); return v })
	}
	view.Look = template.CSS("--firm:" + color)
	if p, err := a.principal(r); err == nil && !p.UserID.IsZero() {
		if user, err := a.Identity.GetUser(r.Context(), p.UserID); err == nil {
			view.SignedIn = user.Name
		}
	}
	w.WriteHeader(code)
	if err := firstPasswordTmpl.Execute(w, view); err != nil {
		_, _ = w.Write([]byte("render error"))
	}
}

// A new client sees this page in the middle of booking, so it is drawn for them and not
// as one of the firm's own screens.
var firstPasswordTmpl = template.Must(template.New("first_password").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Choose a password</title>
<style>
body{margin:0;background:#f7f4ee;color:#1e1a15;font:1rem/1.55 system-ui,-apple-system,"Segoe UI",sans-serif}
header>div,main{max-width:42rem;margin:0 auto;padding:0 1.25rem}header{padding:2.25rem 0 1.75rem;background:#ebe6db;border-bottom:1px solid #d5cfc1}
h1{font:400 2.1rem/1.2 Lora,Georgia,serif;color:#0e0c09;margin:0}header p{margin:.7rem 0 0;font-size:1.08rem;color:#555045}header .firm{margin:0 0 .6rem;font-size:.9rem}
form{margin:1.75rem 0 2.5rem;padding:1.5rem;background:#fff;border:1px solid #d5cfc1;border-radius:.6rem}
label{display:block;margin:0 0 1.1rem;font-weight:500}input{display:block;box-sizing:border-box;width:100%;margin-top:.35rem;padding:.65rem .75rem;font:inherit;border:1px solid #a39a88;border-radius:.4rem}
button{width:100%;padding:.85rem;font:inherit;font-weight:600;color:#fff;background:var(--firm);border:0;border-radius:.5rem;cursor:pointer}
button:hover{filter:brightness(.85)}a{color:var(--firm)}:focus-visible{outline:3px solid var(--firm);outline-offset:2px}
.hint{margin:-.6rem 0 1.1rem;color:#555045;font-size:.9rem}.problem{margin:1.75rem 0 0;padding:.85rem 1.1rem;background:#fdf3e7;border:1px solid #d9a566;border-radius:.5rem;color:#5b3a10}
</style></head><body style="{{.Look}}">
<header><div>{{with .Firm}}<p class="firm">{{.}}</p>{{end}}<h1>Choose a password</h1>
<p>You're booked. This password opens your client portal, where you can answer a few questions, add documents, and write to us.</p></div></header>
<main>{{with .Problem}}<p class="problem" role="alert">{{.}} If this keeps happening, sign in with the temporary password we emailed you, at <a href="/login">our sign-in page</a>.</p>{{end}}
{{with .SignedIn}}<p class="problem">This browser is signed in as {{.}}. If you go on, it will be signed in as the new client instead.</p>{{end}}
<form method="post" action="/choose-password"><input type="hidden" name="token" value="{{.Token}}"><input type="hidden" name="next" value="{{.Next}}">{{with .Color}}<input type="hidden" name="color" value="{{.}}">{{end}}
<label>Password<input name="new_password" type="password" required autocomplete="new-password" minlength="12"></label>
<p class="hint">Use at least 12 characters. A few words you'll remember work well.</p>
<label>Password again<input name="confirm_password" type="password" required autocomplete="new-password" minlength="12"></label>
<button type="submit">Save and continue</button></form></main></body></html>`))
