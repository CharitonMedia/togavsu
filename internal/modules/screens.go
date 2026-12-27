package modules

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
)

// A refusal of a module screen (a tab, a matter item, a widget, a quick-create page)
// tells the viewer what to do next: a missing matter context points back to the matters
// list, a permission refusal says whose call it is, and an unavailable module says where
// an administrator can reach it. The API client keeps the problem+json refusal; a browser
// navigation gets the classified page inside the app shell.

// The kinds of screen refusal.
const (
	// screenContext is a page that needs a matter (or another query value) the link
	// did not carry.
	screenContext = "context"
	// screenPermission is a refusal of the viewer's role.
	screenPermission = "permission"
	// screenModule is a module that isn't installed, is disabled or isn't answering.
	screenModule = "module"
	// screenMatter is a matter the viewer can't open.
	screenMatter = "matter"
	// screenNotFound is a tab, item, widget or quick-create entry that doesn't exist.
	screenNotFound = "notfound"
)

// wantsHTMLScreen reports whether r is a browser navigation that should get an HTML
// screen rather than the JSON API answer. A fetch from a module's script (Accept: */*,
// Sec-Fetch-Dest: empty) and the test clients stay on JSON.
func wantsHTMLScreen(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Mode") == "navigate" {
		return true
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// writeScreenRefusal writes err for a refusal of a module screen: the classified HTML
// page inside the app shell for a browser navigation, the problem+json refusal for
// every other client. kind names what was refused; module names the module for the
// screenModule kind. A refusal of a request made for an iframe (a widget's frame) is
// the bare page, so the shell never nests.
func writeScreenRefusal(w http.ResponseWriter, r *http.Request, p domain.Principal, kind, module string, err error) {
	if !wantsHTMLScreen(r) {
		writeErr(w, err)
		return
	}
	status := statusOf(err)
	title, msg, recovery := screenRefusalPage(kind, module, p, status, err)
	pg := frame.Page{Title: title, Area: "module", Status: status, Error: msg, Body: template.HTML(recovery)}
	if r.Header.Get("Sec-Fetch-Dest") == "iframe" {
		frame.Bare(w, pg)
		return
	}
	frame.Write(w, r, pg)
}

// screenErrKind names the classified refusal page an IssueContext refusal draws: a
// matter the viewer can't open, a permission refusal, or "" for the fallback page
// that carries the error's own message.
func screenErrKind(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case domain.CodeNotFound:
			if strings.Contains(strings.ToLower(api.Message), "module") {
				return screenModule
			}
			return screenMatter
		case domain.CodeForbidden, "scope_denied":
			return screenPermission
		}
	}
	return ""
}

// screenRefusalPage is the title, message and recovery body of one classified refusal.
func screenRefusalPage(kind, module string, p domain.Principal, status int, err error) (title, msg, recovery string) {
	dashboard := `<p><a href="/">Go to the dashboard</a></p>`
	switch kind {
	case screenContext:
		return "A matter is missing",
			"This page belongs to a matter. Open the matter, then open this page from there.",
			`<p><a href="/practice/matters">Open a matter</a></p>`
	case screenPermission:
		return "Not available to your role",
			"Your role can't open this page. Ask your administrator if you think you should be able to.",
			dashboard
	case screenModule:
		if status >= http.StatusInternalServerError {
			return "Module unavailable",
				"The " + module + " module is temporarily unavailable. Try again in a moment.",
				`<p><a href="">Try again</a></p> ` + dashboard
		}
		if p.HasRole(domain.RoleAdmin) {
			return "Module unavailable",
				"The " + module + " module isn't installed or is disabled.",
				`<p><a href="/admin?tab=modules">Open module settings</a></p> ` + dashboard
		}
		return "Module unavailable",
			"The " + module + " module isn't installed or is disabled. Ask your administrator to enable it.",
			dashboard
	case screenMatter:
		return "Matter unavailable",
			"This matter doesn't exist, or your role can't read it.",
			`<p><a href="/practice/matters">Open a matter</a></p>`
	case screenNotFound:
		return "Page not found",
			"This page doesn't exist.",
			dashboard
	}
	var api *domain.APIError
	msg = "Togavsu couldn't finish this page. Try again."
	if errors.As(err, &api) && api.Message != "" {
		msg = api.Message
	}
	return "Something went wrong", msg, dashboard
}

// frameErrorPage is the standalone page a failed /m/ proxy request gets inside a module
// frame: the failure is visible and named instead of a masked JSON body or a bare 502.
var frameErrorPage = template.Must(template.New("frameError").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · Togavsu</title>
<style>body{font-family:system-ui,sans-serif;margin:2rem;color:#16233b;line-height:1.5}h1{font-size:1.2rem;margin:0 0 .5rem}p{margin:.5rem 0}a{color:inherit}</style>
</head><body><main>
<h1>{{.Title}}</h1>
<p>{{.Message}}</p>
{{if .Retry}}<p><a href="">Try again</a></p>{{end}}
</main></body></html>
`))

// writeFrameError writes a failed module frame request: the classified standalone page
// for a browser navigation or an iframe load, the problem+json refusal for every other
// client. retry offers a reload, for a failure that may pass.
func writeFrameError(w http.ResponseWriter, r *http.Request, title, msg string, status int, retry bool) {
	if !wantsHTMLScreen(r) {
		body, _ := json.Marshal(map[string]string{"code": "module_unavailable", "message": msg})
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'self'")
	w.WriteHeader(status)
	_ = frameErrorPage.Execute(w, map[string]any{"Title": title, "Message": msg, "Retry": retry})
}
