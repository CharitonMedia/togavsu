package compose

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	service "github.com/CharitonMedia/togavsu/marketplace"
)

type qcPage struct {
	Name   string `json:"name"`
	Role   string `json:"role"`
	Path   string `json:"path"`
	Expect int    `json:"expect,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Action string `json:"action,omitempty"`
	Query  string `json:"query,omitempty"`
	Full   bool   `json:"full,omitempty"`
	// Texts must show on the page once its action and steps are done; Absent must not.
	Texts  []string `json:"texts,omitempty"`
	Absent []string `json:"absent,omitempty"`
	// Steps are forms to submit in turn, each by clicking its button.
	Steps []qcStep `json:"steps,omitempty"`
}

// qcStep is one form submitted on a QC page: ui-qc.mjs clicks Click, waits for the page
// the form lands on (a 200 with no error notice), checks Texts there and saves a
// screenshot named after the page and Name.
type qcStep struct {
	Name  string   `json:"name"`
	Click string   `json:"click"`
	Texts []string `json:"texts,omitempty"`
}

// TestUIVisualQC seeds synthetic records, serves the composed core and runs
// qc/ui-qc.mjs in headless Chrome over every ui screen and admin tab for each role.
// It runs only with TOGAVSU_UI_QC_OUT (the screenshot folder) and
// TOGAVSU_UI_QC_NODE_MODULES (a node_modules holding puppeteer-core) set; CI runs the
// HTTP tests above, which cover the same behavior without a browser.
func TestUIVisualQC(t *testing.T) {
	out, mods := os.Getenv("TOGAVSU_UI_QC_OUT"), os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if out == "" || mods == "" {
		t.Skip("TOGAVSU_UI_QC_OUT and TOGAVSU_UI_QC_NODE_MODULES are not set")
	}
	e := newEnv(t)
	// Synthetic seed: three matters, a phone, invoices, a trust flag,
	// deadlines, events, time, a timer, help content and saved layouts.
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.short_name", map[string]any{"value": "Synthetic Firm"})
	harlow, number, harlowClient := e.matter("Estate of Harlow", nil)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{"contact_id": harlowClient, "label": "mobile", "phone": "+13125550187", "e164": "+13125550187", "primary": true})
	moreno, _, morenoClient := e.matter("Guardianship of Moreno", nil)
	quist, _, _ := e.matter("Estate of Quist", nil)
	invoice, _ := e.invoice(harlow)
	today := firmToday()
	for _, d := range []struct{ m, title string }{{harlow, "File inventory"}, {moreno, "Annual guardianship report"}, {quist, "Quist accounting"}} {
		e.atty.must(http.StatusCreated, "POST", "/api/v1/deadlines", map[string]any{"matter_id": d.m, "title": d.title, "due_on": time.Now().AddDate(0, 0, 4).Format("2006-01-02"), "responsible_user_id": e.staff.id})
	}
	start := time.Now().Truncate(time.Hour).Add(time.Hour).UTC()
	e.atty.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Hearing on inventory", "kind": "court_date", "matter_id": harlow,
		"starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339), "all_day": false, "attendee_user_ids": []string{e.atty.id}})
	for _, c := range []*client{e.atty, e.staff} {
		c.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": moreno, "worked_on": today, "increments": 5, "description": "Review guardianship file", "activity_type_id": e.activityID, "billable": true, "rate_cents": 250_00})
	}
	e.staff.must(http.StatusCreated, "POST", "/api/v1/timers", map[string]any{"matter_id": harlow})
	e.admin.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{"trust_account_id": e.account, "client_id": morenoClient, "matter_id": moreno, "entry_type": "deposit", "amount_cents": 100_00, "method": "check", "description": "Retainer"})
	// Live overdrafts are refused, so a restored withdrawal leaves Moreno at -40.00 and
	// raises the trust flag the visual QC screens inspect.
	e.restoreBelowZero(moreno, morenoClient, -140_00)
	e.admin.form("/admin/help/sections", url.Values{"title": {"Firm procedures"}})
	sec := items(t, e.admin.must(http.StatusOK, "GET", "/api/v1/help/sections", nil))[0]["id"].(string)
	e.admin.form("/admin/help/items", url.Values{"section_id": {sec}, "title": {"Opening a new file"}, "kind": {"text"}, "body": {"Run the **conflict check** before the engagement letter goes out.\n\n- Add every party\n- Record the decision"}})
	e.admin.form("/admin/help/sections", url.Values{"title": {"Training videos"}})
	raw, _ := json.Marshal([]dashboard.LayoutWidget{{WidgetID: "my-time", X: 0, Y: 0, W: 4, H: 3}, {WidgetID: "upcoming-deadlines", X: 4, Y: 0, W: 8, H: 4}})
	e.atty.form("/home/layouts", url.Values{"name": {"Trial prep"}, "widgets": {string(raw)}, "default": {"on"}})
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/sidebar", map[string]any{"collapsed": false, "subgroups": []map[string]any{{"id": "money.trust", "collapsed": true}}})
	e.createUser("Cora Client", "cora@client.example", "", domain.RoleClient)
	cl := e.signIn("Cora Client", "cora@client.example")
	// Account screens: a phone and picture on the attorney, and one issued token on each
	// list.
	e.atty.form("/me/profile", url.Values{"phone": {"+1 (314) 555-0142"}})
	if r := upload(t, e.atty, pngBytes(t), true); r.code != http.StatusSeeOther {
		t.Fatalf("seed picture: %d", r.code)
	}
	render(t, e.admin, "/admin/api-tokens", url.Values{"name": {"Research agent"}, "owner_user_id": {e.atty.id}, "scopes": {"matters:read", "profile:read"}})
	render(t, e.admin, "/admin/api-tokens", url.Values{"name": {"Intake agent"}, "owner_user_id": {e.staff.id}, "scopes": {"contacts:read"}})

	var pages []qcPage
	add := func(p qcPage) {
		p.Name = p.Role + "-" + p.Name
		pages = append(pages, p)
	}
	add(qcPage{Name: "01-home", Role: "admin", Path: "/", Full: true})
	for i, tab := range dashboard.AdminTabIDs() {
		add(qcPage{Name: "admin-" + twoDigits(i+1) + "-" + tab, Role: "admin", Path: "/admin?tab=" + tab, Full: true})
	}
	add(qcPage{Name: "02-search-dropdown", Role: "admin", Path: "/", Action: "search", Query: number})
	add(qcPage{Name: "03-ctrl-k", Role: "admin", Path: "/help", Action: "ctrlk"})
	add(qcPage{Name: "04-help", Role: "admin", Path: "/help", Full: true})
	add(qcPage{Name: "05-help-topic", Role: "admin", Path: "/help/topics/admin-time_billing"})
	add(qcPage{Name: "06-guide-html", Role: "admin", Path: "/help/guide"})
	add(qcPage{Name: "07-quick-create", Role: "admin", Path: "/quick-create"})
	add(qcPage{Name: "08-problem-reports", Role: "admin", Path: "/admin?tab=system"})
	add(qcPage{Name: "09-user-edit", Role: "admin", Path: "/admin/users/" + e.atty.id, Full: true})
	add(qcPage{Name: "10-profile", Role: "admin", Path: "/me/profile", Full: true})
	// Area screens (practice, billing, trust, calendar, files, Doc Tender, settings): each
	// renders inside the shell like the home screen.
	for i, a := range []struct{ name, path string }{
		{"matters", "/practice/matters"}, {"matter-new", "/practice/matters/new"}, {"matter", "/practice/matters/" + harlow},
		{"contacts", "/practice/contacts"}, {"contact-new", "/practice/contacts/new"}, {"contact", "/practice/contacts/" + harlowClient},
		{"notes", "/practice/notes"}, {"activity", "/practice/activity"}, {"needs-case-number", "/practice/matters/needs-case-number"},
		{"time", "/billing/time"}, {"expenses", "/billing/expenses"}, {"billing", "/billing"}, {"invoices", "/billing/invoices"},
		{"invoice", "/billing/invoices/" + invoice}, {"payments", "/billing/payments"}, {"ar-aging", "/billing/reports/ar-aging"},
		{"trust-ledger", "/trust/ledger"}, {"trust-balances", "/trust/balances"}, {"trust-replenishment", "/trust/replenishment"},
		{"trust-flags", "/trust/flags?status=open"}, {"trust-reconciliation", "/trust/reconciliation"}, {"trust-matter", "/trust/matters/" + moreno},
		{"calendar", "/calendar"}, {"deadlines", "/calendar/deadlines"}, {"available-dates", "/calendar/available-dates"}, {"feeds", "/calendar/feeds"},
		{"matter-files", "/practice/matters/" + harlow + "/files"}, {"storage", "/files/admin/storage"},
		{"doc-tender", "/doc-tender/review"}, {"doc-tender-settings", "/admin/doc-tender"}, {"settings", "/admin/settings"},
	} {
		add(qcPage{Name: "area-" + twoDigits(i+1) + "-" + a.name, Role: "admin", Path: a.path, Full: true})
	}
	add(qcPage{Name: "01-home", Role: "attorney", Path: "/", Full: true})
	add(qcPage{Name: "02-home-edit", Role: "attorney", Path: "/?edit=1", Action: "editclick", Full: true})
	add(qcPage{Name: "03-bell", Role: "attorney", Path: "/", Action: "bell"})
	add(qcPage{Name: "04-notifications", Role: "attorney", Path: "/notifications"})
	add(qcPage{Name: "05-search-page", Role: "attorney", Path: "/search?q=Quist&scope=all"})
	add(qcPage{Name: "06-my-settings", Role: "attorney", Path: "/me/settings", Full: true})
	add(qcPage{Name: "07-profile", Role: "attorney", Path: "/me/profile", Full: true})
	add(qcPage{Name: "01-home", Role: "staff", Path: "/", Full: true})
	add(qcPage{Name: "02-search-phone", Role: "staff", Path: "/", Action: "search", Query: "5550187"})
	add(qcPage{Name: "03-search-all", Role: "staff", Path: "/search?q=Quist&scope=all"})
	add(qcPage{Name: "04-timers", Role: "staff", Path: "/", Action: "timers"})
	add(qcPage{Name: "05-timers-page", Role: "staff", Path: "/timers"})
	add(qcPage{Name: "06-help", Role: "staff", Path: "/help"})
	add(qcPage{Name: "07-admin-refused", Role: "staff", Path: "/admin", Expect: http.StatusForbidden})
	add(qcPage{Name: "11-profile", Role: "staff", Path: "/me/profile", Full: true})
	add(qcPage{Name: "12-user-edit-refused", Role: "staff", Path: "/admin/users/" + e.atty.id, Expect: http.StatusForbidden})
	add(qcPage{Name: "08-phone-home", Role: "staff", Path: "/", Width: 390, Height: 844, Full: true})
	add(qcPage{Name: "13-phone-time", Role: "staff", Path: "/billing/time", Width: 390, Height: 844, Full: true})
	// Desk-fix plain settings: Firm, Practice, Files and AI at phone width with
	// Advanced closed and open. ui-qc.mjs fails on horizontal overflow or an
	// unreachable control at width ≤ 430.
	for _, tab := range []string{"firm_profile", "practice", "files_storage", "ai"} {
		add(qcPage{Name: "settings-" + tab + "-phone", Role: "admin", Path: "/admin?tab=" + tab, Width: 390, Height: 844, Full: true})
		add(qcPage{Name: "settings-" + tab + "-phone-advanced", Role: "admin", Path: "/admin?tab=" + tab + "&advanced=1", Width: 390, Height: 844, Full: true})
	}

	add(qcPage{Name: "ai-staff-refused", Role: "staff", Path: "/admin?tab=ai", Expect: http.StatusForbidden, Absent: []string{"AI connections"}})
	// Desk-fix marketplace catalog: Modules tab at phone width with three listings.
	seedMarketplaceListings(t, e)
	add(qcPage{Name: "modules-marketplace-phone", Role: "admin", Path: "/admin?tab=modules", Width: 390, Height: 844, Full: true})
	add(qcPage{Name: "module-permissions-desktop", Role: "admin", Path: "/admin?tab=modules", Action: "approveall", Full: true})
	add(qcPage{Name: "module-permissions-narrow-panel", Role: "admin", Path: "/admin?tab=modules", Action: "approveall", Query: "narrow", Full: true})
	add(qcPage{Name: "module-permissions-intermediate-panel", Role: "admin", Path: "/admin?tab=modules", Action: "approveall", Query: "intermediate", Full: true})
	add(qcPage{Name: "module-permissions-compact-panel", Role: "admin", Path: "/admin?tab=modules", Action: "approveall", Query: "compact", Full: true})
	add(qcPage{Name: "module-permissions-phone", Role: "admin", Path: "/admin?tab=modules", Action: "approveall", Width: 390, Height: 844, Full: true})
	// Billing screens at phone width, standard and Customize: every table row, control
	// and fieldset stays inside its panel. The invoice is a draft so Edit draft shows.
	lark, _, _ := e.matter("Estate of Lark", nil)
	e.atty.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": lark, "worked_on": today, "increments": 4,
		"description": "Synthetic review of the inventory and the long list of assets for the court", "activity_type_id": e.activityID, "billable": true, "rate_cents": 300_00})
	draft := items(t, e.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": lark}))[0]["id"].(string)
	for _, b := range []struct{ name, path string }{
		{"generate", "/billing"}, {"invoices", "/billing/invoices"}, {"invoice-draft", "/billing/invoices/" + draft}, {"invoice-sent", "/billing/invoices/" + invoice},
		{"payments", "/billing/payments"}, {"ar-aging", "/billing/reports/ar-aging"}, {"expenses", "/billing/expenses"},
	} {
		sep := "?"
		if strings.Contains(b.path, "?") {
			sep = "&"
		}
		add(qcPage{Name: "billing-" + b.name + "-phone", Role: "attorney", Path: b.path, Width: 390, Height: 844, Full: true})
		add(qcPage{Name: "billing-" + b.name + "-phone-arrange", Role: "attorney", Path: b.path + sep + "edit=1", Width: 390, Height: 844, Full: true})
	}
	add(qcPage{Name: "09-collapsed-sidebar", Role: "staff", Path: "/", Action: "collapse"})
	// The menu shows whole on a phone although the sidebar was just shrunk on a computer.
	add(qcPage{Name: "14-phone-menu", Role: "staff", Path: "/practice/matters", Action: "menu", Width: 390, Height: 844,
		Texts: []string{"Contacts", "Trust", "Report a problem", "What went wrong?"}})
	add(qcPage{Name: "10-deadlines-click-through", Role: "staff", Path: "/calendar/deadlines?from_date=" + today + "&to_date=" + time.Now().AddDate(0, 0, 7).Format("2006-01-02") + "&status=open&include_overdue=true"})
	add(qcPage{Name: "01-home", Role: "accountant", Path: "/", Full: true})
	add(qcPage{Name: "02-help", Role: "accountant", Path: "/help"})
	add(qcPage{Name: "03-my-settings", Role: "accountant", Path: "/me/settings"})
	add(qcPage{Name: "01-help-404", Role: "client", Path: "/help", Expect: http.StatusNotFound})
	add(qcPage{Name: "02-guide-404", Role: "client", Path: "/help/guide", Expect: http.StatusNotFound})
	add(qcPage{Name: "01-llms", Role: "anonymous", Path: "/llms.txt"})
	runQCPlan(t, e, pages, out, mods, map[string]*client{
		"admin": e.admin, "attorney": e.atty, "staff": e.staff, "accountant": e.acct, "client": cl, "anonymous": nil,
	})
	// The Backups tab's Work saved after a restore panel, over a fake supervisor
	// (carryover_qc_pg_test.go): its own core, so the rest keeps no supervisor.
	t.Run("carryover", func(t *testing.T) { runCarryQC(t, out, mods) })
}

// runQCPlan runs qc/ui-qc.mjs over pages on e's server, signed in as each role's
// client (nil for no one), saving the screenshots and qc.json in out.
func runQCPlan(t *testing.T, e *env, pages []qcPage, out, mods string, roles map[string]*client) {
	t.Helper()
	u, _ := url.Parse(e.srv.URL)
	sessions := map[string]any{}
	for role, c := range roles {
		cookies := []map[string]string{}
		if c != nil {
			for _, ck := range c.http.Jar.Cookies(u) {
				if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
					cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
				}
			}
		}
		sessions[role] = cookies
	}
	plan := map[string]any{"base": e.srv.URL, "pages": pages, "sessions": sessions}
	planFile := filepath.Join(t.TempDir(), "plan.json")
	rawPlan, _ := json.Marshal(plan)
	if err := os.WriteFile(planFile, rawPlan, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/ui-qc.mjs", planFile, out)
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Errorf("visual QC failed: %v", err)
	}
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

// TestQCMarketplaceUploads exercises the visual QC upload and catalog fixtures with
// Postgres even when browser tooling is unavailable.
func TestQCMarketplaceUploads(t *testing.T) {
	e := newEnv(t)
	seedMarketplaceListings(t, e)
	page := e.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
	for _, id := range []string{"qc-mod-one", "qc-mod-two", "qc-mod-three"} {
		if !strings.Contains(page.body, `id="listing-`+id+`"`) {
			t.Fatalf("QC listing %s missing from Modules page", id)
		}
	}
}

// seedMarketplaceListings publishes three synthetic listings and points the firm at that
// in-process marketplace so the Modules tab QC page has a browsable catalog.
func seedMarketplaceListings(t *testing.T, e *env) {
	t.Helper()
	cfg := service.Defaults()
	// Synthetic mail and registry fixtures retain the real verification gate.
	cfg.SMTPHost = "smtp.example.test"
	cfg.MailFrom = "market@example.test"
	cfg.OperatorEmail = "operator@example.test"
	cfg.AllowedInsecureRegistries = []string{"example.test", "ghcr.io"}
	cfg.SecureCookies = false
	scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/scan" || r.Header.Get("Authorization") != "Bearer synthetic-scanner-token-0123456789abcdef" {
			t.Error("unexpected scanner request")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"verdict":"clean","image":{"available":true,"digest_matches":true,"exposed_ports":["8080/tcp"]}}`)
	}))
	t.Cleanup(scanner.Close)
	cfg.ScannerURL = scanner.URL
	cfg.ScannerTokenFile = filepath.Join(t.TempDir(), "scanner-token")
	if err := os.WriteFile(cfg.ScannerTokenFile, []byte("synthetic-scanner-token-0123456789abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := service.Open(t.TempDir(), cfg.AuthorSession(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	var verificationToken string
	m.SetMailSender(func(_ context.Context, msg service.Message) error {
		if msg.To == "qc-author@example.test" && strings.Contains(msg.Body, "token=") {
			verificationToken = strings.TrimSpace(strings.SplitN(msg.Body, "token=", 2)[1])
		}
		return nil
	})
	srv, err := service.NewServer(m, cfg, "synthetic-operator-token-0123456789abcdef", nil)
	if err != nil {
		t.Fatal(err)
	}
	market := httptest.NewServer(srv.Handler())
	t.Cleanup(market.Close)
	call := func(method, path, token string, body any) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, market.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, b)
		}
		return b
	}
	call("POST", "/v1/authors", "", map[string]any{"name": "QC Author", "email": "qc-author@example.test", "password": "synthetic author password"})
	if err := m.MailTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if verificationToken == "" {
		t.Fatal("missing author verification email")
	}
	call("GET", "/verify-email?token="+url.QueryEscape(verificationToken), "", nil)
	var tok struct{ Token string }
	_ = json.Unmarshal(call("POST", "/v1/sessions", "", map[string]any{"email": "qc-author@example.test", "password": "synthetic author password"}), &tok)
	pub, priv, _ := ed25519.GenerateKey(nil)
	var k service.KeyView
	_ = json.Unmarshal(call("POST", "/v1/authors/me/keys", tok.Token, map[string]any{"public_key_pem": marketplace.PublicKeyPEM(pub)}), &k)
	call("POST", "/v1/authors/me/keys/"+k.KeyID+"/verify", tok.Token, map[string]any{"signature": marketplace.Sign(priv, marketplace.KeyProofMessage(k.KeyID, k.Challenge))})
	for i, id := range []string{"qc-mod-one", "qc-mod-two", "qc-mod-three"} {
		price := "Free"
		if i == 0 {
			price = "$1 for QC"
		}
		man := []byte(fmt.Sprintf(`id: %s
name: QC Module %s
version: "1.0.0"
author: QC Author
container:
  image: example.test/module
  digest: sha256:%s
  port: 8080
network: []
permissions:
  - scope: matters:read
    reason: Read synthetic matters.
  - scope: notes:write
    reason: Write synthetic notes.
price: %q
`, id, id, strings.Repeat("a", 64), price))
		pkg, err := marketplace.BuildPackage(man, nil)
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]any{
			"package_base64": base64.StdEncoding.EncodeToString(pkg),
			"signature":      marketplace.Sign(priv, pkg),
			"key_id":         k.KeyID,
		}
		call("POST", "/v1/authors/me/packages", tok.Token, body)
		if err := m.ScanTick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/modules.marketplace_address", map[string]any{"value": market.URL})
	e.admin.must(http.StatusCreated, "POST", "/api/v1/trusted-signing-keys", map[string]any{
		"name": "QC publisher", "public_key_pem": marketplace.PublicKeyPEM(pub),
	})
	for _, id := range []string{"qc-mod-one", "qc-mod-two"} {
		e.admin.form("/admin/modules/install-listing", url.Values{"listing_id": {id}, "version": {"1.0.0"}})
	}
	page := e.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
	if strings.Count(page.body, "data-approve-all") != 2 {
		t.Fatal("QC requires two modules awaiting permission approval")
	}
}

