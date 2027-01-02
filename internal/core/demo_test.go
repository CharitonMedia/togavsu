//go:build demo

package core

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
)

func demoRequest(a *App, method, path, body string, cookies []*http.Cookie, csrf string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "8.8.8.8:51000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}
func TestPublicDemoProduct(t *testing.T) {
	a := sampleApp(t)
	setupSample(t, a)
	ctx := context.Background()
	if _, err := a.LoadSampleFirm(ctx); err != nil {
		t.Fatal(err)
	}
	var adminCookies, clientCookies []*http.Cookie
	var adminCSRF, clientCSRF string
	for _, role := range []string{"Admin", "Attorney", "Staff", "Accountant", "Client"} {
		w := demoRequest(a, "POST", "/demo/sign-in/"+role, "", nil, "")
		want := "/home"
		if role == "Accountant" {
			want = "/billing/invoices"
		}
		if role == "Client" {
			want = "/portal"
		}
		if w.Code != 303 || w.Header().Get("Location") != want {
			t.Fatalf("%s %d %s %s", role, w.Code, w.Header().Get("Location"), w.Body.String())
		}
		cookies := w.Result().Cookies()
		var raw, csrf string
		for _, c := range cookies {
			if c.Name == sessionCookie {
				raw = c.Value
			} else {
				csrf = c.Value
			}
		}
		if _, err := a.Identity.Authenticate(ctx, identity.Presented{SessionToken: raw, Write: true, CSRF: csrf}); err != nil {
			t.Fatal(role, err)
		}
		page := demoRequest(a, "GET", want, "", cookies, "")
		if page.Code != 200 || !strings.Contains(page.Body.String(), "Public demo.") {
			t.Fatalf("%s landing %d %s", role, page.Code, page.Body.String())
		}
		for _, path := range []string{"/", "/home"} { // the brand link and sign-out Cancel
			w := demoRequest(a, "GET", path, "", cookies, "")
			loc := w.Header().Get("Location")
			if role == "Client" && (w.Code != 303 || loc != "/portal") {
				t.Fatalf("client GET %s: %d %s", path, w.Code, loc)
			}
			if role != "Client" && (w.Code == 404 || loc == "/portal") {
				t.Fatalf("%s GET %s: %d %s", role, path, w.Code, loc)
			}
		}
		if role == "Admin" {
			adminCookies, adminCSRF = cookies, csrf
		}
		if role == "Client" {
			clientCookies = cookies
			clientCSRF = csrf
		}
	}
	for _, path := range []string{"/login", "/admin?tab=security", "/practice/matters", "/portal", "/unknown-page"} {
		cookies := adminCookies
		if path == "/portal" {
			cookies = clientCookies
		}
		w := demoRequest(a, "GET", path, "", cookies, "")
		// API-style 404s remain JSON; every HTML response carries the banner.
		if strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") && (!strings.Contains(w.Body.String(), "Public demo.") || !strings.Contains(w.Body.String(), "Next reset:")) {
			t.Fatal(path, w.Body.String())
		}
	}
	login := demoRequest(a, "GET", "/login", "", nil, "").Body.String()
	for _, role := range []string{"Admin", "Attorney", "Staff", "Accountant", "Client"} {
		if !strings.Contains(login, "/demo/sign-in/"+role) {
			t.Fatal("missing role button", role)
		}
	}
	if !strings.Contains(login, html.EscapeString(demoSignInPrompt)) || !strings.Contains(login, `action="/login"`) || !strings.Contains(login, "Username") {
		t.Fatal("demo sign-in page must print the Demo login above the sign-in form:", login)
	}
	if !strings.Contains(demoRequest(a, "GET", "/admin?tab=security", "", adminCookies, "").Body.String(), demo.Locked) {
		t.Fatal("locked setting UI missing")
	}
	if w := demoRequest(a, "PATCH", "/api/v1/settings/firm.name", `{"value":"Fictional visitor firm"}`, adminCookies, adminCSRF); w.Code != 200 {
		t.Fatal("ordinary settings locked", w.Code, w.Body.String())
	}
	for _, key := range []string{"security.password_optional", "backups.passphrase", "mail.smtp_host", "payments.processor", "lawpay.api_url", "ai.openai_api_key", "modules.marketplace_address", "updates.paused", "api.webhook_attempts", "editor.max_runs", "editor.run_timeout", "editor.run_memory_bytes"} {
		w := demoRequest(a, "PATCH", "/api/v1/settings/"+key, `{"value":"anything"}`, adminCookies, adminCSRF)
		if w.Code != 403 || !strings.Contains(w.Body.String(), demo.Locked) {
			t.Fatal("unlocked", key, w.Code, w.Body.String())
		}
	}
	rpc := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"updateSetting","arguments":{"path":{"setting_key":"security.password_optional"},"body":{"value":false}}}}`
	// Use the contract's actual MCP name and input structure.
	var params map[string]any
	_ = json.Unmarshal([]byte(rpc), &params)
	params["params"].(map[string]any)["name"] = toolName(t, "PATCH", "/api/v1/settings/{setting_key}")
	raw, _ := json.Marshal(params)
	w := demoRequest(a, "POST", "/mcp", string(raw), adminCookies, adminCSRF)
	if !strings.Contains(w.Body.String(), demo.Locked) {
		t.Fatal("MCP bypassed settings lock", w.Body.String())
	}
	var session string
	for _, cookie := range adminCookies {
		if cookie.Name == sessionCookie {
			session = cookie.Value
		}
	}
	admin, err := a.Identity.Authenticate(ctx, identity.Presented{SessionToken: session})
	if err != nil {
		t.Fatal(err)
	}
	token, err := a.Identity.IssueToken(ctx, admin, identity.Issue{Name: "Fictional demo agent", UserID: admin.Principal.UserID, Scopes: []string{"settings:write", "settings:read"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("PATCH", "/api/v1/settings/security.password_optional", strings.NewReader(`{"value":false}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token.Secret)
	denied := httptest.NewRecorder()
	a.Handler().ServeHTTP(denied, req)
	if denied.Code != 403 || !strings.Contains(denied.Body.String(), demo.Locked) {
		t.Fatal("API token bypass", denied.Code, denied.Body.String())
	}

	for _, path := range []string{"/api/v1/ai/providers/openai/check", "/api/v1/modules", "/api/v1/updates", "/api/v1/webhook-deliveries", "/api/v1/backups", "/api/v1/trusted-signing-keys", "/api/v1/domain-handlers/calendar", "/api/v1/storage-backends"} {
		w := demoRequest(a, "POST", path, `{}`, adminCookies, adminCSRF)
		if w.Code != 403 || !strings.Contains(w.Body.String(), demo.Unavailable) {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	if w := demoRequest(a, "POST", "/hooks/lawpay?token=anything", `{}`, nil, ""); w.Code != 404 {
		t.Fatal("LawPay webhook exposed", w.Code)
	}
	health := demoRequest(a, "GET", "/api/v1/health", "", nil, "")
	if !strings.Contains(health.Body.String(), `"demo":true`) {
		t.Fatal(health.Body.String())
	}
	// Server-side chunked uploads and direct/editor writes share the fixed cap.
	if _, err := a.Files.CreateUpload(ctx, systemPrincipal(), files.UploadRequest{FileName: "too-big.txt", SizeBytes: demo.MaxUploadBytes + 1}); err == nil || !strings.Contains(err.Error(), "largest upload") {
		t.Fatal("resumable cap bypassed")
	}
	if _, err := a.Files.Create(ctx, systemPrincipal(), files.NewFile{Name: "too-big.txt", Library: true}, strings.NewReader(""), demo.MaxUploadBytes+1); err == nil || !strings.Contains(err.Error(), "largest file") {
		t.Fatal("direct cap bypassed")
	}
	var userCookie string
	for _, c := range clientCookies {
		if c.Name == sessionCookie {
			userCookie = c.Value
		}
	}
	caller, err := a.Identity.Authenticate(ctx, identity.Presented{SessionToken: userCookie})
	if err != nil {
		t.Fatal(err)
	}
	// Find an allowed sample matter and open the actual payment screen.
	var matter string
	for _, m := range a.Store.Matters() {
		if v, err := a.Billing.MatterPayability(ctx, caller.Principal, m.ID); err == nil && v.Enabled {
			matter = string(m.ID)
			break
		}
	}
	if matter == "" {
		t.Fatal("sample client has no payable matter")
	}

	pay := demoRequest(a, "GET", "/portal/pay?matter_id="+matter, "", clientCookies, "")
	if pay.Code != 200 || !strings.Contains(pay.Body.String(), "Demo: no card is charged") || strings.Contains(pay.Body.String(), "AffiniPay") {
		t.Fatal(pay.Code, pay.Body.String())
	}
	// A client entering a payment still sees a restore coming.
	if !strings.Contains(pay.Body.String(), `id="restore-notice"`) || !strings.Contains(pay.Body.String(), `/ui/static/restore-notice.js`) {
		t.Fatal("the client payment page has no restore countdown", pay.Body.String())
	}
	init := demoRequest(a, "POST", "/api/v1/portal/pay/init", `{"purpose":"trust_deposit","matter_id":"`+matter+`"}`, clientCookies, clientCSRF)
	var initial map[string]any
	_ = json.Unmarshal(init.Body.Bytes(), &initial)
	if init.Code != 200 {
		t.Fatal("demo init", init.Code, init.Body.String())
	}
	charged := demoRequest(a, "POST", "/api/v1/portal/pay", `{"token_id":"demo-card","session_token":"`+initial["session_token"].(string)+`","amount_cents":3000}`, clientCookies, clientCSRF)
	if charged.Code != 200 || !strings.Contains(charged.Body.String(), "demo-charge-") {
		t.Fatal("demo charge", charged.Code, charged.Body.String())
	}
	var payment map[string]any
	_ = json.Unmarshal(charged.Body.Bytes(), &payment)
	if payment["payment_id"] == nil || payment["ledger_id"] == nil {
		t.Fatal("missing billing/trust record", charged.Body.String())
	}
	js := demoRequest(a, "GET", "/portal/pay/hostedfields.js", "", nil, "").Body.String()
	if strings.Contains(js, "createElement") || strings.Contains(js, "AffiniPay") {
		t.Fatal("third-party payment script")
	}
}
func TestPublicDemoBannerShellAndErrors(t *testing.T) {
	for _, body := range []string{"<!doctype html><html><body><main>Editor shell</main></body></html>", "<h1>Error</h1>"} {
		w := httptest.NewRecorder()
		dw := &demoHTMLWriter{ResponseWriter: w}
		dw.Header().Set("Content-Type", "text/html")
		dw.WriteHeader(404)
		_, _ = dw.Write([]byte(body))
		dw.finish(demoBanner(time.Date(2026, 12, 4, 18, 59, 0, 0, time.UTC), "America/Chicago"))
		if w.Code != 404 || !strings.Contains(w.Body.String(), "1:00 PM CST") || !strings.Contains(w.Body.String(), "America/Chicago") {
			t.Fatal(w.Body.String())
		}
	}
}
func TestPublicDemoBannerSkipsHTMXFragments(t *testing.T) {
	for _, tc := range []struct {
		body   string
		banner bool
	}{{`<li>Fictional match</li>`, false}, {`<!doctype html><html><body><main>Boosted page</main></body></html>`, true}} {
		w := httptest.NewRecorder()
		dw := &demoHTMLWriter{ResponseWriter: w, partial: true}
		dw.Header().Set("Content-Type", "text/html")
		_, _ = dw.Write([]byte(tc.body))
		dw.finish(demoBanner(time.Now(), "America/Chicago"))
		if strings.Contains(w.Body.String(), "public-demo-banner") != tc.banner {
			t.Fatal(tc.body, w.Body.String())
		}
	}
}
func TestPublicDemoBannerStyleIsSameOrigin(t *testing.T) {
	banner := string(demoBanner(time.Now(), "America/Chicago"))
	if strings.Contains(banner, "<style") || strings.Contains(banner, "style=") || !strings.Contains(banner, `href="`+demoBannerPath+`"`) {
		t.Fatal("banner styles must load from the core so style-src 'self' pages keep them", banner)
	}
	w := httptest.NewRecorder()
	(&App{}).demoSurface(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("GET", demoBannerPath, nil))
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") || !strings.Contains(w.Body.String(), "#public-demo-banner{position:fixed") {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
}
func TestPublicDemoHTMLDownloadsKeepBytes(t *testing.T) {
	w := httptest.NewRecorder()
	dw := &demoHTMLWriter{ResponseWriter: w}
	dw.Header().Set("Content-Type", "text/html")
	dw.Header().Set("Content-Disposition", `attachment; filename="fictional.html"`)
	const document = "<!doctype html><html><body>Fictional exhibit</body></html>"
	_, _ = dw.Write([]byte(document))
	dw.finish(demoBanner(time.Now(), "America/Chicago"))
	if w.Body.String() != document {
		t.Fatal("download bytes changed")
	}
}

func TestPublicDemoSystemMailCatcherAndHold(t *testing.T) {
	t.Setenv("TOGAVSU_DEMO_SMTP", "")
	m := &systemMailer{}
	msg := billing.Message{To: []string{"recipient@internet.invalid"}, Subject: "Demo invoice", Text: "Fictional invoice"}
	if err := m.Send(context.Background(), msg); err == nil || !strings.Contains(err.Error(), "not sent") {
		t.Fatal("mail falsely marked sent", err)
	}
	smtp := newFakeSMTP(t)
	t.Setenv("TOGAVSU_DEMO_SMTP", smtp.ln.Addr().String())
	if err := m.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if len(smtp.messages()) != 1 {
		t.Fatal("catcher did not receive system mail")
	}
}

func TestPublicDemoSupervisorNoticesHeldAndCaught(t *testing.T) {
	a := sampleApp(t)
	setupSample(t, a)
	a.supervisorMailOutbox = filepath.Join(t.TempDir(), "supervisor-mail.jsonl")
	outbox := supervisor.OpenOutbox(a.supervisorMailOutbox)
	if err := outbox.Notify(context.Background(), "Demo update failure", "Fictional notice"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOGAVSU_DEMO_SMTP", "")
	if n, err := a.drainSupervisorMail(context.Background()); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	rows, err := outbox.List()
	if err != nil || len(rows) != 1 {
		t.Fatal("unsent notice lost", rows, err)
	}
	smtp := newFakeSMTP(t)
	t.Setenv("TOGAVSU_DEMO_SMTP", smtp.ln.Addr().String())
	if n, err := a.drainSupervisorMail(context.Background()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	rows, err = outbox.List()
	if err != nil || len(rows) != 0 || len(smtp.messages()) != 1 {
		t.Fatal("notice delivery not acknowledged", rows, err)
	}
}

func TestPublicDemoCardFormBrowser(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
 (async()=>{for(const staff of [false,true]){
  const nodes={},requests=[];
  function element(id,value=''){return nodes[id]={value,disabled:false,textContent:'',handlers:{},addEventListener(n,fn){this.handlers[n]=fn;}};}
  const form=element('demo-pay-form');form.elements={csrf:{value:'fictional-csrf'}};
  form.dataset={staff:String(staff),matter:'fictional-matter',contact:'fictional-contact',replenishment:''};
  element('demo-pay-submit');element('demo-pay-result');element('demo-amount','12.34');element('demo-fee','standard_consultation');element('demo-fee-amount');
  const document={getElementById(id){assert.ok(nodes[id],'unexpected card-data read: '+id);return nodes[id];}};
  async function fetch(path,req){assert.ok(path.startsWith('/api/v1/'));requests.push({path,body:req&&JSON.parse(req.body)});return{ok:true,async json(){if(path.endsWith('/init'))return{session_token:'fictional-session'};if(path.endsWith('/hosted-fields'))return{fees:{standard_consultation:17500,emergency_consultation:50000}};return{ok:true,payment_id:'fictional-payment',lawpay_transaction_id:'demo-charge-fictional'};}};}
  vm.runInNewContext(process.argv[1],{document,fetch,crypto:require('node:crypto').webcrypto});
  await new Promise(setImmediate);assert.equal(nodes['demo-pay-submit'].disabled,false);
  await form.handlers.submit({preventDefault(){}});
  const charge=requests.find(r=>r.path===(staff?'/api/v1/operating/pay':'/api/v1/portal/pay'));
  assert.ok(charge);assert.deepEqual(charge.body,staff?{token_id:'demo-card',fee_type:'standard_consultation',matter_id:'fictional-matter',contact_id:'fictional-contact'}:{token_id:'demo-card',session_token:'fictional-session',amount_cents:1234});
  assert.match(nodes['demo-pay-result'].textContent,/No card was charged/);
 }})().catch(err=>{console.error(err);process.exitCode=1;});`
	if output, err := exec.Command("node", "-e", harness, demoPaymentJS).CombinedOutput(); err != nil {
		t.Fatalf("demo form: %v\n%s", err, output)
	}
}

func TestPublicDemoRestoreHoldOpens(t *testing.T) {
	h := newRestoreHold(&backups{secret: "supervisor-secret"})
	opened := false
	h.watch(time.Millisecond, func() { opened = true })
	if !opened || h.held.Load() {
		t.Fatal("a public demo core stayed held waiting on the supervisor")
	}
}

// The printed Demo/Demo login signs in as the sample firm's admin through the
// normal sign-in form, whatever the letter case, and the role buttons keep the
// other roles.
func TestPublicDemoPrintedLogin(t *testing.T) {
	a := sampleApp(t)
	setupSample(t, a)
	ctx := context.Background()
	if _, err := a.LoadSampleFirm(ctx); err != nil {
		t.Fatal(err)
	}
	post := func(form url.Values, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
		r.Host = "demo.example.test"
		r.RemoteAddr = "8.8.8.8:51000"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	for _, login := range [][2]string{{"Demo", "Demo"}, {"demo", "demo"}, {" Demo ", "DEMO"}} {
		w := post(url.Values{"email": {login[0]}, "password": {login[1]}}, map[string]string{"Sec-Fetch-Site": "same-origin"})
		if w.Code != 303 || w.Header().Get("Location") != "/home" {
			t.Fatalf("%q/%q: %d %s %s", login[0], login[1], w.Code, w.Header().Get("Location"), w.Body.String())
		}
		var raw, csrf string
		for _, c := range w.Result().Cookies() {
			if c.Name == sessionCookie {
				raw = c.Value
			} else {
				csrf = c.Value
			}
		}
		p, err := a.Identity.Authenticate(ctx, identity.Presented{SessionToken: raw, Write: true, CSRF: csrf})
		if err != nil || !p.Principal.HasRole(domain.RoleAdmin) {
			t.Fatalf("%q/%q: not the sample admin: %v %+v", login[0], login[1], err, p)
		}
	}
	if w := post(url.Values{"email": {"Demo"}, "password": {"wrong"}}, nil); w.Code == 303 {
		t.Fatal("Demo with the wrong password signed in")
	}
	if w := post(url.Values{"email": {"Demo"}, "password": {"Demo"}}, map[string]string{"Sec-Fetch-Site": "cross-site"}); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site Demo login: %d %s", w.Code, w.Body.String())
	}
}

func TestPublicDemoSignInRefusesCrossSitePosts(t *testing.T) {
	a := sampleApp(t)
	setupSample(t, a)
	if _, err := a.LoadSampleFirm(context.Background()); err != nil {
		t.Fatal(err)
	}
	post := func(headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/demo/sign-in/Admin", nil)
		r.Host = "demo.example.test"
		r.RemoteAddr = "8.8.8.8:51000"
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	for name, h := range map[string]map[string]string{
		"cross-site fetch":                  {"Sec-Fetch-Site": "cross-site"},
		"same-site fetch":                   {"Sec-Fetch-Site": "same-site"},
		"foreign origin":                    {"Origin": "https://attacker.example"},
		"null origin":                       {"Origin": "null"},
		"null origin, cross-site fetch":     {"Origin": "null", "Sec-Fetch-Site": "cross-site"},
		"null origin, same-site fetch":      {"Origin": "null", "Sec-Fetch-Site": "same-site"},
		"null origin, no site":              {"Origin": "null", "Sec-Fetch-Site": "none"},
		"foreign origin, same-origin fetch": {"Origin": "https://attacker.example", "Sec-Fetch-Site": "same-origin"},
	} {
		w := post(h)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), demo.Locked) {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		for _, c := range w.Result().Cookies() {
			if c.Name == sessionCookie && c.Value != "" {
				t.Fatalf("%s set a session", name)
			}
		}
	}
	for name, h := range map[string]map[string]string{
		"same origin": {"Sec-Fetch-Site": "same-origin", "Origin": "https://demo.example.test"},
		"no headers":  {},
	} {
		if w := post(h); w.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

// A browser takes the Origin of a form post from the page's own Referrer-Policy, so
// this reads the policy off the sign-in page and posts every role button and the
// printed login with the headers a browser would send from it.
func TestPublicDemoSignInFromBrowser(t *testing.T) {
	a := sampleApp(t)
	setupSample(t, a)
	if _, err := a.LoadSampleFirm(context.Background()); err != nil {
		t.Fatal(err)
	}
	send := func(r *http.Request) *httptest.ResponseRecorder {
		r.Host = "demo.example.test"
		r.RemoteAddr = "8.8.8.8:51000"
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	page := send(httptest.NewRequest("GET", "/login", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("sign-in page: %d %s", page.Code, page.Body.String())
	}
	origin := "https://demo.example.test"
	if page.Header().Get("Referrer-Policy") == "no-referrer" {
		origin = "null"
	}
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		return send(r)
	}
	for _, role := range []string{"Admin", "Attorney", "Staff", "Accountant", "Client"} {
		path := "/demo/sign-in/" + role
		if !strings.Contains(page.Body.String(), path) {
			t.Fatalf("the sign-in page has no %s button", role)
		}
		if w := post(path, ""); w.Code != http.StatusSeeOther {
			t.Fatalf("%s button: %d %s", role, w.Code, w.Body.String())
		}
	}
	if w := post("/login", url.Values{"email": {"Demo"}, "password": {"Demo"}}.Encode()); w.Code != http.StatusSeeOther {
		t.Fatalf("Demo/Demo: %d %s", w.Code, w.Body.String())
	}
}

// Staff land on Home; a client still lands on the portal, or on the password page
// when a temporary password is due.
func TestStaffLandOnHome(t *testing.T) {
	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		p    domain.Principal
		want string
	}{
		{domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleStaff}}, "/home"},
		{domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleAdmin, domain.RoleClient}}, "/home"},
		{domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleClient}}, "/portal"},
		{domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleClient}, MustChangePassword: true}, "/portal/security"},
	} {
		if got := afterSignInPath(c.p); got != c.want {
			t.Fatalf("%v lands on %q, want %q", c.p.Roles, got, c.want)
		}
	}
}
