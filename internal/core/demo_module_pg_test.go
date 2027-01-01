//go:build demo

package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// demoModuleApp is a demo core whose module runtime starts each deployed module's
// server in this process, as testkit.Runtime does for the release-build tests.
func demoModuleApp(t *testing.T) (*App, *testkit.Runtime) {
	t.Helper()
	var rt *testkit.Runtime
	a := sampleApp(t, func(c *Config) {
		rt = testkit.NewRuntime(func() string { return "http://127.0.0.1:1" }, c.DatabaseURL)
		t.Cleanup(rt.Close)
		c.ModuleRuntime, c.ModuleBackups = rt, &testkit.Backups{}
		testkit.DropModuleRoles(t, c.DatabaseURL)
	})
	return a, rt
}

// demoPackage signs a module package built from the sample module. As client-portal it
// declares the client home tab, as the real Client Portal does.
func demoPackage(t *testing.T, priv ed25519.PrivateKey, id string) []byte {
	t.Helper()
	raw, err := matterclock.Build(priv, func(f map[string][]byte) {
		m := string(f[modules.ManifestFile])
		m = strings.ReplaceAll(m, "matter-clock", id)
		if id == demo.ClientPortal {
			m = strings.Replace(m, "tabs:\n", "client_home: home\ntabs:\n  - id: home\n    title: Dashboard\n    placement: client\n    path: /client/home\n", 1)
		}
		f[modules.ManifestFile] = []byte(m)
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func demoRoleCookies(t *testing.T, a *App, role string) ([]*http.Cookie, string) {
	t.Helper()
	w := demoRequest(a, "POST", "/demo/sign-in/"+role, "", nil, "")
	if w.Code != http.StatusSeeOther {
		t.Fatal(role, w.Code, w.Body.String())
	}
	var csrf string
	for _, c := range w.Result().Cookies() {
		if c.Name != sessionCookie {
			csrf = c.Value
		}
	}
	return w.Result().Cookies(), csrf
}

func TestPublicDemoClientPortalModule(t *testing.T) {
	a, rt := demoModuleApp(t)
	admin := setupSample(t, a)
	ctx := context.Background()
	if _, err := a.LoadSampleFirm(ctx); err != nil {
		t.Fatal(err)
	}
	rt.Handle(demo.ClientPortal, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><body><main>Fictional portal dashboard at " + r.URL.Path + "</main></body></html>"))
	}))
	clientCookies, _ := demoRoleCookies(t, a, "Client")
	adminCookies, adminCSRF := demoRoleCookies(t, a, "Admin")

	// Before the reset preloads it, the client lands on the not-set-up page.
	if w := demoRequest(a, "GET", "/portal", "", clientCookies, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "isn't set up yet") {
		t.Fatal("portal before preload", w.Code, w.Body.String())
	}

	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	portal := demoPackage(t, priv, demo.ClientPortal)
	other := demoPackage(t, priv, "matter-clock")

	// A visitor can't install, trust a key or decide permissions, by browser or API.
	for _, path := range []string{"/api/v1/modules", "/api/v1/trusted-signing-keys", "/api/v1/modules/client-portal/permissions", "/api/v1/modules/client-portal/enable"} {
		if w := demoRequest(a, "POST", path, `{}`, adminCookies, adminCSRF); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), demo.Unavailable) {
			t.Fatal("visitor reached", path, w.Code, w.Body.String())
		}
	}
	// Only the host's setup context reaches the preload, and only as an admin.
	if _, err := a.Modules.PreloadDemo(ctx, admin, portal); err == nil {
		t.Fatal("preload ran without the host's setup context")
	}
	staff := domain.Principal{UserID: admin.UserID, Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceService}
	if _, err := a.Modules.PreloadDemo(demo.WithSetup(ctx), staff, portal); err == nil {
		t.Fatal("preload ran for a non-admin")
	}
	// The package must be signed by a trusted key.
	if _, err := a.LoadDemoModule(ctx, portal); err == nil {
		t.Fatal("package from an untrusted key preloaded")
	}
	name, pemText := "Fictional demo test key", marketplace.PublicKeyPEM(priv.Public().(ed25519.PublicKey))
	if _, err := a.Market.CreateKey(ctx, admin, marketplace.KeyInput{Name: &name, PublicKeyPEM: &pemText}); err != nil {
		t.Fatal(err)
	}
	// A module outside the demo's allowlist is refused even when its signature passes.
	if _, err := a.LoadDemoModule(ctx, other); err == nil || !strings.Contains(err.Error(), "isn't one the public demo runs") {
		t.Fatal("non-allowlisted module preloaded", err)
	}
	if _, err := a.Modules.Installed(ctx, "matter-clock"); err == nil {
		t.Fatal("refused module left a record")
	}
	// The release paths stay refused on a demo core, whoever calls them.
	if _, err := a.Modules.Install(demo.WithSetup(ctx), admin, portal); err == nil {
		t.Fatal("Install ran on a demo core")
	}

	out, err := a.LoadDemoModule(ctx, portal)
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != demo.ClientPortal || !out.Enabled || out.Status != modules.StatusInstalled {
		t.Fatalf("preload result %+v", out)
	}
	if _, err := a.LoadDemoModule(ctx, portal); err == nil {
		t.Fatal("second preload accepted")
	}

	// The Client button lands on the module's portal dashboard.
	w := demoRequest(a, "GET", "/portal", "", clientCookies, "")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/portal/client-portal/home" {
		t.Fatal("portal home", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	w = demoRequest(a, "GET", "/portal/client-portal/home", "", clientCookies, "")
	src := regexp.MustCompile(`src="(/m/client-portal/client/home\?[^"]+)"`).FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusOK || src == nil || !strings.Contains(w.Body.String(), "Public demo.") {
		t.Fatal("portal frame page", w.Code, w.Body.String())
	}
	frame := strings.ReplaceAll(src[1], "&amp;", "&")
	w = demoFrameRequest(a, frame, "iframe", "same-origin")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Fictional portal dashboard at /client/home") || strings.Contains(w.Body.String(), "public-demo-banner") {
		t.Fatal("module frame", w.Code, w.Body.String())
	}
	// Opened on its own, or framed by another site, the same page carries the demo banner.
	for _, tc := range []struct{ dest, site string }{{"document", "same-origin"}, {"", ""}, {"iframe", "cross-site"}, {"iframe", "same-site"}, {"iframe", ""}} {
		w = demoFrameRequest(a, frame, tc.dest, tc.site)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Fictional portal dashboard at /client/home") || !strings.Contains(w.Body.String(), "Public demo.") {
			t.Fatal("module page outside the demo's own frame", tc, w.Code, w.Body.String())
		}
	}

	// The staff roles still land on their own screens.
	for role, want := range map[string]string{"Admin": "/home", "Attorney": "/home", "Staff": "/home", "Accountant": "/billing/invoices"} {
		if w := demoRequest(a, "POST", "/demo/sign-in/"+role, "", nil, ""); w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
			t.Fatal(role, w.Code, w.Header().Get("Location"))
		}
	}

	// Visitors still can't change, turn off or remove the running module.
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/v1/modules/client-portal/disable", `{}`},
		{"POST", "/api/v1/modules/client-portal/uninstall", `{"data":"delete"}`},
		{"POST", "/api/v1/modules/client-portal/update", `{}`},
		{"PUT", "/api/v1/modules/client-portal/settings", `{"welcome_text":"Fictional"}`},
		{"PUT", "/api/v1/modules/client-portal/secrets/anything", `{"value":"x"}`},
		{"POST", "/api/v1/modules", `{}`},
		{"GET", "/admin/modules", ``},
		{"GET", "/m/matter-clock/tab", ``},
		{"GET", "/p/matter-clock/", ``},
	} {
		if w := demoRequest(a, tc.method, tc.path, tc.body, adminCookies, adminCSRF); w.Code != http.StatusForbidden {
			t.Fatal("visitor reached", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	// The Modules tab's forms reach the module service, which refuses them for a
	// preloaded module.
	for _, action := range []string{"disable", "uninstall", "enable", "permissions", "settings", "update"} {
		form := url.Values{"csrf": {adminCSRF}, "module_id": {demo.ClientPortal}, "data": {"delete"}, "confirmation": {demo.ClientPortal}, "version": {"9.9.9"}}
		if w := demoForm(a, "/admin/modules/"+action, form, adminCookies); w.Code == http.StatusSeeOther && !strings.Contains(w.Header().Get("Location"), "error=") {
			t.Fatal("tab form ran", action, w.Header().Get("Location"))
		}
	}
	// A visitor may read the module list.
	if w := demoRequest(a, "GET", "/api/v1/modules", "", adminCookies, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), demo.ClientPortal) {
		t.Fatal("module list", w.Code, w.Body.String())
	}
	for _, call := range []func() error{
		func() error { _, err := a.Modules.Disable(ctx, admin, demo.ClientPortal); return err },
		func() error {
			_, err := a.Modules.Uninstall(ctx, admin, demo.ClientPortal, modules.UninstallInput{Data: "delete"})
			return err
		},
		func() error { _, err := a.Modules.Enable(ctx, admin, demo.ClientPortal); return err },
		func() error {
			_, err := a.Modules.SetModuleSettings(ctx, admin, demo.ClientPortal, map[string]string{"x": "y"})
			return err
		},
		func() error {
			_, err := a.Modules.DecidePermissions(ctx, admin, demo.ClientPortal, nil)
			return err
		},
	} {
		if err := call(); err == nil {
			t.Fatal("a module change ran on a demo core")
		}
	}
	if in, err := a.Modules.Installed(ctx, demo.ClientPortal); err != nil || !in.Enabled {
		t.Fatal("module no longer running", err)
	}
}

func TestPublicDemoModuleRoutes(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		open         bool
	}{
		{"GET", "/m/client-portal/client/home", true},
		{"POST", "/m/client-portal/client/messages", true},
		{"GET", "/m/client-portal", false},
		{"GET", "/m/matter-clock/tab", false},
		{"GET", "/m/client-portalx/tab", false},
		{"POST", "/api/v1/modules/client-portal/context-tokens/verify", true},
		{"POST", "/api/v1/modules/client-portal/context-tokens", true},
		{"GET", "/api/v1/modules/client-portal/settings", true},
		{"PUT", "/api/v1/modules/client-portal/settings", false},
		{"GET", "/api/v1/modules/lawpay-docuseal/views/signature_requests", true},
		{"POST", "/api/v1/modules/lawpay-docuseal/views/signature_requests", false},
		{"GET", "/api/v1/modules/client-portal/secrets/x", true},
		{"GET", "/api/v1/modules/matter-clock/secrets/x", false},
		{"GET", "/api/v1/modules/client-portal/layout-pages/home", true},
		{"POST", "/api/v1/modules/client-portal/layout-pages/home/panels/a/hide", true},
		{"GET", "/api/v1/modules/matter-clock/layout-pages/home", false},
		{"POST", "/api/v1/modules/client-portal/enable", false},
		{"POST", "/api/v1/modules/client-portal/disable", false},
		{"POST", "/api/v1/modules/client-portal/permissions", false},
		{"POST", "/api/v1/modules/client-portal/update", false},
		{"POST", "/api/v1/modules/client-portal/uninstall", false},
		{"PUT", "/api/v1/modules/client-portal/own-settings", false},
		{"POST", "/api/v1/modules/matter-clock/context-tokens/verify", false},
		{"GET", "/api/v1/modules", true},
		{"POST", "/api/v1/modules", false},
		{"GET", "/api/v1/modules/documents", true},
		{"POST", "/api/v1/modules/contract-links", false},
		{"PUT", "/api/v1/modules/banner-order", false},
		{"POST", "/api/v1/modules/contracts/intake.handoff.v1/start_from_call", true},
		{"GET", "/api/v1/modules/contracts/intake.handoff.v1/providers", true},
		{"POST", "/api/v1/modules/contracts", false},
		{"GET", "/m/intake/lead", true},
		{"GET", "/m/matter-wiki/matter", true},
		{"GET", "/m/quick-notes/widget", true},
		{"GET", "/p/intake/start", true},
		{"GET", "/p/intake", true},
		{"GET", "/p/email/start", false},
		{"GET", "/m/email/settings", false},
		{"GET", "/api/v1/marketplace/listings", true},
		{"GET", "/api/v1/marketplace/listings/email", true},
		{"GET", "/api/v1/marketplace/listings/email/versions", false},
		{"POST", "/api/v1/marketplace/listings", false},
		{"POST", "/admin/modules/install-listing", true},
		{"POST", "/admin/modules/permissions", true},
		{"POST", "/admin/modules/enable", true},
		{"POST", "/admin/modules/disable", true},
		{"POST", "/admin/modules/uninstall", true},
		{"GET", "/admin/modules/install-listing", false},
		{"POST", "/admin/modules/install", false},
		{"POST", "/admin/modules/update", false},
		{"POST", "/admin/modules/settings", false},
		{"POST", "/admin/modules/domain", false},
		{"POST", "/admin/modules/key-add", false},
		{"POST", "/admin/modules/contract-link", false},
		{"POST", "/admin/modules/report", false},
		{"POST", "/api/v1/trusted-signing-keys", false},
	} {
		if got := !demoUnavailable(tc.method, tc.path); got != tc.open {
			t.Errorf("%s %s open=%t, want %t", tc.method, tc.path, got, tc.open)
		}
	}
}