// TestRestoreOutageInBrowser runs qc/restore-outage.mjs in headless Chrome: a staff
// member's typed profile survives a save pressed while Togavsu is down and a save whose
// answer never came, and the page recovers when Togavsu answers again. A proxy in front
// of the core stands in for Caddy: while it is down it answers as the Caddyfile's
// handle_errors does. It runs only with TOGAVSU_UI_QC_NODE_MODULES set (tests/ui/run.sh).
func TestRestoreOutageInBrowser(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set")
	}
	e := newEnv(t)
	target, _ := url.Parse(e.srv.URL)
	pass := httputil.NewSingleHostReverseProxy(target)
	var mu sync.Mutex
	mode := "up"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__qc/mode" {
			to := r.URL.Query().Get("to")
			if to != "up" && to != "down" && to != "save" && to != "answer" && to != "legacy-save" && to != "redirect" {
				http.Error(w, "unknown mode", http.StatusBadRequest)
				return
			}
			mu.Lock()
			mode = to
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		mu.Lock()
		m := mode
		mu.Unlock()
		if m == "legacy-save" && r.Method == http.MethodPost {
			// A host whose proxy has not yet received the maintenance-page config.
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		if m == "down" || (m == "save" && r.Method != http.MethodGet && r.Method != http.MethodHead) ||
			(m == "answer" && r.Method == http.MethodGet && r.URL.Query().Has("togavsu_answer")) ||
			(m == "redirect" && r.Method == http.MethodGet && r.URL.Path == "/me/profile" && r.URL.Query().Has("error")) {
			// The Caddyfile's handle_errors answer for a 502/503/504 from the core.
			w.Header().Set("Togavsu-Unavailable", "1")
			w.Header().Set("Retry-After", "10")
			w.Header().Set("Cache-Control", "no-store")
			if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/mcp") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"code":"unavailable","message":"Togavsu is restarting or restoring a backup. Try again in a minute."}`)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `<!doctype html><title>Togavsu is unavailable</title><p>Togavsu is restarting or restoring a backup.</p>`)
			return
		}
		pass.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)

	var cookies []map[string]string
	for _, ck := range e.staff.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	var adminCookies []map[string]string
	for _, ck := range e.admin.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			adminCookies = append(adminCookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	dir := t.TempDir()
	// Columns Togavsu doesn't know, so the import asks how to read them.
	csv := filepath.Join(dir, "nov.csv")
	if err := os.WriteFile(csv, []byte("Transaction Date,Posting Date,Payee,Debit,Credit,Check #,Ref No.\n"+
		"2026-11-02,2026-11-03,Avery Sample retainer,,\"1,500.00\",,TX1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const phone, phone2 = "+1 (314) 555-0199", "+1 (314) 555-0177"
	raw, _ := json.Marshal(map[string]any{"base": proxy.URL, "cookies": cookies, "phone": phone, "phone2": phone2,
		"admin_cookies": adminCookies, "account": e.account, "csv": csv})
	planFile := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(planFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/restore-outage.mjs", planFile)
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("restore outage browser case failed: %v", err)
	}
	// The second save reached the core: the profile holds the second phone.
	me := e.staff.must(http.StatusOK, "GET", "/me/profile", nil)
	if !strings.Contains(html.UnescapeString(me.body), `id="pf-phone" name="phone" type="tel" value="`+phone2+`"`) {
		t.Fatal("a fresh profile GET does not hold the second phone")
	}
	if !e.audited(e.staff.id, "phone", phone, phone2) {
		t.Fatal("the second phone change was not audited")
	}
}

// TestNewMatterFieldsInBrowser runs qc/new-matter.mjs in headless Chrome: changing the
// practice area on New matter swaps the custom fields, and the matter saves with the
// chosen area's. It runs only with TOGAVSU_UI_QC_NODE_MODULES set (tests/ui/run.sh).
func TestNewMatterFieldsInBrowser(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set")
	}
	e := newEnv(t)
	area := func(name string) string {
		return e.admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": name, "active": true}).json["id"].(string)
	}
	field := func(label string, areas ...string) string {
		return e.admin.must(http.StatusCreated, "POST", "/api/v1/custom-field-definitions", map[string]any{"record_type": "matter", "label": label,
			"field_type": "text", "required": true, "active": true, "practice_area_ids": areas}).json["id"].(string)
	}
	first, second := area("Browser probate"), area("Browser family")
	both, decedent, child := field("Referral note", first, second), field("Decedent", first), field("Child", second)

	target, _ := url.Parse(e.srv.URL)
	var cookies []map[string]string
	for _, ck := range e.staff.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	raw, _ := json.Marshal(map[string]any{"base": e.srv.URL, "cookies": cookies, "both": both,
		"first": map[string]string{"area": first, "field": decedent}, "second": map[string]string{"area": second, "field": child}})
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/new-matter.mjs", planFile)
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("new matter browser case failed: %v", err)
	}
	var id string
	if err := e.app.Pool.QueryRow(`SELECT id FROM matters WHERE name = 'Browser matter' AND practice_area_id = $1`, second).Scan(&id); err != nil {
		t.Fatal(err)
	}
	page := e.staff.must(http.StatusOK, "GET", "/practice/matters/"+id, nil).body
	if !strings.Contains(page, "Both areas") || !strings.Contains(page, "Second area") {
		t.Fatalf("the matter lacks what was typed in its custom fields:\n%s", page)
	}
}

