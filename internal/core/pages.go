package core

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/qrcode"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

var pages = template.Must(template.New("core").Funcs(template.FuncMap{
	"label": tabLabel,
	"qr":    qrcode.HTML,
}).Parse(`
{{define "top"}}<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · Togavsu</title>{{if .Notice}}<link rel="stylesheet" href="/ui/static/app.css">
<script src="/ui/static/restore-notice.js" defer></script>{{end}}<link rel="stylesheet" href="/practice/static/practice.css">
<style>nav.tabs{display:flex;flex-wrap:wrap;gap:6px 14px;margin:0 0 16px}nav.tabs a[aria-current]{font-weight:700;text-decoration:none}
td form{display:inline-block;margin:0 6px 4px 0}ul.card{padding-left:2.2em}header.bar form button{margin-left:12px}</style></head>
<body><header class="bar"><a class="brand" href="/">Togavsu</a>{{if .Nav}}<nav><a href="/practice/matters">Matters</a><a href="/practice/contacts">Contacts</a><a href="/admin/settings">Settings</a>
<form method="post" action="/logout" style="display:inline"><input type="hidden" name="csrf" value="{{.CSRF}}"><button type="submit">Sign out</button></form></nav>{{end}}</header>
<main>{{if .Notice}}<div class="restore-notice" id="restore-notice" role="status" aria-live="polite" hidden></div>{{end}}<h1>{{.Title}}</h1>{{if .Error}}<p class="warn" role="alert">{{.Error}}</p>{{end}}{{end}}
{{define "bottom"}}</main></body></html>{{end}}

{{define "setup"}}{{template "top" .}}
<script>
const setupAddress = new URL(window.location.href);
if (setupAddress.searchParams.has('code')) {
  setupAddress.searchParams.delete('code');
  history.replaceState(null, '', setupAddress.pathname + setupAddress.search + setupAddress.hash);
}
</script>
<p>Name the firm and create the first administrator. {{if .MFARequired}}Two-factor is required for administrators; you will set it up next.{{else}}Two-factor is optional; you can skip it after this step.{{end}}</p>
<p>Use a password and backup passphrase of at least 12 characters. Avoid a repeated character, a common guess, or your email.</p>
{{if and .Error .Form.setup_code}}<p role="status">Your setup code is still valid. Correct the error and re-enter your password and backup passphrase to continue.</p>{{end}}
<style>
.setup-form input { max-width: 100%; }
.setup-form button[hidden] { display: none; }
.setup-form button[data-secret-toggle] { margin: 4px 0; }
.setup-form #setup-code-help { overflow-wrap: anywhere; }
</style>
<form class="card setup-form" method="post" action="/setup">
<p><label>Setup code<br><input name="setup_code" value="{{.Form.setup_code}}" required autocomplete="off" autocapitalize="characters" autocorrect="off" spellcheck="false" aria-describedby="setup-code-help"></label></p>
<p id="setup-code-help">Open the setup link printed by the installer, or run <code>docker compose exec core /usr/local/bin/core setup-link</code> on the install computer to get it again.</p>
<p><label>Firm name<br><input name="firm_name" required value="{{.Form.firm_name}}"></label></p>
<p><label>Time zone<br><input name="time_zone" required value="{{or .Form.time_zone "America/Chicago"}}"></label></p>
<p><label>Your name<br><input name="admin_name" required value="{{.Form.admin_name}}"></label></p>
<p><label>Email<br><input name="admin_email" type="email" required value="{{.Form.admin_email}}"></label></p>
<p><label>Password<br><input id="setup-password" name="password" type="password" required autocomplete="new-password" minlength="12"></label> <button type="button" hidden data-secret-toggle="setup-password" data-secret-name="password" aria-controls="setup-password">Show password</button></p>
<p><label>Backup passphrase<br><input id="setup-backup-passphrase" name="backup_passphrase" type="password" required autocomplete="new-password" minlength="12"></label> <button type="button" hidden data-secret-toggle="setup-backup-passphrase" data-secret-name="backup passphrase" aria-controls="setup-backup-passphrase">Show backup passphrase</button></p>
<p><button type="submit">Continue</button></p></form>
<script>
// The code leaves the address bar as soon as the page opens, so a reload, Back, or a phone
// that dropped the tab while someone looked elsewhere would leave the box empty. This tab
// keeps it until setup finishes or the server refuses it.
try {
  const code = document.querySelector('input[name="setup_code"]');
  {{if .Form.code_refused}}sessionStorage.removeItem('togavsu-setup-code');
  {{else}}code.value ||= sessionStorage.getItem('togavsu-setup-code') || '';
  {{end}}const keep = () => sessionStorage.setItem('togavsu-setup-code', code.value);
  if (code.value) keep();
  code.addEventListener('input', keep);
} catch { /* A browser that blocks storage still has the box. */ }
for (const toggle of document.querySelectorAll('[data-secret-toggle]')) {
  const field = document.getElementById(toggle.dataset.secretToggle);
  toggle.hidden = false;
  toggle.addEventListener('click', () => {
    const show = field.type === 'password';
    field.type = show ? 'text' : 'password';
    toggle.textContent = (show ? 'Hide ' : 'Show ') + toggle.dataset.secretName;
  });
}
</script>
{{template "bottom" .}}{{end}}

{{define "enroll"}}{{template "top" .}}
<script>try { sessionStorage.removeItem('togavsu-setup-code'); } catch { /* nothing was kept */ }</script>
<p>Scan this code with your authenticator app, then enter the six-digit code it shows.{{if .Enroll.Optional}} Two-factor is optional; you can skip it and sign in with your password.{{else}} Two-factor is required for this account.{{end}}</p>
<div class="card qr">{{qr .Enroll.OTPAuthURI}}
<p>Can't scan it? Enter this key in the app instead: <code>{{.Enroll.Secret}}</code></p></div>
<form class="card" method="post" action="/setup/confirm"><input type="hidden" name="enrollment_token" value="{{.Enroll.EnrollmentToken}}">
<p><label>Code<br><input name="code" inputmode="numeric" autocomplete="one-time-code" required></label></p>
<p><button type="submit">Turn on two-factor</button></p></form>
{{if .Enroll.Optional}}<p><a href="/login">Skip two-factor and sign in</a></p>{{end}}
{{template "bottom" .}}{{end}}

{{define "recovery"}}{{template "top" .}}
<p>Two-factor is on. Save these recovery codes now; each works once and they are not shown again.</p>
<ul class="card">{{range .Codes}}<li><code>{{.}}</code></li>{{end}}</ul>
<p><a href="/">Continue</a></p>
{{template "bottom" .}}{{end}}

{{define "login"}}{{template "top" .}}{{if .Demo}}
<p class="card">{{.DemoPrompt}}</p>{{end}}
<form class="card" method="post" action="/login">
<p><label>{{if .Demo}}Username{{else}}Email{{end}}<br><input name="email" type="{{if .Demo}}text{{else}}email{{end}}" required value="{{.Form.email}}" autocomplete="username"></label></p>
<p><label>{{if .PasswordOptional}}Password (optional on this install){{else}}Password{{end}}<br><input name="password" type="password"{{if not .PasswordOptional}} required{{end}} autocomplete="current-password"></label></p>
<p><button type="submit">Sign in</button></p></form>
<p><a href="/recover">Forgot your password?</a></p>{{if .Demo}}
<div class="card" aria-label="Demo roles"><p>{{.DemoRolesPrompt}}</p>{{range .DemoRoles}}<form method="post" action="/demo/sign-in/{{.}}" style="display:inline"><button type="submit">{{.}}</button></form>{{end}}</div>{{end}}
{{template "bottom" .}}{{end}}

{{define "recover"}}{{template "top" .}}
<p>Enter the email for your account. If that email has an account, reset instructions were sent when mail is available. If you do not receive a message, ask an administrator.</p>
{{if .Form.sent}}<p role="status">If that email has an account, reset instructions were sent when mail is available. If you do not receive a message, ask an administrator.</p>{{end}}
<form class="card" method="post" action="/recover">
<p><label>Email<br><input name="email" type="email" required value="{{.Form.email}}" autocomplete="username"></label></p>
<p><button type="submit">Send reset instructions</button></p></form>
<p><a href="/recover/confirm">I have a reset token</a> · <a href="/login">Back to sign in</a></p>
{{template "bottom" .}}{{end}}

{{define "recover_confirm"}}{{template "top" .}}
<p>Enter the reset token from your email and choose a new password of at least 12 characters.</p>
<form class="card" method="post" action="/recover/confirm">
<p><label>Reset token<br><input name="token" required value="{{.Form.token}}" autocomplete="one-time-code"></label></p>
<p><label>New password<br><input name="new_password" type="password" required autocomplete="new-password" minlength="12"></label></p>
<p><button type="submit">Set new password</button></p></form>
<p><a href="/login">Back to sign in</a></p>
{{template "bottom" .}}{{end}}

{{define "totp"}}{{template "top" .}}
<form class="card" method="post" action="/login/totp"><input type="hidden" name="totp_token" value="{{.Token}}">
<p><label>Authenticator code<br><input name="code" inputmode="numeric" autocomplete="one-time-code" required></label></p>
<p><label><input type="checkbox" name="recovery" value="1"> This is a recovery code</label></p>
<p><button type="submit">Verify</button></p></form>
{{template "bottom" .}}{{end}}

{{define "portal_security"}}{{template "top" .}}
{{if .MustChangePassword}}<p>Change your password before continuing. This temporary password cannot open the rest of the portal.</p>
{{else}}<p>Change the password you use to sign in to the client portal. Two-factor is optional.</p>{{end}}
<form class="card" method="post" action="/portal/security"><input type="hidden" name="csrf" value="{{.CSRF}}">
<p><label>Current password<br><input name="current_password" type="password" required autocomplete="current-password"></label></p>
<p><label>New password<br><input name="new_password" type="password" required autocomplete="new-password" minlength="12"></label></p>
<p><label>Confirm new password<br><input name="confirm_password" type="password" required autocomplete="new-password" minlength="12"></label></p>
<p><button type="submit">Change password</button>{{if not .MustChangePassword}} <a href="/portal">Back to portal</a>{{end}}</p></form>
{{if .Codes}}<section class="card" id="recovery-codes"><h2>Your new recovery codes</h2>
<p>Save these somewhere safe; they are shown only once.</p>
<ul>{{range .Codes}}<li><code>{{.}}</code></li>{{end}}</ul></section>{{end}}
{{if not .MustChangePassword}}{{if .Enroll.EnrollmentToken}}<section class="card" id="totp-reset"><h2>Finish setting up two-factor</h2>
<p>Scan this code with your authenticator app, then enter the 6-digit code it shows.</p>
<div class="qr">{{qr .Enroll.OTPAuthURI}}</div>
<p>Can't scan it? Enter this key instead: <code>{{.Enroll.Secret}}</code></p>
<form method="post" action="/portal/security/totp/confirm"><input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="enrollment_token" value="{{.Enroll.EnrollmentToken}}">
<input type="hidden" name="otpauth_uri" value="{{.Enroll.OTPAuthURI}}">
<input type="hidden" name="secret" value="{{.Enroll.Secret}}">
<p><label>Code from the authenticator<br><input name="code" inputmode="numeric" autocomplete="one-time-code" required maxlength="6"></label></p>
<p><button type="submit">Confirm</button></p></form></section>
{{else}}<section class="card" id="two-factor"><h2>Two-factor</h2>
{{if eq .Form.totp_on "1"}}<p>Two-factor is on. Set it up again to move it to a new authenticator.</p>{{else}}<p>Two-factor is optional. Turn it on to require an authenticator code at sign-in.</p>{{end}}
<form method="post" action="/portal/security/totp"><input type="hidden" name="csrf" value="{{.CSRF}}">
<p><label>Password<br><input name="password" type="password" required autocomplete="current-password"></label></p>
<p><button type="submit">{{if eq .Form.totp_on "1"}}Replace authenticator{{else}}Set up two-factor{{end}}</button></p></form></section>{{end}}{{end}}
<form class="card" method="post" action="/portal/sign-out"><input type="hidden" name="csrf" value="{{.CSRF}}">
<p><button type="submit">Sign out</button></p></form>
{{template "bottom" .}}{{end}}
{{define "change_password"}}{{template "top" .}}
<p>An admin gave you a temporary password. Choose your own to go on.</p>
<form class="card" method="post" action="/change-password"><input type="hidden" name="csrf" value="{{.CSRF}}">
<p><label>Temporary password<br><input name="current_password" type="password" required autocomplete="current-password"></label></p>
<p><label>New password (at least 12 characters)<br><input name="new_password" type="password" required autocomplete="new-password" minlength="12"></label></p>
<p><label>New password again<br><input name="confirm_password" type="password" required autocomplete="new-password" minlength="12"></label></p>
<p><button type="submit">Change password</button> <a href="/logout">Sign out</a></p></form>
{{template "bottom" .}}{{end}}
{{define "logout"}}{{template "top" .}}
<form class="card" method="post" action="/logout"><input type="hidden" name="csrf" value="{{.CSRF}}">
<p>Sign out of Togavsu on this browser?</p><p><button type="submit">Sign out</button> <a href="/">Cancel</a></p></form>
{{template "bottom" .}}{{end}}

{{define "settings"}}{{template "top" .}}
<nav class="tabs" aria-label="Settings tabs">{{range .Tabs}}<a href="/admin/settings?tab={{.}}" {{if eq . $.Tab}}aria-current="page"{{end}}>{{label .}}</a>{{end}}</nav>
<table><thead><tr><th>Name</th><th>Value</th><th>Default</th><th></th></tr></thead><tbody>
{{range .Settings}}<tr><td>{{.Label}}<br><span class="muted">{{.Help}}</span><details><summary>Advanced</summary><small class="muted">{{.Key}}</small></details></td>
<td>{{if .Secret}}<span class="muted">{{if .SecretSet}}configured{{else}}not set{{end}}</span>{{else}}{{.ValuePlain}}{{end}}{{if and (not .Secret) (ne .Value .Default)}} <span class="badge">changed</span>{{end}}</td>
<td>{{if not .Secret}}{{.DefaultPlain}}{{end}}</td>
<td>{{if .Locked}}<span class="muted">{{if $.Demo}}Locked in the public demo{{else}}locked{{end}}</span>{{else}}
<form method="post" action="/admin/settings/{{.Key}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="tab" value="{{$.Tab}}">
<input name="value" aria-label="New value for {{.Label}}" {{if not .Secret}}value="{{.Value}}"{{end}} {{if .Secret}}type="password"{{end}}> <button type="submit">Save</button></form>
{{if and (not .Secret) (ne .Value .Default)}}<form method="post" action="/admin/settings/{{.Key}}/reset"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="tab" value="{{$.Tab}}"><button type="submit">Reset to default</button></form>{{end}}{{end}}</td></tr>
{{end}}</tbody></table>
{{template "bottom" .}}{{end}}
`))

