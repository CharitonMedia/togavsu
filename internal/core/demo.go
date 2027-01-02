package core

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/smtpsend"
)

func (a *App) demoSignIn(w http.ResponseWriter, r *http.Request) {
	a.demoSignInAs(w, r, domain.Role(strings.ToLower(r.PathValue("role"))))
}

// demoSignInAs signs the visitor in to the sample firm's account for role. The
// role buttons and the printed Demo/Demo login both come here.
func (a *App) demoSignInAs(w http.ResponseWriter, r *http.Request, role domain.Role) {
	if !demoSameOrigin(r) {
		a.renderLogin(w, r, http.StatusForbidden, demo.Locked+": sign in from this site's own sign-in page", nil)
		return
	}
	res, err := a.Identity.DemoSignIn(r.Context(), role)
	if err != nil {
		a.renderLogin(w, r, status(err), message(err), nil)
		return
	}
	if role == domain.RoleAccountant {
		signIn(w, r, res)
		http.Redirect(w, r, "/billing/invoices", http.StatusSeeOther)
		return
	}
	a.loginStep(w, r, res)
}

// demoSameOrigin refuses a role button posted from another site, so a page
// elsewhere can't sign a visitor into a sample account behind their back. A
// browser sends Sec-Fetch-Site or Origin on a form post; a request with
// neither (curl, a test) is not a cross-site browser post. The sign-in page says
// no-referrer, so a browser posts its own form with "Origin: null"; that passes
// only when Sec-Fetch-Site, which a page can't set, says the post is same-origin.
func demoSameOrigin(r *http.Request) bool {
	site, origin := r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Origin")
	if site != "" && site != "same-origin" && site != "none" {
		return false
	}
	if origin != "" && (origin != "null" || site != "same-origin") {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

// These routes can invoke remote services, execute module code, change storage
// paths, or change the security policy. MCP re-enters Handler and gets this gate.
// demoModuleRoute is the part of the module and marketplace surface a demo build opens.
// The modules it runs (demo.RunsModule) get their frame and public pages and the
// runtime routes they call back to the core with their own token: context tokens,
// their settings and secrets, published views and module-to-module contracts. Each
// handler still holds the caller to its scopes; secrets and contracts take module-only
// scopes a visitor's session never has. A visitor may read the module list and browse
// the demo marketplace. The Modules tab's install, permission, enable, disable and
// remove forms reach the module service, which refuses them for every module but the
// one a visitor may install (demo.VisitorInstallable). Nothing here installs from a
// file, updates, changes settings, switches a domain or touches signing keys.
func demoModuleRoute(method, path string) bool {
	for _, prefix := range []string{"/m/", "/p/"} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			id, _, sub := strings.Cut(rest, "/")
			return demo.RunsModule(id) && (sub || prefix == "/p/")
		}
	}
	if action, ok := strings.CutPrefix(path, "/admin/modules/"); ok {
		switch action {
		case "install-listing", "permissions", "enable", "disable", "uninstall", "setup", "start":
			return method == http.MethodPost
		}
		// A module's own page and the page that asks for the yes.
		return method == http.MethodGet && action != "" && !strings.Contains(action, "/")
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/marketplace/listings"); ok {
		id, one := strings.CutPrefix(rest, "/")
		return method == http.MethodGet && (rest == "" || (one && !strings.Contains(id, "/")))
	}
	if path == "/api/v1/modules" {
		return method == http.MethodGet
	}
	rest, ok := strings.CutPrefix(path, "/api/v1/modules/")
	if !ok {
		return false
	}
	id, sub, nested := strings.Cut(rest, "/")
	if id == "contracts" {
		// Contract calls between the demo's own modules; contracts:call and
		// contracts:provide are module-only scopes.
		return nested && sub != ""
	}
	if !nested {
		// One module's record, or the contract links and banners lists: reads only.
		return method == http.MethodGet && id != ""
	}
	if view, ok := strings.CutPrefix(sub, "views/"); ok {
		// A published view read; the module handler holds it to the caller's grants.
		return method == http.MethodGet && id != "" && view != "" && !strings.Contains(view, "/")
	}
	if !demo.RunsModule(id) {
		return false
	}
	switch {
	case method == http.MethodPost && (sub == "context-tokens" || sub == "context-tokens/verify"):
		return true
	case method == http.MethodGet && sub == "settings":
		return true
	case strings.HasPrefix(sub, "secrets/"):
		// module_secrets:write is a module-only scope, and a module reads only its own.
		return true
	case strings.HasPrefix(sub, "layout-pages/"):
		// A demo module's screen layout for the viewer; a module reaches only its own pages.
		return true
	}
	return false
}