// TestTokenFormInBrowser runs qc/issue-token.mjs in headless Chrome: Select all and Clear
// all with the keyboard, the scopes following the user picked, the entries kept after a
// refusal, the form at phone width, and a token issued with everything ticked. It runs
// only with TOGAVSU_UI_QC_NODE_MODULES set (tests/ui/run.sh).
func TestTokenFormInBrowser(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set")
	}
	e := newEnv(t)
	target, _ := url.Parse(e.srv.URL)
	var cookies []map[string]string
	for _, ck := range e.admin.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	count := func(role domain.Role) int { return len(identity.UserScopes([]domain.Role{role})) }
	raw, _ := json.Marshal(map[string]any{"base": e.srv.URL, "cookies": cookies, "out": os.Getenv("TOGAVSU_UI_QC_OUT"),
		"admin": e.admin.id, "accountant": e.acct.id, "adminScopes": count(domain.RoleAdmin), "accountantScopes": count(domain.RoleAccountant)})
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/issue-token.mjs", planFile)
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("token form browser case failed: %v", err)
	}
	for _, tk := range items(t, e.admin.must(http.StatusOK, "GET", "/api/v1/api-tokens", nil)) {
		if tk["name"] == "Everything agent" && len(tk["scopes"].([]any)) == count(domain.RoleAdmin) {
			return
		}
	}
	t.Fatal("the browser's token with everything ticked is not there")
}

