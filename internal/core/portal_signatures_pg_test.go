package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// sigFixtureManifest is a stand-in for lawpay-docuseal with only what the core reads for
// a signing link: the signature_requests view (lawpay-docuseal SPEC 4.4) and the client
// sign tab (SPEC 4.5).
const sigFixtureManifest = `id: lawpay-docuseal
name: Signing fixture
version: "1.0.0"
author: Example Law LLC
container:
  image: ghcr.io/example/lawpay-docuseal
  digest: sha256:7777777777777777777777777777777777777777777777777777777777777777
  port: 8080
permissions:
  - scope: files:read
  - scope: matters:read
tabs:
  - id: sign
    title: Sign
    placement: client
    path: /client/sign
    params: [signing_request_id, return_to]
    nav: false
data:
  views:
    - name: signature_requests
      record: file
      key: file_id
      columns:
        - name: file_id
        - name: signing_request_id
        - name: matter_id
        - name: signer_contact_id
        - name: status
        - name: sent_at
        - name: expires_at
`

const sigFixtureMigration = `CREATE TABLE signer_slots (
  id TEXT PRIMARY KEY,
  file_id TEXT NOT NULL REFERENCES core.files (id) ON DELETE RESTRICT,
  signing_request_id TEXT NOT NULL,
  matter_id TEXT NOT NULL REFERENCES core.matters (id) ON DELETE RESTRICT,
  signer_contact_id TEXT NOT NULL,
  status TEXT NOT NULL,
  sent_at BIGINT NOT NULL,
  expires_at BIGINT
);

CREATE VIEW signature_requests AS
  SELECT s.file_id, s.signing_request_id, s.matter_id, s.signer_contact_id, s.status, s.sent_at, s.expires_at
  FROM signer_slots s;
`

// sigPortalClient has grantor give contact portal access and a temporary password, signs in with the one-time temporary
// password, changes it on the portal security page as the portal requires, and returns
// the signed-in client. Before the change, the signing link goes to the security page.
func sigPortalClient(t *testing.T, x *ext, grantor *client, contact, email, link string) *client {
	t.Helper()
	grant := grantor.must(http.StatusOK, "POST", "/api/v1/client-access", map[string]any{"contact_id": contact})
	userID := str(t, grant.json, "user_id")
	pw := str(t, grantor.must(http.StatusOK, "POST", "/api/v1/client-access/"+userID+"/temporary-password", nil).json, "temporary_password")
	portal := newClient(t, x.srv.URL)
	if link != "" {
		// Opened signed out, the link goes to sign-in and is kept for afterwards.
		if r := portal.raw("GET", link, nil); r.code != http.StatusSeeOther || r.loc != "/login" {
			t.Fatalf("signing link signed out: %d location=%q", r.code, r.loc)
		}
	}
	login := portal.must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": pw})
	if str(t, login.json, "status") != "authenticated" {
		t.Fatalf("temporary password sign-in: %s", login.body)
	}
	portal.csrf = str(t, login.json, "csrf_token")
	if link != "" {
		if r := portal.raw("GET", link, nil); r.code != http.StatusSeeOther || r.loc != "/portal/security" {
			t.Fatalf("signing link before the temporary password is changed: %d location=%q", r.code, r.loc)
		}
	}
	next := "synthetic-portal-" + userID[:8]
	after := "/portal"
	if link != "" {
		after = link
	}
	// The required password change goes on to the signing link the client opened.
	if r := portal.do("POST", "/portal/security", url.Values{
		"csrf": {portal.csrf}, "current_password": {pw}, "new_password": {next}, "confirm_password": {next},
	}); r.code != http.StatusSeeOther || r.loc != after {
		t.Fatalf("password change: %d location=%q want %q %s", r.code, r.loc, after, r.body)
	}
	if link != "" {
		// A later browser that opens the link signed out and signs in on the form lands
		// back on the link, once; the next sign-in goes to the portal home.
		b := newClient(t, x.srv.URL)
		if r := b.raw("GET", link, nil); r.code != http.StatusSeeOther || r.loc != "/login" {
			t.Fatalf("signing link signed out again: %d location=%q", r.code, r.loc)
		}
		if r := b.do("POST", "/login", url.Values{"email": {email}, "password": {next}}); r.code != http.StatusSeeOther || r.loc != link {
			t.Fatalf("sign-in from the signing link: %d location=%q want %q", r.code, r.loc, link)
		}
		if r := b.do("POST", "/login", url.Values{"email": {email}, "password": {next}}); r.code != http.StatusSeeOther || r.loc != "/portal" {
			t.Fatalf("second sign-in: %d location=%q", r.code, r.loc)
		}
	}
	return wrapClient(testkit.SignIn(t, x.srv.URL, email, next))
}

