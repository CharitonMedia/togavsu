package core

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The pages a client meets before the portal: signing in, a forgotten password, and
// choosing a new one. They carry the firm's name and look like the Client Portal module's
// own pages, because they are the first thing a client sees of the firm. Staff use the
// same sign-in page, and one line on it says so.

// frontFirm is what those pages and the account emails say about the firm.
type frontFirm struct {
	Name, Phone, Tel, Email string
}

// firmFront reads frontFirm from the firm profile. A server with no firm name yet says Togavsu.
func (a *App) firmFront(ctx context.Context) frontFirm {
	get := func(key string) string {
		if a == nil || a.Settings == nil {
			return ""
		}
		v, _ := a.Settings.Get(ctx, key)
		return strings.TrimSpace(v)
	}
	return firmFrontFrom(get)
}

func firmFrontFrom(get func(string) string) frontFirm {
	f := frontFirm{Name: get("firm.name"), Tel: get("firm.phone"), Email: clientHelpEmail(get)}
	if f.Name == "" {
		f.Name = "Togavsu"
	}
	f.Phone = practice.PhoneDisplay(f.Tel)
	return f
}

// helpLine is the last line of an account email: how to reach the firm, when it says.
func (f frontFirm) helpLine() string {
	var ways []string
	if f.Phone != "" {
		ways = append(ways, "call "+f.Phone)
	}
	if f.Email != "" {
		ways = append(ways, "email "+f.Email)
	}
	if len(ways) == 0 {
		return ""
	}
	return "If you need help, " + strings.Join(ways, " or ") + ".\n\n"
}

// front draws one of frontPages.
func (a *App) front(w http.ResponseWriter, r *http.Request, code int, name string, v view) {
	v.Firm = a.firmFront(r.Context())
	v.Error = sentence(v.Error)
	// The reset page's address holds its one-use token.
	w.Header().Set("Referrer-Policy", "no-referrer")
	render(w, code, name, v)
}

// inWords is a short duration as an email says it, such as 15 minutes or 1 hour.
func inWords(d time.Duration) string {
	n, unit := int(d.Round(time.Minute)/time.Minute), "minute"
	if n >= 60 && n%60 == 0 {
		n, unit = n/60, "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return strconv.Itoa(n) + " " + unit
}

// siteURL is an absolute address on the firm's own site, or "" when the server has no
// domain set.
func siteURL(domain, path string, q url.Values) string {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return ""
	}
	u := url.URL{Scheme: "https", Host: domain, Path: path, RawQuery: q.Encode()}
	return u.String()
}