// TestLayoutRepairVisualQC opens the close-matter and new-plan screens in Chrome and
// checks the warning and the schedule stay on the page, with no console errors.
func TestLayoutRepairVisualQC(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" || os.Getenv("CHROME") == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES and CHROME are not set")
	}
	e := newEnv(t)
	id, _, contact := e.matter("Estate of Visual", nil)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{"contact_id": contact, "email": "visual@example.test", "primary": true})
	now := time.Now().UTC()
	invID, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.app.Store.PutInvoice(context.Background(), domain.Invoice{Meta: domain.Meta{ID: invID, CreatedAt: now, UpdatedAt: now, CreatedBy: domain.ID(e.admin.id)},
		MatterID: domain.ID(id), Number: "INV-VIS", Status: "sent", BalanceDueCents: 6400, IssuedOn: "2026-05-01"}); err != nil {
		t.Fatal(err)
	}
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=practice-matter-close", map[string]any{"widgets": []map[string]any{
		{"widget_id": "money", "x": 0, "y": 0, "w": 8, "h": 1, "hidden": true},
		{"widget_id": "close", "x": 8, "y": 0, "w": 4, "h": 1},
	}})
	preview := e.staff.do("POST", "/billing/plans/new", url.Values{
		"csrf": {e.staff.csrf}, "matter_id": {id}, "total": {"300.00"}, "installment_count": {"2"},
		"interval": {"month"}, "destination": {"trust"}, "first_on": {time.Now().UTC().AddDate(0, 0, 3).Format("2006-01-02")},
		"note": {"Synthetic private note"},
	})
	if preview.code != http.StatusOK || !strings.Contains(preview.body, "Installment") {
		t.Fatalf("plan preview %d %.500s", preview.code, preview.body)
	}
	const marker = `href="/billing/plans/new?draft=`
	at := strings.Index(preview.body, marker)
	if at < 0 {
		t.Fatal("preview Customize link has no draft id")
	}
	rest := preview.body[at+len(`href="`):]
	end := strings.Index(rest, `"`)
	draftPath := html.UnescapeString(rest[:end])
	if strings.Contains(draftPath, "total=") || strings.Contains(draftPath, "note=") || strings.Contains(draftPath, "matter_id=") || strings.Contains(draftPath, "Synthetic") {
		t.Fatalf("customize address carries the draft: %s", draftPath)
	}
	if got := e.staff.must(http.StatusOK, "GET", draftPath, nil).body; !strings.Contains(got, "Installment") || !strings.Contains(got, "Synthetic private note") {
		t.Fatalf("draft page lost the schedule: %.400s", got)
	}
	out := t.TempDir()
	runQCPlan(t, e, []qcPage{
		{Name: "close-warning", Role: "staff", Path: "/practice/matters/" + id + "/close",
			Texts: []string{"Money is still owed or held on this matter", "Close matter"}, Absent: []string{"Every panel on this page is hidden"}},
		{Name: "plan-schedule", Role: "staff", Path: "/billing/plans/new?matter_id=" + id,
			Texts: []string{"Show the schedule", "Schedule", "Send the plan"}},
		{Name: "plan-customize", Role: "staff", Path: draftPath,
			Texts: []string{"Installment", "Schedule", "Send the plan"}, Absent: []string{"Every panel on this page is hidden"}},
	}, out, mods, map[string]*client{"staff": e.staff})
}