// TestCORE42SignatureLink covers CORE-42 kind=signature (PRD 4.2, 11.5, MOD-SIG-05 and
// sms.send.v1's Signing links): a module with invoices:read gets the client portal
// address for a signature request; the page sends a signed-out browser to the sign-in
// page, opens the signing module's sign tab only for a signed-in client who is a signer
// on an open request, and shows a plain refusal to another client, to staff, and for a
// finished, declined, voided or expired request. A request on any matter gets its
// address for the module, staff and the attorney alike.
func TestCORE42SignatureLink(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("client-portal", http.NotFoundHandler())
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extPortalManifest+"  - scope: invoices:read\n"))); problem != "" {
		t.Fatalf("install client-portal: %s", problem)
	}
	x.approveOnTab("client-portal")
	asModule := newClient(t, x.srv.URL)
	asModule.bearer = x.rt.Last("client-portal").Secrets["togavsu_api_token"]

	open, avery := x.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	other, second := x.matter("Placeholder Estate", "second.client@client.example", nil)
	third, thirdClient := x.matter("Third v. Placeholder", "third.client@client.example", nil)
	openFile := str(t, x.upload(x.staff, open, "engagement.pdf", "application/pdf", []byte("%PDF-1.4 engagement"), nil), "id")
	otherFile := str(t, x.upload(x.staff, other, "release.pdf", "application/pdf", []byte("%PDF-1.4 release"), nil), "id")
	thirdFile := str(t, x.upload(x.atty, third, "third.pdf", "application/pdf", []byte("%PDF-1.4 third"), nil), "id")
	// The signing module files the copy the client signs as shared with the client.
	x.staff.must(http.StatusOK, "PATCH", "/api/v1/files/"+openFile, map[string]any{"shared_with_client": true})
	x.atty.must(http.StatusOK, "PATCH", "/api/v1/files/"+thirdFile, map[string]any{"shared_with_client": true})
	unsharedFile := str(t, x.upload(x.staff, open, "unshared.pdf", "application/pdf", []byte("%PDF-1.4 unshared"), nil), "id")
	attyFile := str(t, x.upload(x.atty, open, "attorney.pdf", "application/pdf", []byte("%PDF-1.4 attorney only"), nil), "id")
	x.atty.must(http.StatusOK, "PATCH", "/api/v1/files/"+attyFile, map[string]any{"shared_with_client": true})
	x.atty.must(http.StatusOK, "PATCH", "/api/v1/files/"+attyFile, map[string]any{"attorney_only": true})

	ids := map[string]string{}
	for _, k := range []string{"open", "signed", "completed", "declined", "void", "expired", "third", "unknown", "unshared", "attorney"} {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		ids[k] = string(id)
	}

	// No signing module yet: there is no portal page to send.
	if r := asModule.do("GET", "/api/v1/portal/links?kind=signature&id="+ids["open"], nil); r.code != http.StatusConflict {
		t.Fatalf("signature link with no signing module: %d %s", r.code, r.body)
	}

	x.rt.Handle("lawpay-docuseal", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<p>DocuSeal signing opens here</p>"))
	}))
	pkg := x.build(func(f map[string][]byte) {
		for k := range f {
			delete(f, k)
		}
		f[modules.ManifestFile] = []byte(sigFixtureManifest)
		f["migrations/0001_signer_slots.sql"] = []byte(sigFixtureMigration)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install signing fixture: %s", problem)
	}
	x.approveOnTab("lawpay-docuseal")
	dep := x.rt.Last("lawpay-docuseal")
	mdb := x.moduleDB(dep.Secrets["togavsu_db_role"], dep.Secrets["togavsu_db_password"])
	defer mdb.Close()
	now := time.Now().Unix()
	slot := func(request, file, matter, contact, status string, expires any) {
		t.Helper()
		id, _ := domain.NewID()
		if _, err := mdb.ExecContext(ctx, `INSERT INTO mod_lawpay_docuseal.signer_slots
(id, file_id, signing_request_id, matter_id, signer_contact_id, status, sent_at, expires_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			string(id), file, request, matter, contact, status, now-60, expires); err != nil {
			t.Fatal(err)
		}
	}
	// The open request has two signers: Avery Sample and another contact on the matter.
	coSigner := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Riley", "family_name": "Placeholder"}).json, "id")
	slot(ids["open"], openFile, open, avery, "awaiting_client", now+30*86400)
	slot(ids["open"], openFile, open, coSigner, "awaiting_client", now+30*86400)
	slot(ids["signed"], openFile, open, avery, "client_signed", nil)
	slot(ids["completed"], openFile, open, avery, "completed", nil)
	slot(ids["declined"], openFile, open, avery, "declined", nil)
	slot(ids["void"], openFile, open, avery, "void", nil)
	slot(ids["expired"], openFile, open, avery, "awaiting_client", now-3600)
	slot(ids["third"], thirdFile, third, thirdClient, "awaiting_client", nil)
	slot(ids["unshared"], unsharedFile, open, avery, "awaiting_client", nil)
	slot(ids["attorney"], attyFile, open, avery, "awaiting_client", nil)
	_ = otherFile

	testAutomatedSigningSMS(t, x, open, avery, second, ids["open"], ids["unknown"])

	// A module holding invoices:read gets the address; staff get the same one.
	link := str(t, asModule.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=signature&id="+ids["open"], nil).json, "url")
	want := "https://firm.example/portal/signatures/" + ids["open"]
	if link != want {
		t.Fatalf("signature link %q; want %q", link, want)
	}
	if got := str(t, x.staff.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=signature&id="+ids["open"], nil).json, "url"); got != link {
		t.Errorf("staff got %q, the module %q", got, link)
	}
	// The same operation over MCP: getPortalLink with kind signature.
	mcp := mcpCall(x.staff, "getPortalLink", map[string]any{"query": map[string]any{"kind": "signature", "id": ids["open"]}})
	if res, ok := mcp.json["result"].(map[string]any); mcp.code != http.StatusOK || !ok || res["isError"] == true || !strings.Contains(mcpText(res), link) {
		t.Errorf("getPortalLink over MCP: %d %s", mcp.code, mcp.body)
	}
	mcp = mcpCall(x.staff, "getPortalLink", map[string]any{"query": map[string]any{"kind": "signature", "id": ids["third"]}})
	if res, ok := mcp.json["result"].(map[string]any); mcp.code != http.StatusOK || !ok || res["isError"] == true || !strings.Contains(mcp.body, "/portal/signatures/"+ids["third"]) {
		t.Errorf("getPortalLink over MCP for staff on the third matter: %d %s", mcp.code, mcp.body)
	}
	if r := asModule.do("GET", "/api/v1/portal/links?kind=signature&id="+ids["unknown"], nil); r.code != http.StatusNotFound {
		t.Errorf("unknown signature request: %d %s", r.code, r.body)
	}
	// Every matter: the module's service principal, staff and the attorney get the link.
	for _, c := range []*client{asModule, x.staff, x.atty} {
		c.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=signature&id="+ids["third"], nil)
	}
	// A request on a file the firm hasn't shared with the client, or marked attorney-only,
	// follows the file: firm persons get the link, the module service does not.
	if r := asModule.do("GET", "/api/v1/portal/links?kind=signature&id="+ids["attorney"], nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("firm-only file's request link for module service: %d %s", r.code, r.body)
	}
	x.staff.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=signature&id="+ids["attorney"], nil)
	x.atty.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=signature&id="+ids["attorney"], nil)
	if r := asModule.do("GET", "/api/v1/portal/links?kind=signature&id=not-an-id", nil); r.code != http.StatusBadRequest && r.code != http.StatusUnprocessableEntity {
		t.Errorf("bad signature id: %d %s", r.code, r.body)
	}
	// A module without invoices:read is refused by its scopes.
	x.rt.Handle("bystander", http.NotFoundHandler())
	manifest := strings.ReplaceAll(strings.Replace(cu3WatcherManifest, "%s", "bystander", 2), "%s", "")
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install bystander: %s", problem)
	}
	x.approveOnTab("bystander")
	bystander := newClient(t, x.srv.URL)
	bystander.bearer = x.rt.Last("bystander").Secrets["togavsu_api_token"]
	if r := bystander.do("GET", "/api/v1/portal/links?kind=signature&id="+ids["open"], nil); r.code != http.StatusForbidden {
		t.Errorf("module without invoices:read: %d %s", r.code, r.body)
	}

	path := strings.TrimPrefix(link, "https://firm.example")
	pathOf := func(k string) string { return domain.PortalSignaturePath(domain.ID(ids[k])) }

	// Not signed in: the sign-in page, and nothing signs anyone in.
	anon := newClient(t, x.srv.URL)
	r := anon.raw("GET", path, nil)
	if r.code != http.StatusSeeOther || r.loc != "/login" {
		t.Fatalf("signing link without a session: %d location=%q", r.code, r.loc)
	}
	if page := anon.raw("GET", r.loc, nil); page.code != http.StatusOK || !strings.Contains(page.body, `name="password"`) {
		t.Fatalf("sign-in page: %d %s", page.code, page.body)
	}

	// The signer, signed in with the portal's temporary password and then their own, gets
	// the signing module's sign tab for that request, framed with their context token.
	averyClient := sigPortalClient(t, x, x.staff, avery, "avery.sample@client.example", path)
	r = averyClient.raw("GET", path, nil)
	wantTab := "/portal/lawpay-docuseal/sign?signing_request_id=" + ids["open"]
	if r.code != http.StatusSeeOther || r.loc != wantTab {
		t.Fatalf("signer on the open request: %d location=%q body=%s", r.code, r.loc, r.body)
	}
	frame := averyClient.raw("GET", r.loc, nil)
	if frame.code != http.StatusOK || !strings.Contains(frame.body, "/m/lawpay-docuseal/client/sign?") || !strings.Contains(frame.body, "signing_request_id="+ids["open"]) {
		t.Fatalf("sign tab frame: %d %s", frame.code, frame.body)
	}

	// Finished, declined, voided and expired requests get a plain page that says so.
	for k, words := range map[string]string{
		"signed":    "already signed",
		"completed": "Everyone has signed",
		"declined":  "declined",
		"void":      "canceled",
		"expired":   "expired",
	} {
		got := averyClient.raw("GET", pathOf(k), nil)
		if got.code != http.StatusGone || !strings.Contains(got.body, words) || strings.Contains(got.body, "/m/lawpay-docuseal") {
			t.Errorf("%s request: %d location=%q %s", k, got.code, got.loc, got.body)
		}
	}
	// A request the client isn't a signer on, and one they can't see.
	for _, k := range []string{"third", "unknown", "unshared"} {
		if got := averyClient.raw("GET", pathOf(k), nil); got.code != http.StatusNotFound || !strings.Contains(got.body, "for your account") {
			t.Errorf("%s request for Avery Sample: %d location=%q %s", k, got.code, got.loc, got.body)
		}
	}
	// Shared is the one client switch: an attorney-only file the firm shared opens.
	if got := averyClient.raw("GET", pathOf("attorney"), nil); got.code != http.StatusSeeOther || got.loc != "/portal/lawpay-docuseal/sign?signing_request_id="+ids["attorney"] {
		t.Errorf("shared attorney-only request for Avery Sample: %d location=%q %s", got.code, got.loc, got.body)
	}
	if got := averyClient.raw("GET", "/portal/signatures/not-an-id", nil); got.code != http.StatusNotFound || got.loc != "" {
		t.Errorf("bad id: %d location=%q", got.code, got.loc)
	}

	// Another client, signed in, is refused on Avery Sample's request.
	secondClient := sigPortalClient(t, x, x.staff, second, "second.client@client.example", "")
	if got := secondClient.raw("GET", path, nil); got.code != http.StatusNotFound || got.loc != "" || !strings.Contains(got.body, "for your account") {
		t.Errorf("another client on the open request: %d location=%q %s", got.code, got.loc, got.body)
	}
	// The third matter's own client, a signer there, gets its sign tab.
	thirdPortal := sigPortalClient(t, x, x.atty, thirdClient, "third.client@client.example", "")
	if got := thirdPortal.raw("GET", pathOf("third"), nil); got.code != http.StatusSeeOther || got.loc != "/portal/lawpay-docuseal/sign?signing_request_id="+ids["third"] {
		t.Errorf("the third matter's client on its request: %d location=%q %s", got.code, got.loc, got.body)
	}
	// Staff signed in to the firm get the plain page, not the signing tab.
	if got := x.staff.raw("GET", path, nil); got.code != http.StatusNotFound || got.loc != "" || !strings.Contains(got.body, "for clients") {
		t.Errorf("staff on the signing page: %d location=%q %s", got.code, got.loc, got.body)
	}

	// Once the firm stops sharing the file, the open request's link stops working too.
	x.staff.must(http.StatusOK, "PATCH", "/api/v1/files/"+openFile, map[string]any{"shared_with_client": false})
	if got := averyClient.raw("GET", path, nil); got.code != http.StatusNotFound || got.loc != "" || !strings.Contains(got.body, "for your account") {
		t.Errorf("open request after the file was unshared: %d location=%q %s", got.code, got.loc, got.body)
	}
	x.staff.must(http.StatusOK, "PATCH", "/api/v1/files/"+openFile, map[string]any{"shared_with_client": true})

	// With the signing module off, the page and the API say so.
	x.admin.must(http.StatusOK, "POST", "/api/v1/modules/lawpay-docuseal/disable", nil)
	if got := averyClient.raw("GET", path, nil); got.code != http.StatusConflict || !strings.Contains(got.body, "available right now") {
		t.Errorf("signing module off: %d location=%q %s", got.code, got.loc, got.body)
	}
	if r := asModule.do("GET", "/api/v1/portal/links?kind=signature&id="+ids["open"], nil); r.code != http.StatusConflict {
		t.Errorf("signature link with the signing module off: %d %s", r.code, r.body)
	}
}

// Exercise the existing reminder envelope and grant against a linked provider
// that resolves the portal URL with its own bearer, as texting does.
func testAutomatedSigningSMS(t *testing.T, x *ext, matter, contact, unrelated, request, missing string) {
	t.Helper()
	var delivered atomic.Int32
	x.rt.Serve("texting", func(m testkit.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			delivered.Add(1)
			body, err := io.ReadAll(r.Body)
			sender, verifyErr := modules.VerifyWebhookSender(m.WebhookSecret, r.Header, body, time.Now(), 0)
			if err != nil || verifyErr != nil || sender != "sms-consumer" || r.Header.Get(modules.ContextHeader) != "" {
				t.Errorf("provider received unexpected request: sender=%q read=%v verify=%v", sender, err, verifyErr)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var env struct {
				Input struct {
					Body     string `json:"body"`
					LinkKind string `json:"link_kind"`
					LinkID   string `json:"link_id"`
				} `json:"input"`
			}
			if err := json.Unmarshal(body, &env); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			provider := newClient(t, x.srv.URL)
			provider.bearer = m.Token
			reply := provider.do("GET", "/api/v1/portal/links?kind="+env.Input.LinkKind+"&id="+env.Input.LinkID, nil)
			if reply.code != http.StatusOK || reply.json["url"] != "https://firm.example/portal/signatures/"+request || !strings.Contains(env.Input.Body, "{link}") {
				t.Errorf("provider signing link: %d %s", reply.code, reply.body)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":"synthetic-text","status":"sent"}}`))
		})
	})
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = patchManifest(f[modules.ManifestFile], "texting", "Texting fixture",
			"  - scope: contracts:provide\n    reason: Provide SMS.\n  - scope: invoices:read\n    reason: Resolve portal links.\n",
			"provides:\n  - contract: sms.send.v1\n    operations:\n      - name: send\n        path: /send\n")
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install texting fixture: %s", problem)
	}
	x.approveOnTab("texting")

	x.rt.Handle("sms-consumer", http.NotFoundHandler())
	const consumerManifest = `id: sms-consumer
name: Signing reminder consumer
version: "1.0.0"
author: Example Law LLC
container:
  image: ghcr.io/example/signing-reminder
  digest: sha256:7777777777777777777777777777777777777777777777777777777777777777
  port: 8080
permissions:
  - scope: contracts:call
    reason: Send signing reminders.
consumes:
  - contract: sms.send.v1
`
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(consumerManifest))); problem != "" {
		t.Fatalf("install SMS consumer: %s", problem)
	}
	x.approveOnTab("sms-consumer")
	x.admin.must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]any{
		"contract": "sms.send.v1", "consumer_id": "sms-consumer", "provider_id": "texting",
	})
	consumer := newClient(t, x.srv.URL)
	consumer.bearer = x.rt.Last("sms-consumer").Secrets["togavsu_api_token"]
	if response := consumer.do("GET", "/api/v1/matters/"+matter, nil); response.code != http.StatusForbidden {
		t.Fatalf("consumer's contract grant allows a separate matter read: %d %s", response.code, response.body)
	}
	send := func(matterID, contactID string) map[string]any {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		return consumer.must(http.StatusOK, "POST", "/api/v1/modules/contracts/sms.send.v1/send", map[string]any{
			"request_id": id,
			"input":      map[string]string{"matter_id": matterID, "contact_id": contactID, "body": "Please sign: {link}", "kind": "reminder", "link_kind": "signature", "link_id": request},
		}).json
	}
	if response := send(matter, contact); response["ok"] != true {
		t.Fatalf("signing reminder: %v", response)
	}
	for _, tc := range []struct{ matter, contact, code string }{
		{missing, contact, "not_allowed"},
		{matter, unrelated, "invalid_input"},
	} {
		response := send(tc.matter, tc.contact)
		problem, _ := response["error"].(map[string]any)
		if response["ok"] != false || problem["code"] != tc.code {
			t.Fatalf("refused reminder: %v, want %s", response, tc.code)
		}
	}
	if got := delivered.Load(); got != 1 {
		t.Fatalf("provider received %d requests, want 1", got)
	}
	audit := x.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=module_contract_call&limit=50", nil)
	if got := strings.Count(audit.body, "consumer=sms-consumer provider=texting status=200 result=refused"); got < 2 {
		t.Fatalf("missing audit entries for refused reminders: %s", audit.body)
	}
}