// tabLabel turns a settings tab key such as "agents_api" into "Agents API".
func tabLabel(tab string) string {
	words := strings.Fields(strings.ReplaceAll(tab, "_", " "))
	for i, w := range words {
		if w == "ai" || w == "api" {
			words[i] = strings.ToUpper(w)
		}
	}
	if len(words) > 0 {
		r, size := utf8.DecodeRuneInString(words[0])
		words[0] = string(unicode.ToUpper(r)) + words[0][size:]
	}
	return strings.Join(words, " ")
}

type view struct {
	Title              string
	Error              string
	Nav                bool
	CSRF               string
	Form               map[string]string
	Enroll             identity.Enrollment
	Codes              []string
	Token              string
	Tabs               []string
	Tab                string
	Settings           []coreSettingRow
	Demo               bool
	DemoRoles          []string
	DemoPrompt         string
	DemoRolesPrompt    string
	PasswordOptional   bool
	MFARequired        bool
	MustChangePassword bool
	// Notice shows the restore notice on a signed-in page outside the shell.
	Notice bool
}

func render(w http.ResponseWriter, code int, name string, v view) {
	v.Demo = demo.Enabled
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if err := pages.ExecuteTemplate(w, name, v); err != nil {
		_, _ = w.Write([]byte("render error"))
	}
}