func TestPublicDemoModuleTransport(t *testing.T) {
	a, _ := demoModuleApp(t)
	a.backups.secret = supSecret
	setupSample(t, a)
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(DemoModuleInput{Package: demoPackage(t, priv, demo.ClientPortal)})
	if err != nil {
		t.Fatal(err)
	}
	send := func(payload []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, LocalDemoModulePath, bytes.NewReader(payload))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+supSecret)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	// An untrusted signature is refused with a message the command can print.
	w := send(body)
	var msg struct{ Message string }
	if w.Code < http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &msg) != nil || msg.Message == "" {
		t.Fatal("untrusted package", w.Code, w.Body.String())
	}
	if w := send([]byte(`{"package":""}`)); w.Code != http.StatusBadRequest {
		t.Fatal("empty package", w.Code, w.Body.String())
	}
	if w := send([]byte(`{"package":{},"extra":1}`)); w.Code != http.StatusBadRequest {
		t.Fatal("unknown field", w.Code, w.Body.String())
	}
}

// demoFrameRequest loads a module page as a browser does: inside a frame (dest
// "iframe"), on its own ("document"), or with no fetch metadata at all (""). site is
// the Sec-Fetch-Site the browser sends: "same-origin" for the demo's own portal page,
// "cross-site" for a frame on another site.
func demoFrameRequest(a *App, path, dest, site string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = "8.8.8.8:51000"
	if dest != "" {
		r.Header.Set("Sec-Fetch-Dest", dest)
	}
	if site != "" {
		r.Header.Set("Sec-Fetch-Site", site)
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}

// demoForm posts a dashboard form as a signed-in visitor's browser does.
func demoForm(a *App, path string, form url.Values, cookies []*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.RemoteAddr = "8.8.8.8:51000"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}

// TestPublicDemoMarketplace: the Modules tab browses the demo's own catalog folder,
// every listing but the visitor-installable one is browse only, and a visitor can
// install, turn on and turn off that one module through the tab's forms.
func TestPublicDemoMarketplace(t *testing.T) {
	a, rt := demoModuleApp(t)
	admin := setupSample(t, a)
	ctx := context.Background()
	if _, err := a.LoadSampleFirm(ctx); err != nil {
		t.Fatal(err)
	}
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	name, pemText := "Fictional demo test key", marketplace.PublicKeyPEM(priv.Public().(ed25519.PublicKey))
	if _, err := a.Market.CreateKey(ctx, admin, marketplace.KeyInput{Name: &name, PublicKeyPEM: &pemText}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{demo.ClientPortal, "quick-notes"} {
		rt.Handle(id, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<!doctype html><html><body>Fictional " + id + "</body></html>"))
		}))
	}
	if _, err := a.LoadDemoModule(ctx, demoPackage(t, priv, demo.ClientPortal)); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, id := range []string{"email", "quick-notes", demo.ClientPortal} {
		if err := os.WriteFile(filepath.Join(dir, id+".signed.json"), demoPackage(t, priv, id), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.signed.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	adminCookies, adminCSRF := demoRoleCookies(t, a, "Admin")

	// Without the catalog folder the tab says the marketplace can't be reached.
	t.Setenv("TOGAVSU_DEMO_CATALOG", "")
	if w := demoRequest(a, "GET", "/admin?tab=modules", "", adminCookies, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "hasn't set up its catalog folder") {
		t.Fatal("tab without catalog", w.Code, w.Body.String())
	}
	t.Setenv("TOGAVSU_DEMO_CATALOG", dir)

	tab := demoRequest(a, "GET", "/admin?tab=modules", "", adminCookies, "")
	body := tab.Body.String()
	email := regexp.MustCompile(`(?s)<li class="mod-card mod-card-add" id="listing-email">.*?</li>`).FindString(body)
	notes := regexp.MustCompile(`(?s)<li class="mod-card mod-card-add" id="listing-quick-notes">.*?</li>`).FindString(body)
	if tab.Code != http.StatusOK || !strings.Contains(body, "You can browse the marketplace") || !strings.Contains(body, "Public demo.") {
		t.Fatal("modules tab", tab.Code, body)
	}
	if !strings.Contains(email, "Browse only in the public demo") || strings.Contains(email, "/admin/modules/add") {
		t.Fatal("email listing", email)
	}
	if !strings.Contains(notes, `href="/admin/modules/add?id=quick-notes"`) {
		t.Fatal("quick notes listing", notes)
	}
	if strings.Contains(body, "listing-broken") || strings.Contains(body, `id="listing-client-portal"`) {
		t.Fatal("catalog listed a file it shouldn't", body)
	}
	if w := demoRequest(a, "GET", "/api/v1/marketplace/listings/"+demo.ClientPortal, "", adminCookies, ""); w.Code != http.StatusNotFound {
		t.Fatal("preloaded module listed in the catalog", w.Code, w.Body.String())
	}
	if w := demoRequest(a, "GET", "/api/v1/marketplace/listings?q=quick", "", adminCookies, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"quick-notes"`) || strings.Contains(w.Body.String(), `"id":"email"`) {
		t.Fatal("listings API", w.Code, w.Body.String())
	}

	// A browse-only listing can't be installed, by the tab or the service.
	w := demoForm(a, "/admin/modules/install-listing", url.Values{"csrf": {adminCSRF}, "listing_id": {"email"}, "version": {"1.0.0"}}, adminCookies)
	if !strings.Contains(w.Header().Get("Location"), "error=") {
		t.Fatal("email installed", w.Code, w.Header().Get("Location"))
	}
	if _, err := a.Modules.InstallFromMarketplace(ctx, admin, "email", ""); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal("email install", err)
	}
	if _, err := a.Modules.Installed(ctx, "email"); err == nil {
		t.Fatal("refused install left a record")
	}

	// The visitor-installable module installs, takes its permissions and turns on.
	w = demoForm(a, "/admin/modules/install-listing", url.Values{"csrf": {adminCSRF}, "listing_id": {"quick-notes"}, "version": {"1.0.0"}}, adminCookies)
	if w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "error=") {
		t.Fatal("quick notes install", w.Code, w.Header().Get("Location"))
	}
	v, err := a.Modules.Get(ctx, admin, "quick-notes")
	if err != nil || v.Status != modules.StatusAwaiting {
		t.Fatalf("after install %+v %v", v, err)
	}
	if _, err := a.Modules.DecidePermissions(ctx, admin, "quick-notes", []modules.Decision{{Scope: "network:example.com:443", Decision: "approve"}}); err == nil || !strings.Contains(err.Error(), "network") {
		t.Fatal("network approval", err)
	}
	form := url.Values{"csrf": {adminCSRF}, "module_id": {"quick-notes"}}
	for _, perm := range v.Permissions {
		form.Set("scope:"+perm.Scope, "approve")
	}
	if w := demoForm(a, "/admin/modules/permissions", form, adminCookies); strings.Contains(w.Header().Get("Location"), "error=") {
		t.Fatal("permissions", w.Header().Get("Location"))
	}
	if in, err := a.Modules.Installed(ctx, "quick-notes"); err != nil || !in.Enabled {
		t.Fatal("quick notes not running", err)
	}
	for _, action := range []string{"disable", "enable"} {
		if w := demoForm(a, "/admin/modules/"+action, url.Values{"csrf": {adminCSRF}, "module_id": {"quick-notes"}}, adminCookies); strings.Contains(w.Header().Get("Location"), "error=") {
			t.Fatal(action, w.Header().Get("Location"))
		}
	}
	// Its settings, updates and file installs stay refused.
	if _, err := a.Modules.SetModuleSettings(ctx, admin, "quick-notes", map[string]string{"x": "y"}); err == nil {
		t.Fatal("settings change ran")
	}
	if _, err := a.Modules.UpdateFromMarketplace(ctx, admin, "quick-notes", "1.0.0"); err == nil {
		t.Fatal("update ran")
	}
	if in, err := a.Modules.Installed(ctx, demo.ClientPortal); err != nil || !in.Enabled {
		t.Fatal("preloaded module changed", err)
	}
}
