package core

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// testDSN creates an empty database for t and returns its URL.
func testDSN(t *testing.T) string {
	t.Helper()
	return testkit.NewDatabase(t, "c", "core/"+t.Name())
}

var testKey = bytes.Repeat([]byte{7}, 32)

// dataDirs keeps one data folder per test database, so a core restarted on the same
// database finds the file bytes its first process stored.
var dataDirs = map[string]string{}

func dataDir(t *testing.T, dsn string) string {
	t.Helper()
	if d, ok := dataDirs[dsn]; ok {
		return d
	}
	d := t.TempDir()
	dataDirs[dsn] = d
	t.Cleanup(func() { delete(dataDirs, dsn) })
	return d
}

func start(t *testing.T, dsn string) (*App, *httptest.Server) {
	t.Helper()
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(func() {
		srv.Close()
		_ = app.Close()
	})
	return app, srv
}

// totp is RFC 6238 with SHA-1, 30 seconds and six digits, as identity/params.go sets.
func totp(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	return testkit.TOTP(t, secret, at)
}

// client is a person's or token's view of the core: testkit.Client's session, CSRF and
// bearer handling behind the short names these tests use.
type client struct {
	t      *testing.T
	base   string
	http   *http.Client
	csrf   string
	bearer string
}

func newClient(t *testing.T, base string) *client { return wrapClient(testkit.NewClient(t, base)) }

func wrapClient(k *testkit.Client) *client {
	return &client{t: k.T, base: k.Base, http: k.HTTP, csrf: k.CSRF, bearer: k.Bearer}
}

// kit is c as a testkit.Client; the cookie jar is shared.
func (c *client) kit() *testkit.Client {
	return &testkit.Client{T: c.t, Base: c.base, HTTP: c.http, CSRF: c.csrf, Bearer: c.bearer}
}

type resp struct {
	code int
	body string
	json map[string]any
	loc  string
}

func fromKit(r testkit.Resp) resp { return resp{code: r.Code, body: r.Body, json: r.JSON, loc: r.Loc} }

func (c *client) do(method, path string, body any, hdr ...string) resp {
	c.t.Helper()
	return fromKit(c.kit().Do(method, path, body, hdr...))
}

func (c *client) must(code int, method, path string, body any) resp {
	c.t.Helper()
	return fromKit(c.kit().Must(code, method, path, body))
}

func str(t *testing.T, m map[string]any, keys ...string) string {
	t.Helper()
	return testkit.Str(t, m, keys...)
}

const adminPassword = testkit.AdminPassword

// firstRun drives setup over HTTP and returns the signed-in admin.
func firstRun(t *testing.T, base string) *client {
	t.Helper()
	return wrapClient(testkit.FirstRun(t, base))
}

// requireTOTPFor turns two-factor on for roles through the settings API, as an admin would.
func requireTOTPFor(t *testing.T, admin *client, roles ...domain.Role) {
	t.Helper()
	for _, role := range roles {
		admin.must(http.StatusOK, "PATCH", "/api/v1/settings/security.totp_required."+string(role), map[string]any{"value": true})
	}
}

// enrollUser creates a user through the identity service and signs it in over HTTP.
func enrollUser(t *testing.T, app *App, base string, admin *client, name, email string, roles ...domain.Role) (*client, domain.ID) {
	t.Helper()
	c, id := testkit.EnrollUser(t, app.Identity, base, admin.kit(), name, email, "", roles...)
	return wrapClient(c), id
}

func toolName(t *testing.T, method, path string) string {
	t.Helper()
	tools, err := loadTools(api.MCPTools)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range tools {
		if tl.Method == method && tl.Path == path {
			return tl.Name
		}
	}
	t.Fatalf("no tool for %s %s", method, path)
	return ""
}

func mcpCall(c *client, name string, args map[string]any) resp {
	return c.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
}