func message(err error) string {
	if api, ok := err.(*domain.APIError); ok {
		return api.Message
	}
	return "Togavsu hit an unexpected error. Try again in a minute."
}

func csrfOf(r *http.Request) string {
	if c, err := r.Cookie(practice.CSRFCookie); err == nil {
		return c.Value
	}
	return ""
}

// afterSignInPath is where a signed-in user lands: Home (/home) for the firm's people,
// /portal for client-only users (CORE-10), or the page that changes a temporary
// password when they still have one (CORE-14).
func afterSignInPath(p domain.Principal) string {
	if modules.ClientOnly(p) {
		if p.MustChangePassword {
			return "/portal/security"
		}
		return "/portal"
	}
	if p.MustChangePassword {
		return changePasswordPath
	}
	return "/home"
}

func (a *App) home(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, afterSignInPath(p), http.StatusSeeOther)
}

func (a *App) setupPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if ok, _ := a.Ready(r.Context()); ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	render(w, http.StatusOK, "setup", a.setupView(r, "", map[string]string{"setup_code": r.URL.Query().Get("code")}))
}

func (a *App) setupView(r *http.Request, errText string, form map[string]string) view {
	v := view{Title: "Set up Togavsu", Error: errText, Form: form}
	if a.Settings != nil {
		if on, err := a.Settings.Get(r.Context(), "security.totp_required.admin"); err == nil {
			v.MFARequired = on == "true"
		}
	}
	return v
}

