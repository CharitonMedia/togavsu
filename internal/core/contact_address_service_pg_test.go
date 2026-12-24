package core

import (
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

const contactAddressPath = "/api/v1/contact-addresses"

func addressBody(contact, line1 string) map[string]any {
	return map[string]any{
		"contact_id": contact, "label": "home", "line1": line1, "city": "Kirksville",
		"region": "MO", "postal_code": "63501", "country": "US", "effective_from": "2026-01-01", "primary": true,
	}
}

func wantScopeDenied(t *testing.T, what string, r resp) {
	t.Helper()
	if r.code != http.StatusForbidden || r.json["code"] != "scope_denied" {
		t.Fatalf("%s: want scope_denied, got %d %s", what, r.code, r.body)
	}
}

// installAddressModule installs and approves one synthetic module whose public page
// answers with its step token, and returns a client on the module's own token.
func installAddressModule(t *testing.T, x *ext, id, scopes, operation string) *client {
	t.Helper()
	x.rt.Serve(id, func(testkit.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(r.Header.Get(modules.PublicStepHeader)))
		})
	})
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = patchManifest(f[modules.ManifestFile], id, "Synthetic intake",
			"  - scope: public_pages:serve\n    reason: Intake page.\n"+scopes,
			"public_pages:\n  - path: /intake\npublic_operations:\n  - "+operation+"\n")
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install %s: %s", id, problem)
	}
	x.approveOnTab(id)
	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last(id).Secrets["togavsu_api_token"]
	return bot
}

// TestContactAddressModuleWrites: createContactAddress takes a module's own token with
// contacts:write, takes a public step only when the manifest declares it, and creates
// one address for a retried request.
func TestContactAddressModuleWrites(t *testing.T) {
	const write = "  - scope: contacts:write\n    reason: Write contacts.\n"
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	declared := installAddressModule(t, x, "address-intake", write, "createContactAddress")
	undeclared := installAddressModule(t, x, "undeclared-intake", write, "createContact")
	noScope := installAddressModule(t, x, "no-write-intake", "", "createContactAddress")
	_, contact := x.matter("Address Matter", "address@client.example", nil)

	step := func(id string) string {
		t.Helper()
		return newClient(t, x.srv.URL).must(http.StatusOK, "GET", "/p/"+id+"/intake", nil).body
	}
	public := func(id string) *client {
		c := newClient(t, x.srv.URL)
		c.bearer = step(id)
		return c
	}
	count := func() int {
		t.Helper()
		return len(items(t, x.admin.must(http.StatusOK, "GET", contactAddressPath+"?contact_id="+contact, nil)))
	}
	wantCount := func(what string, want int) {
		t.Helper()
		if got := count(); got != want {
			t.Fatalf("%s: %d addresses, want %d", what, got, want)
		}
	}
	base := count()

	// Refusals write nothing.
	wantScopeDenied(t, "missing contacts:write", noScope.do("POST", contactAddressPath, addressBody(contact, "1 Refused St")))
	wantScopeDenied(t, "public step without contacts:write", public("no-write-intake").do("POST", contactAddressPath, addressBody(contact, "2 Refused St")))
	r := public("undeclared-intake").do("POST", contactAddressPath, addressBody(contact, "3 Refused St"))
	wantScopeDenied(t, "undeclared public use", r)
	if !strings.Contains(r.body, "public_operations") {
		t.Fatalf("undeclared public use must name public_operations: %s", r.body)
	}
	wantScopeDenied(t, "another module's public step", undeclared.do("POST", contactAddressPath,
		addressBody(contact, "4 Refused St"), modules.PublicStepHeader, step("address-intake")))
	wantCount("after refusals", base)

	// The module's own token. The same key and body replays the first answer.
	body := addressBody(contact, "5 Allowed St")
	keyed := func() resp {
		t.Helper()
		r := declared.do("POST", contactAddressPath, body, "Idempotency-Key", "address-1")
		if r.code != http.StatusCreated {
			t.Fatalf("keyed create: %d %s", r.code, r.body)
		}
		return r
	}
	first := keyed()
	id := str(t, first.json, "id")
	assertServiceWriteAudit(t, x, "contact_address", id, "address-intake")
	if again := keyed(); again.body != first.body {
		t.Fatalf("retry answered %s, first answered %s", again.body, first.body)
	}
	wantCount("after a retry", base+1)

	// A different body, or another module, can't use the key.
	for what, r := range map[string]resp{
		"different body": declared.do("POST", contactAddressPath, addressBody(contact, "6 Other St"), "Idempotency-Key", "address-1"),
		"other module":   undeclared.do("POST", contactAddressPath, body, "Idempotency-Key", "address-1"),
	} {
		if r.code != http.StatusConflict || strings.Contains(r.body, id) {
			t.Fatalf("%s on a used key: want a conflict, got %d %s", what, r.code, r.body)
		}
	}
	wantCount("after key conflicts", base+1)

	// A declared public step.
	public("address-intake").must(http.StatusCreated, "POST", contactAddressPath, addressBody(contact, "7 Public St"))
	wantCount("after the public step", base+2)

	missing := declared.do("POST", contactAddressPath, addressBody(string(mustID(t)), "8 Missing St"))
	if missing.code != http.StatusNotFound || missing.json["code"] != "not_found" {
		t.Fatalf("missing contact: %d %s", missing.code, missing.body)
	}
}

// TestContactAddressModuleRateLimit: createContactAddress has its own limit, counted per module.
func TestContactAddressModuleRateLimit(t *testing.T) {
	const write = "  - scope: contacts:write\n    reason: Write contacts.\n"
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	bot := installAddressModule(t, x, "address-intake", write, "createContactAddress")
	other := installAddressModule(t, x, "other-intake", write, "createContactAddress")
	_, contact := x.matter("Address Limit", "address.limit@client.example", nil)
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/modules.service_call_limit.createContactAddress", map[string]any{"value": 2})

	bot.must(http.StatusCreated, "POST", contactAddressPath, addressBody(contact, "1 First St"))
	bot.must(http.StatusCreated, "POST", contactAddressPath, addressBody(contact, "2 Second St"))
	r := bot.do("POST", contactAddressPath, addressBody(contact, "3 Third St"))
	if r.code != http.StatusTooManyRequests || r.json["code"] != "rate_limited" {
		t.Fatalf("over the limit: %d %s", r.code, r.body)
	}
	other.must(http.StatusCreated, "POST", contactAddressPath, addressBody(contact, "4 Fourth St"))
}