// TestFirstRunGate is AC-001 on the composed core: a fresh database serves only setup,
// setup runs once, and the install is ready once the firm and first admin are stored;
// two-factor is optional and applies only to roles an admin turns it on for.
func TestFirstRunGate(t *testing.T) {
	app, srv := start(t, testDSN(t))
	anon := newClient(t, srv.URL)
	if r := anon.must(http.StatusOK, "GET", "/api/v1/setup", nil); r.json["ready"] != false {
		t.Fatal(r.body)
	}
	if r := anon.do("GET", "/api/v1/matters", nil); r.code != http.StatusConflict || !strings.Contains(r.body, "setup_required") {
		t.Fatalf("API before setup: %d %s", r.code, r.body)
	}
	if r := anon.do("GET", "/practice/matters", nil); r.code != http.StatusSeeOther || r.loc != "/setup" {
		t.Fatalf("screen before setup: %d %q", r.code, r.loc)
	}
	if r := anon.must(http.StatusOK, "GET", "/setup", nil); !strings.Contains(r.body, `name="firm_name"`) {
		t.Fatal("setup form missing")
	}
	if r := anon.must(http.StatusOK, "GET", "/healthz", nil); r.json["status"] != "ok" {
		t.Fatal(r.body)
	}
	bad := anon.do("POST", "/api/v1/setup", map[string]string{"setup_code": testkit.SetupCode(t), "firm_name": "X", "time_zone": "America/Chicago", "admin_name": "A", "admin_email": "a@firm.example", "password": "short", "backup_passphrase": "short"})
	if bad.code != http.StatusBadRequest {
		t.Fatalf("short password: %d %s", bad.code, bad.body)
	}
	admin := firstRun(t, srv.URL)
	if r := anon.must(http.StatusOK, "GET", "/api/v1/setup", nil); r.json["ready"] != true {
		t.Fatal(r.body)
	}
	again := anon.do("POST", "/api/v1/setup", map[string]string{"firm_name": "Other", "time_zone": "America/Chicago", "admin_name": "Mallory", "admin_email": "m@firm.example", "password": adminPassword, "backup_passphrase": "synthetic-backup-passphrase"})
	if again.code != http.StatusConflict {
		t.Fatalf("second setup: %d %s", again.code, again.body)
	}
	if r := anon.do("GET", "/api/v1/matters", nil); r.code != http.StatusUnauthorized {
		t.Fatalf("anonymous API after setup: %d", r.code)
	}
	if r := admin.must(http.StatusOK, "GET", "/api/v1/me", nil); str(t, r.json, "email") != "avery@firm.example" {
		t.Fatal(r.body)
	}
	if r := admin.must(http.StatusOK, "GET", "/practice/matters", nil); !strings.Contains(r.body, "Matters") {
		t.Fatal("matters screen did not render")
	}
	// An admin can require two-factor for any role, admin included. A staff user then
	// enrolls at sign-in before a session opens.
	requireTOTPFor(t, admin, domain.RoleStaff)
	staff, _ := enrollUser(t, app, srv.URL, admin, "Sam", "sam@firm.example", domain.RoleStaff)
	if r := staff.must(http.StatusOK, "GET", "/api/v1/me", nil); str(t, r.json, "email") != "sam@firm.example" {
		t.Fatal(r.body)
	}
	again2 := newClient(t, srv.URL)
	if r := again2.must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{"email": "sam@firm.example", "password": "synthetic-password-Sam"}); str(t, r.json, "status") != "totp_required" {
		t.Fatal("staff two-factor was turned on, so sign-in asks for a code:", r.body)
	}
	// A role left at the default signs in with a password only.
	atty := newClient(t, srv.URL)
	if _, err := enrollUserNoTOTP(t, app, srv.URL, admin, atty, "Ann", "ann@firm.example", domain.RoleAttorney); err != nil {
		t.Fatal(err)
	}
}

// enrollUserNoTOTP creates a user and checks that a password alone opens a session.
func enrollUserNoTOTP(t *testing.T, app *App, base string, admin, c *client, name, email string, roles ...domain.Role) (domain.ID, error) {
	t.Helper()
	ctx := context.Background()
	u, _ := url.Parse(base)
	var session string
	for _, ck := range admin.http.Jar.Cookies(u) {
		if ck.Name == sessionCookie {
			session = ck.Value
		}
	}
	caller, err := app.Identity.Authenticate(ctx, identity.Presented{SessionToken: session})
	if err != nil {
		return "", err
	}
	user, err := app.Identity.CreateUser(ctx, caller, identity.NewUser{Name: name, Email: email, Password: "synthetic-password-" + name, Roles: roles})
	if err != nil {
		return "", err
	}
	login := c.must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": "synthetic-password-" + name})
	if str(t, login.json, "status") != "authenticated" {
		t.Fatal("a role left at the default signs in with a password only:", login.body)
	}
	return user.ID, nil
}