func (a *App) setupPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	in := setupBody{SetupCode: r.PostFormValue("setup_code"), FirmName: r.FormValue("firm_name"), TimeZone: r.FormValue("time_zone"), AdminName: r.FormValue("admin_name"),
		AdminEmail: r.FormValue("admin_email"), Password: r.FormValue("password"), BackupPassphrase: r.FormValue("backup_passphrase")}
	e, err := a.setupWithCode(r, in)
	if err != nil {
		form := map[string]string{"firm_name": in.FirmName, "time_zone": in.TimeZone, "admin_name": in.AdminName, "admin_email": in.AdminEmail}
		errText := message(err)
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == domain.CodeValidation {
			form["setup_code"] = in.SetupCode
			errText = api.Message
		}
		if errors.Is(err, errSetupCodeInvalid) {
			form["code_refused"] = "true"
		}
		render(w, status(err), "setup", a.setupView(r, errText, form))
		return
	}
	render(w, http.StatusOK, "enroll", view{Title: "Turn on two-factor sign-in", Enroll: e})
}

func (a *App) confirmPost(w http.ResponseWriter, r *http.Request) {
	token := r.FormValue("enrollment_token")
	res, err := a.Identity.ConfirmEnrollment(r.Context(), token, r.FormValue("code"))
	if err != nil {
		e, serr := a.Identity.StartEnrollment(r.Context(), token)
		if serr != nil {
			a.renderLogin(w, r, status(err), message(err), map[string]string{})
			return
		}
		render(w, status(err), "enroll", view{Title: "Turn on two-factor sign-in", Error: message(err), Enroll: e})
		return
	}
	signIn(w, r, res)
	render(w, http.StatusOK, "recovery", view{Title: "Recovery codes", Codes: res.RecoveryCodes})
}