// TestAISetupInBrowser runs qc/ai-setup.mjs in headless Chrome: an administrator signs in
// to Gemini, uses a key, brings in OpenCode's local models and chooses which model does
// what. Stand-ins play Google's program and the model servers. It runs only with
// TOGAVSU_UI_QC_NODE_MODULES set (tests/ui/run.sh).
func TestAISetupInBrowser(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set")
	}
	one, asked := testkit.ModelServer(t, "office-one")
	two, _ := testkit.ModelServer(t, "office-two")
	// This provider sells hundreds of models, Gemini ones too, and is slow to list them.
	var many strings.Builder
	for i := range 300 {
		fmt.Fprintf(&many, `,{"id":"catalog/model-%d"}`, i)
	}
	keyed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-browser-key" {
			http.Error(w, `{"error":{"message":"bad key"}}`, http.StatusUnauthorized)
			return
		}
		time.Sleep(2 * time.Second)
		if strings.HasSuffix(r.URL.Path, "/decisions") {
			_, _ = io.WriteString(w, `{"answers":{"category":{"type":"choice","choice":"correspondence","confidence":0.97}}}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_, _ = io.WriteString(w, `{"model":"hosted-large","choices":[{"message":{"content":"{\"category\":\"correspondence\",\"confidence\":0.9}"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"hosted-large"},{"id":"google/gemini-resold"},{"id":"whisper-large"},{"id":"other-decision-1","type":"decision"},{"id":"google/gemini-decision-2","name":"Gemini Decision 2","type":"decision"}`+many.String()+`]}`)
	}))
	defer keyed.Close()
	sorter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"office-sorter","status":"ok"}`)
	}))
	defer sorter.Close()
	e := newEnvConfig(t, Options{}, func(c *core.Config) {
		c.PasuTLSRoots = x509.NewCertPool()
		c.PasuTLSRoots.AddCert(keyed.Certificate())
		c.HarnessPrograms = map[string]string{"antigravity": testkit.HarnessProgram(t, testkit.GeminiProgram)}
	})
	target, _ := url.Parse(e.srv.URL)
	var cookies []map[string]string
	for _, ck := range e.admin.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	settings := fmt.Sprintf(`{
  // Comments and trailing commas are allowed in this file.
  "provider": {
    "office-one": {"npm": "@ai-sdk/openai-compatible", "name": "Office One", "options": {"baseURL": %q}, "models": {"office-one": {"name": "Office model one"}}},
    "office-two": {"npm": "@ai-sdk/openai-compatible", "name": "Office Two", "options": {"baseURL": %q}, "models": {"office-two": {}}},
  },
}`, one+"/v1", two+"/v1")
	raw, _ := json.Marshal(map[string]any{"base": e.srv.URL, "cookies": cookies, "google": testkit.GoogleSignInPage, "opencode": settings,
		"address": keyed.URL + "/v1", "key": "synthetic-browser-key", "sorter": sorter.URL})
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/ai-setup.mjs", planFile, os.Getenv("TOGAVSU_UI_QC_OUT"))
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("AI setup browser case failed: %v", err)
	}
	if strings.Contains(asked(), "client") {
		t.Fatal("setting up sent something to a model server")
	}
}