// TestBrowserSetupSignsIn is the default path: create the sign-in, land on the setup page
// already signed in, and from then on sign in with email and password to Home.
func TestBrowserSetupSignsIn(t *testing.T) {
	_, srv := start(t, testDSN(t))
	b := newClient(t, srv.URL)
	r := b.do("POST", "/setup", url.Values{"setup_code": {testkit.SetupCode(t)}, "firm_name": {"Form Firm"}, "time_zone": {"America/Chicago"}, "admin_name": {"Fran Form"},
		"admin_email": {"fran@firm.example"}, "password": {adminPassword}, "backup_passphrase": {"synthetic-backup-passphrase"}})
	if r.code != http.StatusSeeOther || r.loc != "/admin/setup" {
		t.Fatalf("after setup: %d %q %s", r.code, r.loc, r.body)
	}
	if r := b.do("GET", "/practice/matters", nil); r.code != http.StatusOK {
		t.Fatalf("signed-in browser: %d", r.code)
	}
	if r := b.do("GET", "/setup", nil); r.code != http.StatusSeeOther || r.loc != "/login" {
		t.Fatalf("setup is still open: %d %q", r.code, r.loc)
	}
}

// TestBrowserSetupAndSignIn drives the HTML forms on an install that requires two-factor:
// setup, enrollment, and a later sign-in.
func TestBrowserSetupAndSignIn(t *testing.T) {
	app, srv := start(t, testDSN(t))
	boss := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem}
	if _, err := app.Settings.Set(context.Background(), "security.totp_required.admin", "true", boss); err != nil {
		t.Fatal(err)
	}
	b := newClient(t, srv.URL)
	r := b.must(http.StatusOK, "POST", "/setup", url.Values{"setup_code": {testkit.SetupCode(t)}, "firm_name": {"Form Firm"}, "time_zone": {"America/Chicago"}, "admin_name": {"Fran Form"},
		"admin_email": {"fran@firm.example"}, "password": {adminPassword}, "backup_passphrase": {"synthetic-backup-passphrase"}})
	token := between(r.body, `name="enrollment_token" value="`, `"`)
	secret := between(r.body, "Enter this key in the app instead: <code>", "</code>")
	if token == "" || secret == "" {
		t.Fatal("enrollment page missing token or secret")
	}
	if !strings.Contains(r.body, "<svg ") || !strings.Contains(r.body, `aria-label="QR code for your authenticator app"`) {
		t.Fatal("enrollment page has no QR code")
	}
	if strings.Contains(r.body, "Skip two-factor") {
		t.Fatal("setup offers to skip two-factor that the install requires")
	}
	at := time.Now()
	done := b.must(http.StatusOK, "POST", "/setup/confirm", url.Values{"enrollment_token": {token}, "code": {totp(t, secret, at)}})
	if !strings.Contains(done.body, "Recovery codes") || !strings.Contains(done.body, `href="/admin/setup">Continue</a>`) {
		t.Fatal(done.body)
	}
	if r := b.do("GET", "/practice/matters", nil); r.code != http.StatusOK {
		t.Fatalf("signed-in browser: %d", r.code)
	}
	// A settings form without the CSRF token is refused; with it, it saves.
	if r := b.do("POST", "/admin/settings/practice.matter_page_size", url.Values{"value": {"30"}}); r.code != http.StatusForbidden {
		t.Fatalf("settings form without csrf: %d %s", r.code, r.body)
	}
	// The shell sends the sign-out by fetch: the redirect comes back as an address.
	if r := b.do("POST", "/logout", url.Values{"csrf": {csrfFrom(t, b)}}, "Togavsu-Save", "1"); r.code != http.StatusNoContent || r.loc != "" {
		t.Fatalf("sign-out sent by fetch: %d %q", r.code, r.loc)
	}
	if r := b.do("GET", "/practice/matters", nil); r.code != http.StatusSeeOther || r.loc != "/login" {
		t.Fatalf("signed out browser on a screen: %d %q", r.code, r.loc)
	}
	// Sign in again with a code from the next step, so the setup code is not replayed.
	login := b.must(http.StatusOK, "POST", "/login", url.Values{"email": {"fran@firm.example"}, "password": {adminPassword}})
	totpToken := between(login.body, `name="totp_token" value="`, `"`)
	if totpToken == "" {
		t.Fatal("no totp step", login.body)
	}
	wrong := b.do("POST", "/login/totp", url.Values{"totp_token": {totpToken}, "code": {"000000"}})
	if wrong.code < 400 {
		t.Fatalf("wrong code: %d", wrong.code)
	}
	login = b.must(http.StatusOK, "POST", "/login", url.Values{"email": {"fran@firm.example"}, "password": {adminPassword}})
	totpToken = between(login.body, `name="totp_token" value="`, `"`)
	ok := b.do("POST", "/login/totp", url.Values{"totp_token": {totpToken}, "code": {totp(t, secret, at.Add(30*time.Second))}})
	// This admin never opened the setup page, so signing in still leads to it.
	if ok.code != http.StatusSeeOther || ok.loc != dashboard.FirstSetupPath {
		t.Fatalf("totp sign-in: %d %q %s", ok.code, ok.loc, ok.body)
	}
	// Since integrate-extensions the admin page (internal/dashboard) owns settings: the
	// old /admin/settings address sends the browser there.
	if r := b.do("GET", "/admin/settings", nil); r.code != http.StatusSeeOther || !strings.HasPrefix(r.loc, "/admin?tab=") {
		t.Fatalf("GET /admin/settings: %d %q", r.code, r.loc)
	}
	if r := b.must(http.StatusOK, "GET", "/admin?tab=firm", nil); !strings.Contains(r.body, `<article id="s-firm.`) {
		t.Fatal("settings tab did not render")
	}
}