// The public demo's sign-in page prints its one login (demoLogin for both the
// username and the password, signing in as the sample firm's admin) above the
// form, and offers the other roles as buttons below it. The login lives in code,
// not the database, so every hourly reset keeps it.
const (
	demoLogin             = "Demo"
	demoSignInPrompt      = "Username: Demo. Password: Demo. You'll be the sample firm's admin."
	demoSignInRolesPrompt = "Or look around as another role:"
)

func (a *App) renderLogin(w http.ResponseWriter, r *http.Request, code int, errText string, form map[string]string) {
	if form == nil {
		form = map[string]string{}
	}
	v := view{Title: "Sign in", Error: errText, Form: form, Demo: demo.Enabled, DemoRoles: []string{"Admin", "Attorney", "Staff", "Accountant", "Client"}, DemoPrompt: demoSignInPrompt, DemoRolesPrompt: demoSignInRolesPrompt}
	if on, err := a.Identity.PasswordOptional(r.Context()); err == nil {
		v.PasswordOptional = on
	}
	render(w, code, "login", v)
}

func (a *App) loginPage(w http.ResponseWriter, r *http.Request) {
	a.renderLogin(w, r, http.StatusOK, "", map[string]string{})
}

func (a *App) loginPost(w http.ResponseWriter, r *http.Request) {
	email := r.FormValue("email")
	if demo.Enabled && strings.EqualFold(strings.TrimSpace(email), demoLogin) && strings.EqualFold(r.FormValue("password"), demoLogin) {
		a.demoSignInAs(w, r, domain.RoleAdmin)
		return
	}
	res, err := a.Identity.Login(r.Context(), email, r.FormValue("password"))
	if err != nil {
		a.renderLogin(w, r, status(err), message(err), map[string]string{"email": email})
		return
	}
	a.loginStep(w, r, res)
}