// TestChatPageInBrowser runs qc/chat-page.mjs in headless Chrome: AI Chat opens ready to
// type in, sends, draws the reply, and keeps, finds, renames and deletes chats, on a desktop
// and on a phone. A stand-in plays the model. It runs only with TOGAVSU_UI_QC_NODE_MODULES
// set (tests/ui/run.sh).
func TestChatPageInBrowser(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set")
	}
	const reply = `A pour-over will sends whatever was left outside the trust into it. In Missouri it still has to be **signed like any other will**.

### What the will needs

1. The person signs it, or someone signs for them in front of them.
2. Two witnesses sign while the person is there.
3. A notary can make it self-proving, so the witnesses need not appear later.

| Step | Who | When |
|:--|:--|--:|
| Sign the trust | Settlor | Day 1 |
| Sign the will | Settlor, two witnesses | Day 1 |
| Retitle accounts | Settlor | Within 30 days |

> Check the statute before you rely on this.

` + "```text\nI give the rest of my estate to the trustee of the trust named above.\n```"
	var mu sync.Mutex
	asked, told, read := 0, "", ""
	wait := make(chan struct{})
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"office-model"},{"id":"client-model"}]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked++
		n := asked
		if n == 4 { // the first one after the controls were set
			told = string(body)
		}
		if n == 5 { // the one with a file
			read = string(body)
		}
		mu.Unlock()
		var ask struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &ask)
		if n == 5 && ask.Model != "client-model" {
			t.Errorf("the file went to %s, which may not read client files", ask.Model)
		}
		say := func(words, finish string) {
			raw, _ := json.Marshal(map[string]any{"model": ask.Model, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": words}, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", raw)
			_ = http.NewResponseController(w).Flush()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 3 { // the reply that the page stops
			say("MEMORANDUM begins", "")
			select {
			case <-r.Context().Done():
			case <-wait:
			}
			return
		}
		half := strings.Index(reply, "###")
		say(reply[:half], "")
		if n == 1 { // long enough for the page to show the first half by itself
			time.Sleep(2 * time.Second)
		}
		say(reply[half:], "stop")
	}))
	defer model.Close()
	defer close(wait)
	heard := 0 // recordings that came from the page's microphone
	ears := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"whisper-office"}]}`)
			return
		}
		_, file, err := r.FormFile("file")
		mu.Lock()
		heard++
		n := heard
		mu.Unlock()
		if err != nil || file.Size < 1000 || r.FormValue("response_format") != "json" {
			t.Errorf("recording %d: %v %v", n, err, r.Form)
		}
		if n == 2 { // the page keeps the recording and tries again
			http.Error(w, `{}`, http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, []string{`{"text":"Call the clerk about the Miller hearing, order two certified copies of the deed, and remind me to send Mrs. Avery her engagement letter by Friday."}`, "", `{"text":"And book the conference room for Thursday."}`}[min(n, 3)-1])
	}))
	defer ears.Close()
	e := newEnvConfig(t, Options{}, func(c *core.Config) {
		c.PasuTLSRoots = x509.NewCertPool()
		c.PasuTLSRoots.AddCert(model.Certificate())
		c.PasuTLSRoots.AddCert(ears.Certificate())
	})
	matter, _, _ := e.matter("Estate of Browser", nil)
	route := map[string]any{"connection_id": "office", "connection_revision": 1, "model": "office-model", "operation": "chat"}
	cleared := map[string]any{"connection_id": "clients", "connection_revision": 1, "model": "client-model", "operation": "chat"}
	private := map[string]any{"route": cleared, "endpoint_id": "clients", "account_id": "clients", "revision": 1, "source": "admin", "reference_id": "private",
		"effective_at": time.Now().Add(-time.Hour), "expires_at": time.Now().Add(24 * time.Hour),
		"conditions": map[string]any{"private_processing": true, "training": "unknown", "retention": "unknown", "retention_days": 0, "exclusion": false}}
	e.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2,
		"connections": []any{map[string]any{"id": "office", "revision": 1, "provider": "local", "endpoint_id": "office", "base_url": model.URL + "/v1", "account_id": "office", "mode": "local", "enabled": true, "has_credential": false},
			map[string]any{"id": "clients", "revision": 1, "provider": "local", "endpoint_id": "clients", "base_url": model.URL + "/v1", "account_id": "clients", "mode": "local", "enabled": true, "has_credential": false},
			map[string]any{"id": "ears", "revision": 1, "provider": "local", "endpoint_id": "ears", "base_url": ears.URL + "/v1", "account_id": "ears", "mode": "local", "enabled": true, "has_credential": false}},
		"approvals": []any{map[string]any{"route": route, "revision": 1, "approved": true, "allow_general": true, "allow_protected": false},
			map[string]any{"route": cleared, "revision": 1, "approved": true, "allow_general": true, "allow_protected": true, "evidence": private}}})
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/ai/setup/connections/ears", map[string]any{"name": "Office speech"})
	e.admin.must(http.StatusOK, "POST", "/api/v1/ai/setup/connections/ears/refresh", map[string]any{})
	e.admin.must(http.StatusOK, "PUT", "/api/v1/ai/setup/jobs", map[string]any{"choices": map[string]any{"voice": map[string]any{"connection_id": "ears", "model": "whisper-office", "effort": ""}}})
	target, _ := url.Parse(e.srv.URL)
	var cookies []map[string]string
	for _, ck := range e.staff.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	raw, _ := json.Marshal(map[string]any{"base": e.srv.URL, "cookies": cookies, "matter": matter})
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/chat-page.mjs", planFile, os.Getenv("TOGAVSU_UI_QC_OUT"))
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("chat page browser case failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(told, "Answer for a Missouri estate lawyer.") || !strings.Contains(told, `"temperature":0.2`) {
		t.Fatalf("the model was asked without the chat's controls: %s", told)
	}
	if heard != 4 {
		t.Fatalf("%d recordings were sent, not 4", heard)
	}
	if !strings.Contains(read, "912 dollars") || !strings.Contains(read, "Lease.txt") {
		t.Fatalf("the model was asked without the file: %s", read)
	}
}