func demoUnavailable(method, path string) bool {
	if demoModuleRoute(method, path) {
		return false
	}
	if path == fileBytesPath || path == ModuleQuiescePath {
		return true
	}
	for _, prefix := range []string{
		"/api/v1/ai", "/api/v1/modules", "/api/v1/marketplace", "/api/v1/updates", "/api/v1/backups", "/api/v1/backup-", "/api/v1/restores", "/api/v1/webhook", "/api/v1/trusted-signing-keys", "/api/v1/domain-handlers", "/hooks/", "/api/v1/storage-backends", "/api/v1/storage-moves", "/api/v1/payments/processor-", "/api/v1/domains", "/m/", "/p/", "/admin/modules", "/admin/marketplace", "/admin/updates", "/admin/backups", "/admin/ai", "/admin/storage", "/files/admin/storage", "/api/v1/setup", "/setup",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

const demoWarning = "Public demo. Everything here is made up, and it resets at the top of every hour. Don't enter real information."

// demoBannerPath serves the banner's stylesheet from the core itself, because
// staff pages send style-src 'self' and a browser would drop an inline <style>.
const demoBannerPath = "/demo/banner.css"

const demoBannerCSS = `html{scroll-padding-top:7rem}body{padding-top:7rem!important}#public-demo-banner{position:fixed!important;display:block!important;visibility:visible!important;opacity:1!important;top:0;left:0;right:0;z-index:2147483647;background:#fff3cd;color:#332701;border-bottom:2px solid #806000;padding:12px;font:16px/1.4 sans-serif;text-align:center;box-sizing:border-box}`

func demoBanner(now time.Time, zone string) []byte {
	loc, err := domain.LoadZone(zone)
	if err != nil {
		loc = time.UTC
	}
	next := now.UTC().Truncate(time.Hour).Add(time.Hour).In(loc)
	return []byte(`<link rel="stylesheet" href="` + demoBannerPath + `"><aside id="public-demo-banner" role="note">` + html.EscapeString(demoWarning) + ` <strong>Next reset: ` + html.EscapeString(next.Format("Jan 2, 3:04 PM MST")+" ("+loc.String()+")") + `</strong></aside>`)
}

// Only HTML is buffered; downloads, API responses and editor WASM stream normally.
// Inserting after the body tag also covers the independently rendered editor shell,
// client portal, error pages and standalone fragments, without changing their templates.
type demoHTMLWriter struct {
	api     bool
	browser bool
	escape  bool
	partial bool // htmx swap: a fragment gets no banner of its own
	http.ResponseWriter
	body    bytes.Buffer
	code    int
	html    bool
	started bool
}

func (w *demoHTMLWriter) WriteHeader(code int) {
	if w.started {
		return
	}
	w.started = true
	w.code = code
	w.html = strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") && !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment")
	if w.api || strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		w.html = false
	}
	if !w.api && !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") && w.browser && code >= http.StatusBadRequest && !w.html {
		w.html, w.escape = true, true
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	if !w.html {
		w.ResponseWriter.WriteHeader(code)
	}
}
func (w *demoHTMLWriter) Write(p []byte) (int, error) {
	if !w.started {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.html {
		if w.escape {
			_, err := w.body.WriteString(html.EscapeString(string(p)))
			return len(p), err
		}
		return w.body.Write(p)
	}
	return w.ResponseWriter.Write(p)
}
func (w *demoHTMLWriter) finish(banner []byte) {
	if !w.html {
		return
	}
	raw := w.body.Bytes()
	lower := bytes.ToLower(raw)
	var pos int
	var whole bool
	if start := bytes.Index(lower, []byte("<body")); start != -1 {
		if end := bytes.IndexByte(raw[start:], '>'); end != -1 {
			pos, whole = start+end+1, true
		}
	}
	if w.partial && !whole {
		banner = nil
	}
	w.Header().Del("Content-Length")
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(w.code)
	_, _ = w.ResponseWriter.Write(raw[:pos])
	_, _ = w.ResponseWriter.Write(banner)
	_, _ = w.ResponseWriter.Write(raw[pos:])
}

func (a *App) demoSurface(next http.Handler) http.Handler {
	if !demo.Enabled {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == demoBannerPath {
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write([]byte(demoBannerCSS))
			return
		}
		// A module's frame pages sit inside a core page that already carries the
		// banner, so a frame load from the demo's own pages passes through as the module
		// wrote it. The same page opened on its own, or framed by another site, gets the
		// banner like every other page.
		if strings.HasPrefix(r.URL.Path, "/m/") && demoModuleRoute(r.Method, r.URL.Path) && r.Header.Get("Sec-Fetch-Site") == "same-origin" {
			if dest := r.Header.Get("Sec-Fetch-Dest"); dest == "iframe" || dest == "frame" {
				next.ServeHTTP(w, r)
				return
			}
		}
		dw := &demoHTMLWriter{ResponseWriter: w, api: strings.Contains(r.URL.Path, "/api/"), browser: !strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/mcp" && !strings.HasPrefix(r.URL.Path, "/hooks/") && !strings.HasPrefix(r.URL.Path, "/internal/"), partial: r.Header.Get("HX-Request") != ""}
		if r.URL.Path == "/hooks/lawpay" {
			http.NotFound(dw, r)
		} else if demoUnavailable(r.Method, r.URL.Path) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeErr(dw, domain.Forbidden(demo.Unavailable))
			} else {
				dw.Header().Set("Content-Type", "text/html; charset=utf-8")
				dw.WriteHeader(http.StatusForbidden)
				_, _ = dw.Write([]byte("<h1>" + demo.Unavailable + "</h1>"))
			}
		} else {
			next.ServeHTTP(dw, r)
		}
		if dw.html {
			zone, _ := a.Settings.Get(r.Context(), "firm.time_zone")
			dw.finish(demoBanner(time.Now(), zone))
		}
	})
}

func demoMailConfigured() error {
	addr := bootstrap.DemoSMTP()
	if addr == "" {
		return fmt.Errorf("Demo mail held: TOGAVSU_DEMO_SMTP is empty; not sent")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return err
	}
	return nil
}
func sendDemoMail(ctx context.Context, msg billing.Message) error {
	if err := demoMailConfigured(); err != nil {
		return err
	}
	const from = "demo@example.test"
	raw, err := buildMessage(from, msg)
	if err != nil {
		return err
	}
	return smtpsend.Send(ctx, bootstrap.DemoSMTP(), domain.MailSecuritySTARTTLS, false, nil, from, msg.To, raw)
}