func (a *App) loginStep(w http.ResponseWriter, r *http.Request, res identity.LoginResult) {
	switch {
	case res.SessionToken != "":
		signIn(w, r, res)
		roles, _ := domain.ParseRoles(res.User.Roles)
		http.Redirect(w, r, signingReturn(w, r, afterSignInPath(domain.Principal{
			UserID: res.User.ID, Roles: roles, Source: domain.SourceUI,
			MustChangePassword: res.User.MustChangePassword,
		})), http.StatusSeeOther)
	case res.TOTPToken != "":
		render(w, http.StatusOK, "totp", view{Title: "Two-factor code", Token: res.TOTPToken})
	case res.EnrollmentToken != "":
		e, err := a.Identity.StartEnrollment(r.Context(), res.EnrollmentToken)
		if err != nil {
			a.renderLogin(w, r, status(err), message(err), map[string]string{})
			return
		}
		render(w, http.StatusOK, "enroll", view{Title: "Turn on two-factor sign-in", Enroll: e})
	default:
		a.renderLogin(w, r, http.StatusUnauthorized, "Sign in did not complete.", map[string]string{})
	}
}

func (a *App) totpPost(w http.ResponseWriter, r *http.Request) {
	token, code := r.FormValue("totp_token"), r.FormValue("code")
	verify := a.Identity.VerifyTOTP
	if r.FormValue("recovery") != "" {
		verify = a.Identity.VerifyRecovery
	}
	res, err := verify(r.Context(), token, code)
	if err != nil {
		render(w, status(err), "totp", view{Title: "Two-factor code", Error: message(err), Token: token})
		return
	}
	a.loginStep(w, r, res)
}

const publicResetNotice = "If that email has an account, reset instructions were sent when mail is available. If you do not receive a message, ask an administrator."

func (a *App) recoverPage(w http.ResponseWriter, r *http.Request) {
	render(w, http.StatusOK, "recover", view{Title: "Reset your password", Form: map[string]string{}})
}

func (a *App) recoverPost(w http.ResponseWriter, r *http.Request) {
	email := r.FormValue("email")
	if strings.TrimSpace(email) == "" {
		if err := a.Identity.RequestPasswordReset(r.Context(), email); err != nil {
			render(w, status(err), "recover", view{Title: "Reset your password", Error: message(err), Form: map[string]string{"email": email}})
			return
		}
	}
	a.enqueuePasswordReset(email)
	render(w, http.StatusOK, "recover", view{Title: "Reset your password", Form: map[string]string{"sent": "1"}})
}

func (a *App) recoverConfirmPage(w http.ResponseWriter, r *http.Request) {
	render(w, http.StatusOK, "recover_confirm", view{Title: "Set a new password", Form: map[string]string{}})
}

