package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"html"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// The SDK stand-in refuses an opaque origin and mounts real nested fields. The
// browser case uses the same Puppeteer installation as dashboard/compose QC.
func TestModuleCardAccessAndBrowser(t *testing.T) {
	x := newExt(t)
	x.trustKey("Synthetic card key", x.priv.Public().(ed25519.PublicKey))
	modulePage := template.Must(template.New("module").Parse(`<script src="/payments/module-card.js"></script><button id="capture">Collect card</button><p id="result"></p><script>document.getElementById('capture').onclick=function(){TogavsuCard.collect({coreOrigin:location.origin,module:'final-portal',context:{{.Context}},step:{{.Step}},purpose:'standard_consultation'}).then(function(r){document.getElementById('result').textContent=r.token_id;}).catch(function(e){document.getElementById('result').textContent=e.message;});};</script>`))
	x.rt.Handle("final-portal", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_ = modulePage.Execute(w, map[string]string{"Context": r.URL.Query().Get("context"), "Step": r.Header.Get(modules.PublicStepHeader)})
	}))
	manifest := strings.Replace(finalPortalManifest, "permissions:\n", "permissions:\n  - scope: settings:read\n  - scope: public_pages:serve\n", 1) + `public_pages:
  - path: /start
public_operations: [getConsultFees, getPaymentHostedFields, chargeOperatingFee]
quick_create:
  - id: capture
    title: Capture card
    path: /phone
`
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatal(problem)
	}
	x.approveOnTab("final-portal")
	sdk := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/field" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<input aria-label="Synthetic secure field">`))
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(`if(window.origin==='null')throw Error('SDK has opaque origin');var fieldURL=new URL('/field',document.currentScript.src).href;window.AffiniPay={HostedFields:{initializeFields:function(options,callback){options.fields.forEach(function(field){var f=document.createElement('iframe');f.src=fieldURL;document.querySelector(field.selector).appendChild(f);});callback({isReady:true});return{getPaymentToken:async function(){return{id:'synthetic-browser-token',secret:'must-not-return'};}};}}};`))
	}))
	defer sdk.Close()
	for k, v := range map[string]any{"lawpay.consult_fee_enabled": true, "lawpay.consult_fee_cents": 15000, "lawpay.public_key": "synthetic-public", "lawpay.hosted_fields_url": sdk.URL + "/sdk.js"} {
		x.admin.must(200, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	ct, err := x.app.Modules.IssueContext(context.Background(), x.principal(x.staff), "final-portal", "")
	if err != nil {
		t.Fatal(err)
	}
	step, err := modules.IssueStepToken(x.app.Modules.PublicStepKey(), "final-portal", time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := "/payments/card/final-portal?request_id=0123456789abcdef&purpose=standard_consultation"
	for _, credential := range []string{"&context=" + url.QueryEscape(ct.Token), "&step=" + url.QueryEscape(step)} {
		page := newClient(t, x.srv.URL).must(200, "GET", path+credential, nil)
		if !strings.Contains(page.body, `id="card-form"`) || !strings.Contains(page.body, "/payments/card.js") || strings.Contains(page.body, "secret_key") {
			t.Fatal(page.body)
		}
	}
	// Request amounts and waiver flags never change the fee displayed by core.
	for _, credential := range []string{"&context=" + url.QueryEscape(ct.Token), "&step=" + url.QueryEscape(step)} {
		page := newClient(t, x.srv.URL).must(200, "GET", path+credential+"&is_pro_bono=true&amount_cents=1", nil)
		if !strings.Contains(page.body, "Consultation fee: $150.00") {
			t.Fatal(page.body)
		}
	}
	clientMatter, clientContact := x.matter("Card client", "card.client@client.example", nil)
	clientKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Card Client", "card.client@client.example", domain.ID(clientContact), domain.RoleClient)
	clientContext, err := x.app.Modules.IssueContext(context.Background(), x.principal(wrapClient(clientKit)), "final-portal", domain.ID(clientMatter))
	if err != nil {
		t.Fatal(err)
	}
	page := newClient(t, x.srv.URL).must(403, "GET", path+"&context="+url.QueryEscape(clientContext.Token)+"&is_pro_bono=true&amount_cents=1", nil)
	if !strings.Contains(page.body, "Only staff can take a card here.") {
		t.Fatal(page.body)
	}

	for _, credential := range []string{"", "&context=forged", "&step=forged"} {
		page := newClient(t, x.srv.URL).must(403, "GET", path+credential, nil)
		if !strings.Contains(page.body, "This page expired. Close this window and start again.") {
			t.Fatal(page.body)
		}
	}
	accountant, err := x.app.Modules.IssueContext(context.Background(), x.principal(x.acct), "final-portal", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		code int
		text string
	}{
		{"/payments/card/missing-module", 403, "This module can't take card payments. Ask the firm to approve payments for it in Admin > Modules."},
		{path + "&context=" + url.QueryEscape(accountant.Token), 403, "Only staff can take a card here."},
		{"/payments/card/final-portal?purpose=wrong&request_id=0123456789abcdef&context=" + url.QueryEscape(ct.Token), 400, "Something went wrong starting this payment. Close this window and start again."},
		{"/payments/card/final-portal?purpose=standard_consultation&request_id=short&step=" + url.QueryEscape(step), 400, "Something went wrong starting this payment. Close this window and start again."},
	} {
		page := newClient(t, x.srv.URL).must(tc.code, "GET", tc.path, nil)
		if !strings.Contains(html.UnescapeString(page.body), tc.text) || !strings.Contains(page.body, `id="card-cancel"`) {
			t.Fatal(page.body)
		}
	}
	wrongModule, err := modules.IssueStepToken(x.app.Modules.PublicStepKey(), "other-module", time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	newClient(t, x.srv.URL).must(403, "GET", path+"&step="+url.QueryEscape(wrongModule), nil)
	bot := newClient(t, x.srv.URL)
	bot.bearer = step
	if got := bot.must(200, "GET", "/api/v1/payments/consult-fees", nil); got.json["standard_cents"] != float64(15000) {
		t.Fatal(got.body)
	}
	config := bot.must(200, "GET", "/api/v1/payments/hosted-fields", nil)
	if config.json["public_key"] != "synthetic-public" || strings.Contains(config.body, "secret_key") {
		t.Fatal(config.body)
	}
	t.Run("chromium", func(t *testing.T) {
		mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
		if mods == "" {
			t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set; Chromium and puppeteer-core required")
		}
		plan := map[string]any{"base": x.srv.URL}
		// Give the browser every cookie the staff client holds. Keeping only the last
		// one dropped the session whenever another cookie followed it in the jar.
		u, _ := url.Parse(x.srv.URL)
		var cookies []map[string]string
		for _, cookie := range x.staff.kit().HTTP.Jar.Cookies(u) {
			cookies = append(cookies, map[string]string{"name": cookie.Name, "value": cookie.Value})
		}
		plan["cookies"] = cookies
		raw, _ := json.Marshal(plan)
		file := filepath.Join(t.TempDir(), "plan.json")
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("node", "testdata/module-card-browser.mjs", file)
		cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("browser: %v\n%s", err, output)
		}
	})
	// Collecting a token never writes a payment or charges an account.
	if x.count(`SELECT count(*) FROM core.payments WHERE source='lawpay'`) != 0 {
		t.Fatal("capture charged a card")
	}
}