func between(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	j := strings.Index(s, b)
	if j < 0 {
		return ""
	}
	return s[:j]
}

func csrfFrom(t *testing.T, c *client) string {
	u, _ := url.Parse(c.base)
	for _, ck := range c.http.Jar.Cookies(u) {
		if ck.Name == "togavsu_practice_csrf" {
			return ck.Value
		}
	}
	t.Fatal("no csrf cookie")
	return ""
}

// TestRolesAuditAndRestart covers AC-003, AC-004, AC-018 (audit) and AC-024 on the
// composed core over real Postgres, then restarts the core on the same database.
func TestRolesAuditAndRestart(t *testing.T) {
	dsn := testDSN(t)
	app, srv := start(t, dsn)
	admin := firstRun(t, srv.URL)
	staff, staffID := enrollUser(t, app, srv.URL, admin, "Sam Staff", "sam@firm.example", domain.RoleStaff)
	acct, _ := enrollUser(t, app, srv.URL, admin, "Ari Accountant", "ari@firm.example", domain.RoleAccountant)
	me := admin.must(http.StatusOK, "GET", "/api/v1/me", nil)
	adminID := str(t, me.json, "id")

	// CSRF: a cookie write without the token is refused before the service runs.
	noCSRF := admin.do("POST", "/api/v1/practice-areas", map[string]any{"name": "Probate", "stages": []string{"Intake"}}, "X-CSRF-Token", "")
	if noCSRF.code != http.StatusForbidden {
		t.Fatalf("write without csrf: %d %s", noCSRF.code, noCSRF.body)
	}
	area := admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Probate", "stages": []string{"Intake"}})
	areaID := str(t, area.json, "id")
	open := admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Open Estate of Rivera", "practice_area_id": areaID, "billing_type": "hourly"})
	second := admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Second Estate of Quist", "practice_area_id": areaID, "billing_type": "hourly"})
	openID, secondID := str(t, open.json, "id"), str(t, second.json, "id")
	secondNumber := str(t, second.json, "number")
	admin.must(http.StatusOK, "PATCH", "/api/v1/matters/"+secondID, map[string]any{"name": "Second Estate of Quist II"})

	// AC-003: every firm user reaches every matter on every surface.
	shown := func(c *client, who string) {
		t.Helper()
		for _, path := range []string{
			"/api/v1/matters", "/api/v1/search?q=Quist", "/api/v1/search?q=" + url.QueryEscape(secondNumber) + "&scope=matters",
			"/api/v1/reports/matters", "/api/v1/widgets/my-open-matters", "/practice/matters", "/practice/search?q=Quist",
		} {
			if r := c.do("GET", path, nil); r.code >= 500 {
				t.Fatalf("%s %s: %d %s", who, path, r.code, r.body)
			}
		}
		for _, path := range []string{"/api/v1/matters", "/api/v1/search?q=Quist"} {
			if r := c.must(http.StatusOK, "GET", path, nil); !strings.Contains(r.body, secondID) {
				t.Fatalf("%s does not see the second matter at %s: %s", who, path, r.body)
			}
		}
		for _, path := range []string{"/api/v1/matters/" + secondID, "/api/v1/matters/" + secondID + "/history", "/practice/matters/" + secondID} {
			c.must(http.StatusOK, "GET", path, nil)
		}
		call := mcpCall(c, toolName(t, "GET", "/api/v1/matters/{matter_id}"), map[string]any{"path": map[string]string{"matter_id": secondID}})
		if call.code != http.StatusOK || strings.Contains(call.body, `"isError":true`) || !strings.Contains(call.body, "Estate of Quist") {
			t.Fatalf("%s reading the second matter over MCP: %s", who, call.body)
		}
	}
	shown(staff, "staff")
	shown(admin, "admin")
	if r := staff.must(http.StatusOK, "GET", "/api/v1/matters", nil); !strings.Contains(r.body, openID) {
		t.Fatal("staff cannot see the open matter")
	}

	// AC-004 on the core: the accountant reads trust and billing reports and writes nothing.
	acct.must(http.StatusOK, "GET", "/api/v1/reports/trust-balances", nil)
	acct.must(http.StatusOK, "GET", "/api/v1/reports/ar-aging", nil)
	for _, w := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Acct", "family_name": "Write"}},
		{"POST", "/api/v1/matters", map[string]any{"name": "Acct matter", "practice_area_id": areaID, "billing_type": "hourly"}},
		{"PATCH", "/api/v1/matters/" + openID, map[string]any{"name": "renamed"}},
		{"POST", "/api/v1/practice-areas", map[string]any{"name": "Acct area"}},
		{"PATCH", "/api/v1/settings/practice.matter_page_size", map[string]any{"value": 10}},
	} {
		if r := acct.do(w.method, w.path, w.body); r.code != http.StatusForbidden {
			t.Fatalf("accountant %s %s: %d %s", w.method, w.path, r.code, r.body)
		}
	}

	// AC-024: the edit history shows old and new values.
	hist := staff.must(http.StatusOK, "GET", "/api/v1/matters/"+secondID+"/history", nil)
	if !strings.Contains(hist.body, "Second Estate of Quist II") || !strings.Contains(hist.body, `Second Estate of Quist"`) {
		t.Fatalf("history lacks old and new names: %s", hist.body)
	}

	// AC-018 (audit half): every write is in audit_log with actor and source.
	logRows := admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=matter&entity_id="+secondID, nil)
	rows, _ := logRows.json["data"].([]any)
	if len(rows) == 0 {
		t.Fatal("no audit rows for the matter", logRows.body)
	}
	for _, raw := range rows {
		row := raw.(map[string]any)
		if row["actor_id"] != adminID || row["source"] != "ui" {
			t.Fatalf("audit row without actor or source: %v", row)
		}
	}
	if r := staff.do("GET", "/api/v1/audit-log", nil); r.code != http.StatusForbidden {
		t.Fatalf("staff read the audit log: %d", r.code)
	}
	var ledger int
	if err := app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity_id = $1`, secondID).Scan(&ledger); err != nil || ledger != len(rows) {
		t.Fatal(err, ledger, len(rows))
	}

	// Every admin gets every matter's audit rows, its party contact's and its note's, by
	// API and MCP. Staff cannot read the audit log at all.
	heir := admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Zebulon", "family_name": "Hiddenheir"})
	heirID := str(t, heir.json, "id")
	admin.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": secondID, "contact_id": heirID, "role": "client"})
	admin.must(http.StatusCreated, "POST", "/api/v1/notes", map[string]any{"matter_id": secondID, "title": "Second memo", "body": "second-note-body-7e1"})
	other, _ := enrollUser(t, app, srv.URL, admin, "Otto Other", "otto@firm.example", domain.RoleAdmin)
	auditShown := func(c *client, who string) {
		t.Helper()
		auditTool := toolName(t, "GET", "/api/v1/audit-log")
		var bodies []string
		for _, q := range []string{"?limit=200", "?entity_type=matter", "?entity_type=matter&entity_id=" + secondID, "?entity_type=contact&entity_id=" + heirID, "?entity_type=note", "?entity_type=matter_party"} {
			bodies = append(bodies, c.must(http.StatusOK, "GET", "/api/v1/audit-log"+q, nil).body)
		}
		for _, q := range []map[string]any{{"limit": 200}, {"entity_type": "matter", "entity_id": secondID}, {"entity_type": "contact", "entity_id": heirID}} {
			call := mcpCall(c, auditTool, map[string]any{"query": q})
			if call.code != http.StatusOK || strings.Contains(call.body, `"isError":true`) {
				t.Fatalf("%s audit log over MCP: %d %s", who, call.code, call.body)
			}
			bodies = append(bodies, call.body)
		}
		all := strings.Join(bodies, "\n")
		for _, want := range []string{secondID, heirID, "Estate of Quist", "Zebulon", "Second memo"} {
			if !strings.Contains(all, want) {
				t.Fatalf("%s lost %q from the audit log", who, want)
			}
		}
		if !strings.Contains(bodies[0], openID) || !strings.Contains(bodies[0], "Open Estate of Rivera") || !strings.Contains(bodies[6], openID) {
			t.Fatalf("%s lost readable audit rows: %s", who, bodies[0])
		}
	}
	auditShown(other, "admin")
	for _, want := range []string{secondID, heirID, "Second memo"} {
		if r := admin.must(http.StatusOK, "GET", "/api/v1/audit-log?limit=200", nil); !strings.Contains(r.body, want) {
			t.Fatalf("the first admin lost audit row %q", want)
		}
	}

	// Restart on the same database: records and sessions survive.
	app2, srv2 := start(t, dsn)
	_ = app2
	for _, c := range []*client{admin, staff, other} {
		c.base = srv2.URL
		u1, _ := url.Parse(srv.URL)
		u2, _ := url.Parse(srv2.URL)
		c.http.Jar.SetCookies(u2, c.http.Jar.Cookies(u1))
	}
	if r := admin.must(http.StatusOK, "GET", "/api/v1/matters/"+secondID, nil); !strings.Contains(r.body, "Quist II") {
		t.Fatal("matter lost on restart")
	}
	shown(staff, "staff after restart")
	auditShown(other, "admin after restart")
	_ = staffID
}

// TestBearerScopesMCPAndSettings covers AC-002 (API and MCP reach the same operations),
// bearer scope enforcement, and AC-029 (a setting change applies on the next request,
// is logged with old and new values, and resets).
func TestBearerScopesMCPAndSettings(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	area := admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Family", "stages": []string{"Intake"}})
	areaID := str(t, area.json, "id")
	admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Token visible matter", "practice_area_id": areaID, "billing_type": "hourly"})

	issued := admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "reader", "scopes": []string{"matters:read"}})
	reader := newClient(t, srv.URL)
	reader.bearer = str(t, issued.json, "secret")
	if r := reader.must(http.StatusOK, "GET", "/api/v1/matters", nil); !strings.Contains(r.body, "Token visible matter") {
		t.Fatal(r.body)
	}
	if r := reader.do("POST", "/api/v1/matters", map[string]any{"name": "nope", "practice_area_id": areaID, "billing_type": "hourly"}); r.code != http.StatusForbidden {
		t.Fatalf("read token wrote: %d %s", r.code, r.body)
	}
	if r := reader.do("GET", "/api/v1/contacts", nil); r.code != http.StatusForbidden {
		t.Fatalf("matters token read contacts: %d", r.code)
	}
	if r := reader.do("GET", "/practice/matters", nil); r.code != http.StatusForbidden || strings.Contains(r.body, "Token visible matter") {
		t.Fatalf("token reached an uncontracted route: %d", r.code)
	}
	bogus := newClient(t, srv.URL)
	bogus.bearer = "not-a-token"
	if r := bogus.do("GET", "/api/v1/matters", nil); r.code != http.StatusUnauthorized {
		t.Fatalf("bogus token: %d", r.code)
	}

	writer := newClient(t, srv.URL)
	w := admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "writer", "scopes": []string{"contacts:write", "contacts:read"}})
	writer.bearer = str(t, w.json, "secret")
	created := writer.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Tara", "family_name": "Token"})
	contactID := str(t, created.json, "id")
	logRows := admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=contact&entity_id="+contactID, nil)
	if !strings.Contains(logRows.body, `"source":"api_token"`) {
		t.Fatalf("token write not audited as api_token: %s", logRows.body)
	}

	// MCP: initialize, list, and call the same operations under the same checks.
	init := reader.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if str(t, init.json, "result", "serverInfo", "name") != "togavsu" {
		t.Fatal(init.body)
	}
	list := reader.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	listMatters := toolName(t, "GET", "/api/v1/matters")
	// Files are mounted since phase 4; the ui's widgets and the module routes since
	// integrate-extensions.
	if !strings.Contains(list.body, `"name":"`+listMatters+`"`) || !strings.Contains(list.body, `"name":"`+toolName(t, "GET", "/api/v1/files")+`"`) ||
		!strings.Contains(list.body, `"name":"`+toolName(t, "GET", "/api/v1/widgets/module-alerts")+`"`) ||
		!strings.Contains(list.body, `"name":"`+toolName(t, "GET", "/api/v1/modules")+`"`) {
		t.Fatal("tools/list does not reflect the mounted routes")
	}
	call := mcpCall(reader, listMatters, map[string]any{})
	if !strings.Contains(call.body, "Token visible matter") || strings.Contains(call.body, `"isError":true`) {
		t.Fatal(call.body)
	}
	denied := mcpCall(reader, toolName(t, "POST", "/api/v1/matters"), map[string]any{"body": map[string]any{"name": "mcp", "practice_area_id": areaID, "billing_type": "hourly"}})
	if !strings.Contains(denied.body, `"isError":true`) || !strings.Contains(denied.body, "scope") {
		t.Fatalf("MCP write without scope: %s", denied.body)
	}
	viaMCP := mcpCall(admin, toolName(t, "POST", "/api/v1/matters"), map[string]any{"body": map[string]any{"name": "Created over MCP", "practice_area_id": areaID, "billing_type": "hourly"}})
	if strings.Contains(viaMCP.body, `"isError":true`) {
		t.Fatalf("admin MCP write: %s", viaMCP.body)
	}
	if r := admin.must(http.StatusOK, "GET", "/api/v1/matters", nil); !strings.Contains(r.body, "Created over MCP") {
		t.Fatal("MCP write not visible through the API")
	}
	if r := newClient(t, srv.URL).do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"}); r.code != http.StatusUnauthorized {
		t.Fatalf("anonymous MCP: %d", r.code)
	}
	if r := admin.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/list"}, "X-CSRF-Token", ""); r.code != http.StatusForbidden {
		t.Fatalf("cookie MCP without csrf: %d", r.code)
	}

	t.Run("decision model settings require an administrator on every surface", func(t *testing.T) {
		const key = "doctender.laya_url"
		const endpoint = "http://laya-decision:8000"
		staff, _ := enrollUser(t, app, srv.URL, admin, "Taylor", "taylor@firm.example", domain.RoleStaff)
		staff.must(http.StatusOK, "GET", "/api/v1/me", nil)
		tool := toolName(t, "PATCH", "/api/v1/settings/{setting_key}")
		for setting, value := range map[string]string{key: endpoint, "ai.categorizing_model": "chosen-category-model"} {
			path := "/api/v1/settings/" + setting
			before := admin.must(http.StatusOK, "GET", path, nil).json["value"]
			req := map[string]any{"value": value}
			mcpArgs := map[string]any{"path": map[string]any{"setting_key": setting}, "body": req}
			form := url.Values{"value": {value}}
			tab := settings.TabAI
			if setting == key {
				tab = settings.TabDocTender
			}
			bulkForm := url.Values{"tab": {tab}, "keys": {setting}, setting + ":value": {value}}
			staff.must(http.StatusForbidden, "POST", "/admin/settings", bulkForm)
			// The dashboard's single-setting form reports denial through its error redirect,
			// unlike the REST endpoint, which returns a JSON 403.
			deniedForm := staff.must(http.StatusSeeOther, "POST", "/admin/settings/"+setting, form)
			target, err := url.Parse(deniedForm.loc)
			if err != nil || target.Path != "/admin" || target.Query().Get("error") != domain.ReasonRole {
				t.Fatalf("non-admin form did not report a role denial: %q", deniedForm.loc)
			}
			if r := staff.must(http.StatusForbidden, "PATCH", path, req); r.json["code"] != domain.CodeForbidden {
				t.Fatalf("non-admin REST update did not report a role denial: %s", r.body)
			}
			if denied := mcpCall(staff, tool, mcpArgs); !strings.Contains(denied.body, `"isError":true`) || !strings.Contains(denied.body, "forbidden") {
				t.Fatalf("non-admin MCP update of %s: %s", setting, denied.body)
			}
			if r := admin.must(http.StatusOK, "GET", path, nil); r.json["value"] != before {
				t.Fatalf("unauthorized setting change: %s", r.body)
			}
			if then := mcpCall(admin, tool, mcpArgs); strings.Contains(then.body, `"isError":true`) {
				t.Fatalf("admin MCP update of %s: %s", setting, then.body)
			}
			if r := admin.must(http.StatusOK, "GET", path, nil); r.json["value"] != value {
				t.Fatalf("admin decision setting not saved: %s", r.body)
			}
			admin.must(http.StatusOK, "POST", path+"/reset", nil)
			admin.must(http.StatusSeeOther, "POST", "/admin/settings", bulkForm)
			if r := admin.must(http.StatusOK, "GET", path, nil); r.json["value"] != value {
				t.Fatalf("admin UI decision setting not saved: %s", r.body)
			}
			admin.must(http.StatusOK, "POST", path+"/reset", nil)
		}
		if r := admin.must(http.StatusOK, "GET", "/api/v1/settings/"+key, nil); r.json["value"] != "" || r.json["default"] != "" {
			t.Fatalf("new install or reset should not opt in to the decision service: %s", r.body)
		}
	})

	// AC-029: the rate limit setting takes effect on the next request, is logged, and resets.
	key := "security.api_rate_per_minute"
	before := admin.must(http.StatusOK, "GET", "/api/v1/settings/"+key, nil)
	def := before.json["default"]
	if bad := admin.do("PATCH", "/api/v1/settings/"+key, map[string]any{"value": "lots"}); bad.code != http.StatusBadRequest {
		t.Fatalf("invalid setting value: %d %s", bad.code, bad.body)
	}
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": 1})
	fresh := newClient(t, srv.URL)
	fresh.bearer = reader.bearer
	statuses := []int{fresh.do("GET", "/api/v1/matters", nil).code, fresh.do("GET", "/api/v1/matters", nil).code}
	if statuses[1] != http.StatusTooManyRequests {
		t.Fatalf("rate limit 1 not applied on the next request: %v", statuses)
	}
	changes := admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=setting", nil)
	if !strings.Contains(changes.body, fmt.Sprintf(`"old_value":"%v"`, def)) || !strings.Contains(changes.body, `"new_value":"1"`) {
		t.Fatalf("setting change not logged with old and new values: %s", changes.body)
	}
	reset := admin.must(http.StatusOK, "POST", "/api/v1/settings/"+key+"/reset", nil)
	if reset.json["value"] != def || reset.json["configured"] != false {
		t.Fatalf("reset did not restore the default: %s", reset.body)
	}
	if r := admin.do("PATCH", "/api/v1/settings/no.such.key", map[string]any{"value": 1}); r.code != http.StatusNotFound {
		t.Fatalf("unknown setting: %d %s", r.code, r.body)
	}
	_ = app
}