func (a *App) recoverConfirmPost(w http.ResponseWriter, r *http.Request) {
	token, next := r.FormValue("token"), r.FormValue("new_password")
	if err := a.Identity.ConfirmPasswordReset(r.Context(), token, next); err != nil {
		render(w, status(err), "recover_confirm", view{Title: "Set a new password", Error: message(err), Form: map[string]string{"token": token}})
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) logoutPage(w http.ResponseWriter, r *http.Request) {
	if _, err := a.principal(r); err != nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	render(w, http.StatusOK, "logout", view{Title: "Sign out", CSRF: csrfOf(r), Notice: true})
}

func (a *App) logoutPost(w http.ResponseWriter, r *http.Request) {
	if c, err := a.caller(r); err == nil {
		_ = a.Identity.Logout(r.Context(), c)
	}
	signOut(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) settingsView(r *http.Request, errText string) (view, error) {
	list, err := a.Settings.List(r.Context())
	if err != nil {
		return view{}, err
	}
	seen := map[string]bool{}
	var tabs []string
	for _, e := range list {
		if !seen[e.Tab] {
			seen[e.Tab] = true
			tabs = append(tabs, e.Tab)
		}
	}
	sort.Strings(tabs)
	tab := r.FormValue("tab")
	if !seen[tab] && len(tabs) > 0 {
		tab = tabs[0]
	}
	var rows []coreSettingRow
	for _, e := range list {
		if e.Tab == tab {
			rows = append(rows, coreSettingRow{
				Entry: e, ValuePlain: settings.DisplayPlain(e.Definition, e.Value),
				DefaultPlain: settings.DisplayPlain(e.Definition, e.Default),
			})
		}
	}
	v := view{Title: "Settings", Nav: true, CSRF: csrfOf(r), Error: errText, Tabs: tabs, Tab: tab, Settings: rows, Notice: true}
	if tab == settings.TabSecurity || tab == settings.TabMail {
		if notice := a.adminTabNotice(r.Context(), tab); notice != "" {
			v.Error = strings.TrimSpace(v.Error + " " + notice)
		}
	}
	return v, nil
}

type coreSettingRow struct {
	settings.Entry
	ValuePlain   string
	DefaultPlain string
}

func (a *App) settingsPage(w http.ResponseWriter, r *http.Request) {
	if _, err := a.admin(r); err != nil {
		a.denied(w, r, err)
		return
	}
	v, err := a.settingsView(r, "")
	if err != nil {
		writeErr(w, err)
		return
	}
	render(w, http.StatusOK, "settings", v)
}

func (a *App) denied(w http.ResponseWriter, r *http.Request, err error) {
	if status(err) == http.StatusUnauthorized {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	writeErr(w, err)
}

func (a *App) settingsPost(w http.ResponseWriter, r *http.Request) {
	a.settingsChange(w, r, func(p domain.Principal) error {
		_, err := a.Settings.Set(r.Context(), r.PathValue("setting_key"), strings.TrimSpace(r.FormValue("value")), p)
		return err
	})
}

func (a *App) settingsResetPost(w http.ResponseWriter, r *http.Request) {
	a.settingsChange(w, r, func(p domain.Principal) error {
		_, err := a.Settings.Reset(r.Context(), r.PathValue("setting_key"), p)
		return err
	})
}

func (a *App) settingsChange(w http.ResponseWriter, r *http.Request, change func(domain.Principal) error) {
	p, err := a.admin(r)
	if err != nil {
		a.denied(w, r, err)
		return
	}
	if err := change(p); err != nil {
		key := r.PathValue("setting_key")
		v, verr := a.settingsView(r, settings.UIError(key, err))
		if verr != nil {
			writeErr(w, verr)
			return
		}
		render(w, status(settingErr(err)), "settings", v)
		return
	}
	a.onSettingChanged(r.Context(), r.PathValue("setting_key"))
	http.Redirect(w, r, "/admin/settings?tab="+url.QueryEscape(r.FormValue("tab")), http.StatusSeeOther)
}