// Styles are files, not in the page: after a refused entry restore-notice.js writes the
// answer into the old page, whose policy takes no inline styles.
const frontPages = `
{{define "front-top"}}<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · {{.Firm.Name}}</title>
<link rel="stylesheet" href="/ui/appearance.css">{{if .Notice}}<link rel="stylesheet" href="/ui/static/app.css">
<script src="/ui/static/restore-notice.js" defer></script>{{end}}
<link rel="stylesheet" href="/ui/static/front.css"></head><body class="front"><div class="sheet"><header class="firm">{{.Firm.Name}}</header>
<main>{{if .Notice}}<div class="restore-notice" id="restore-notice" role="status" aria-live="polite" hidden></div>{{end}}{{end}}
{{define "front-problem"}}{{with .Error}}<p class="problem" role="alert">{{.}}{{with $.Hint}} {{.}}{{end}}</p>{{end}}{{end}}
{{define "front-bottom"}}</main></div></body></html>{{end}}
{{define "front-help"}}{{if or .Firm.Tel .Firm.Email}}<p class="foot">Need help? {{if .Firm.Tel}}Call <a href="tel:{{.Firm.Tel}}">{{.Firm.Phone}}</a>{{end}}{{if and .Firm.Tel .Firm.Email}} or email{{else if .Firm.Email}}Email{{end}}{{if .Firm.Email}} <a href="mailto:{{.Firm.Email}}">{{.Firm.Email}}</a>{{end}}.</p>{{end}}{{end}}
{{define "front-new"}}<label>New password<input name="new_password" type="password" required autocomplete="new-password" minlength="12"></label>
<p class="hint">Use at least 12 characters. A few words you'll remember work well.</p>
<label>New password again<input name="confirm_password" type="password" required autocomplete="new-password" minlength="12"></label>{{end}}

{{define "login"}}{{template "front-top" .}}
<h1>Sign in to your client portal</h1>
<p>See your documents, messages and invoices.</p>{{if .Demo}}
<p class="done">{{.DemoPrompt}}</p>{{end}}{{with .Done}}<p class="done" role="status">{{.}}</p>{{end}}{{template "front-problem" .}}
<form method="post" action="/login">
<label>{{if .Demo}}Username{{else}}Email{{end}}<input name="email" type="{{if .Demo}}text{{else}}email{{end}}" required value="{{.Form.email}}" autocomplete="username"></label>
<label>{{if .PasswordOptional}}Password (optional on this install){{else}}Password{{end}}<input name="password" type="password"{{if not .PasswordOptional}} required{{end}} autocomplete="current-password"></label>
<button type="submit">Sign in</button></form>
<p class="foot"><a href="/recover">Forgot your password?</a></p>{{if .Demo}}
<div class="card demo" aria-label="Demo roles"><p>{{.DemoRolesPrompt}}</p>{{range .DemoRoles}}<form method="post" action="/demo/sign-in/{{.}}"><button type="submit">{{.}}</button></form>{{end}}</div>{{end}}
{{template "front-help" .}}</main></div><p class="staff">Work at the firm? Sign in here too.</p></body></html>{{end}}

{{define "totp"}}{{template "front-top" .}}
<h1>Enter your code</h1><p>Open your authenticator app and type the code it shows.</p>{{template "front-problem" .}}
<form method="post" action="/login/totp"><input type="hidden" name="totp_token" value="{{.Token}}">
<label>Code<input name="code" inputmode="numeric" autocomplete="one-time-code" required></label>
<label><input type="checkbox" name="recovery" value="1">This is a recovery code</label>
<button type="submit">Continue</button></form>
{{template "front-bottom" .}}{{end}}

{{define "recover"}}{{template "front-top" .}}
<h1>Reset your password</h1>
{{if .Form.sent}}<p class="done" role="status">{{.Done}}</p>{{else}}<p>Type your email address and we'll send you a link to choose a new password.</p>{{template "front-problem" .}}
<form method="post" action="/recover">
<label>Email<input name="email" type="email" required value="{{.Form.email}}" autocomplete="username"></label>
<button type="submit">Send reset link</button></form>{{end}}
<p class="foot"><a href="/login">Back to sign in</a></p>{{template "front-help" .}}
{{template "front-bottom" .}}{{end}}

{{define "recover_confirm"}}{{template "front-top" .}}
<h1>Choose a new password</h1>{{template "front-problem" .}}
{{if .Form.stale}}<p class="foot"><a href="/recover">Send me a new link</a></p>{{else}}
<form method="post" action="/recover/confirm">
{{if .Form.token}}<input type="hidden" name="token" value="{{.Form.token}}">{{else}}<label>Reset code from the email<input name="token" required autocomplete="one-time-code"></label>{{end}}
{{template "front-new" .}}
<button type="submit">Save new password</button></form>{{end}}
<p class="foot"><a href="/login">Back to sign in</a></p>{{template "front-help" .}}
{{template "front-bottom" .}}{{end}}

{{define "portal_security"}}{{template "front-top" .}}
{{if .MustChangePassword}}<h1>Choose your own password</h1><p>You signed in with a temporary password. Choose your own to open your client portal.</p>
{{else}}<h1>Change your password</h1><p>This is the password you use to sign in to your client portal.</p>{{end}}{{template "front-problem" .}}
<form method="post" action="/portal/security"><input type="hidden" name="csrf" value="{{.CSRF}}">
<label>{{if .MustChangePassword}}Temporary password{{else}}Current password{{end}}<input name="current_password" type="password" required autocomplete="current-password"></label>
{{template "front-new" .}}
<button type="submit">{{if .MustChangePassword}}Save and continue{{else}}Change password{{end}}</button></form>
{{if not .MustChangePassword}}<p class="foot"><a href="/portal">Back to portal</a></p>{{end}}
{{if .Codes}}<section class="card" id="recovery-codes"><h2>Your new recovery codes</h2>
<p>Save these somewhere safe. They are shown only once.</p>
<ul>{{range .Codes}}<li><code>{{.}}</code></li>{{end}}</ul></section>{{end}}
{{if not .MustChangePassword}}{{if .Enroll.EnrollmentToken}}<section class="card" id="totp-reset"><h2>Finish setting up two-factor</h2>
<p>Scan this code with your authenticator app, then enter the 6-digit code it shows.</p>
<div class="qr">{{qr .Enroll.OTPAuthURI}}</div>
<p>Can't scan it? Enter this key instead: <code>{{.Enroll.Secret}}</code></p>
<form method="post" action="/portal/security/totp/confirm"><input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="enrollment_token" value="{{.Enroll.EnrollmentToken}}">
<input type="hidden" name="otpauth_uri" value="{{.Enroll.OTPAuthURI}}">
<input type="hidden" name="secret" value="{{.Enroll.Secret}}">
<label>Code from the authenticator<input name="code" inputmode="numeric" autocomplete="one-time-code" required maxlength="6"></label>
<button type="submit">Confirm</button></form></section>
{{else}}<section class="card" id="two-factor"><h2>Two-factor</h2>
{{if eq .Form.totp_on "1"}}<p>Two-factor is on. Set it up again to move it to a new authenticator.</p>{{else}}<p>Two-factor is optional. Turn it on to require an authenticator code at sign-in.</p>{{end}}
<form method="post" action="/portal/security/totp"><input type="hidden" name="csrf" value="{{.CSRF}}">
<label>Password<input name="password" type="password" required autocomplete="current-password"></label>
<button type="submit">{{if eq .Form.totp_on "1"}}Replace authenticator{{else}}Set up two-factor{{end}}</button></form></section>{{end}}{{end}}
<form method="post" action="/portal/sign-out"><input type="hidden" name="csrf" value="{{.CSRF}}"><button class="quiet" type="submit">Sign out</button></form>{{template "front-help" .}}
{{template "front-bottom" .}}{{end}}

{{define "change_password"}}{{template "front-top" .}}
<h1>Choose your own password</h1><p>An admin gave you a temporary password. Choose your own to go on.</p>{{template "front-problem" .}}
<form method="post" action="/change-password"><input type="hidden" name="csrf" value="{{.CSRF}}">
<label>Temporary password<input name="current_password" type="password" required autocomplete="current-password"></label>
{{template "front-new" .}}
<button type="submit">Save and continue</button></form>
<p class="foot"><a href="/logout">Sign out</a></p>
{{template "front-bottom" .}}{{end}}

{{define "logout"}}{{template "front-top" .}}
<h1>Sign out on this browser?</h1>
<form method="post" action="/logout"><input type="hidden" name="csrf" value="{{.CSRF}}"><button type="submit">Sign out</button></form>
<p class="foot"><a href="/">Cancel</a></p>
{{template "front-bottom" .}}{{end}}
`
