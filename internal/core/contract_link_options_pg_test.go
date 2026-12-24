package core

import (
	"crypto/ed25519"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

const phoneContract = "phone.provider.v1"

// linkModule installs a synthetic module that provides or consumes the phone contract,
// leaving its permissions undecided.
func linkModule(t *testing.T, x *ext, id, name string, provides, many bool) {
	t.Helper()
	x.rt.Serve(id, func(testkit.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answered_by":"` + id + `"}`))
		})
	})
	perms, tail := "  - scope: contracts:call\n    reason: Call.\n", "consumes:\n  - contract: "+phoneContract+"\n"
	if provides {
		perms, tail = "  - scope: contracts:provide\n    reason: Provide.\n    required: false\n", "provides:\n  - contract: "+phoneContract+"\n"
		if many {
			tail += "    many: true\n"
		}
		tail += "    operations:\n      - name: echo\n        path: /echo\n"
	}
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = patchManifest(f[modules.ManifestFile], id, name, perms, tail)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install %s: %s", id, problem)
	}
}

func TestContractLinkOptions(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	links := func() int { return x.count(`SELECT COUNT(*) FROM core.module_contract_links`) }
	// want checks the options are exactly these, as "consumer provider" to state, and that
	// linking works for every ready one and is refused for every other unlinked one.
	want := func(step string, states map[string]string) map[string]map[string]any {
		t.Helper()
		before := links()
		got := map[string]map[string]any{}
		for _, o := range items(t, x.admin.must(http.StatusOK, "GET", "/api/v1/modules/contract-link-options", nil)) {
			got[strings.TrimSpace(o["consumer_id"].(string)+" "+o["provider_id"].(string))] = o
		}
		if len(got) != len(states) {
			t.Fatalf("%s: options %v, want %v", step, got, states)
		}
		for pair, state := range states {
			o := got[pair]
			if o == nil || o["state"] != state || o["contract"] != phoneContract || (o["link_id"] != "") != (state == modules.LinkLinked) {
				t.Fatalf("%s: %s = %v, want %s", step, pair, o, state)
			}
			if state == modules.LinkLinked {
				continue
			}
			r := x.admin.do("POST", "/api/v1/modules/contract-links", map[string]any{"contract": o["contract"], "consumer_id": o["consumer_id"], "provider_id": o["provider_id"]})
			if state != modules.LinkReady {
				if r.code < http.StatusBadRequest || r.code >= http.StatusInternalServerError {
					t.Fatalf("%s: linking %s in state %s: %d %s", step, pair, state, r.code, r.body)
				}
				continue
			}
			if r.code != http.StatusCreated {
				t.Fatalf("%s: a ready link was refused: %d %s", step, r.code, r.body)
			}
			x.admin.must(http.StatusNoContent, "DELETE", "/api/v1/modules/contract-links/"+str(t, r.json, "id"), nil)
		}
		if n := links(); n != before {
			t.Fatalf("%s: %d links, was %d", step, n, before)
		}
		return got
	}
	tab := func(query string, has ...string) string {
		t.Helper()
		body := x.admin.must(http.StatusOK, "GET", "/admin?tab=modules"+query, nil).body
		for _, text := range has {
			if !strings.Contains(body, text) {
				t.Fatalf("the Modules page lacks %q", text)
			}
		}
		return body
	}
	form := func(c *client, action string, v url.Values) string {
		t.Helper()
		_, problem := x.tabForm(c, action, v, nil)
		return problem
	}
	pair := func(consumer, provider string) url.Values {
		return url.Values{"contract": {phoneContract}, "consumer_id": {consumer}, "provider_id": {provider}}
	}

	linkModule(t, x, "phone", "Phone", false, false)
	x.approveOnTab("phone")
	want("no provider", map[string]string{"phone": modules.LinkNoProvider})
	page := tab("", "Phone needs a module for calls. None is installed.", "Not linked: calls. Some features are off.")
	for _, gone := range []string{`id="cl-contract"`, `id="cl-consumer"`, `id="cl-provider"`} {
		if strings.Contains(page, gone) {
			t.Fatalf("the page still has a box to type in: %s", gone)
		}
	}

	linkModule(t, x, "phone-zoom", "Phone Zoom", true, false)
	got := want("undecided", map[string]string{"phone phone-zoom": modules.LinkNeedsApproval})
	if by, _ := got["phone phone-zoom"]["blocked_by"].(map[string]any); by["module_id"] != "phone-zoom" || by["permission"] != "contracts:provide" {
		t.Fatalf("blocked by %v", by)
	}
	tab("", "Approve Phone Zoom's permission to provide services first.")
	x.approveOnTab("phone-zoom")
	want("approved", map[string]string{"phone phone-zoom": modules.LinkReady})

	// Turning a module off and on; turning it on offers the link at the top of the page.
	if problem := form(x.admin, "disable", url.Values{"module_id": {"phone-zoom"}}); problem != "" {
		t.Fatal(problem)
	}
	want("turned off", map[string]string{"phone phone-zoom": modules.LinkModuleOff})
	on := x.admin.do("POST", "/admin/modules/enable", url.Values{"csrf": {x.admin.csrf}, "module_id": {"phone-zoom"}}, "X-CSRF-Token", "")
	if on.code != http.StatusSeeOther || !strings.Contains(on.loc, "ready=phone-zoom") {
		t.Fatalf("enable: %d %s", on.code, on.loc)
	}
	const offer = "Phone Zoom is ready. Link it to Phone for calls?"
	tab("&ready=phone-zoom", offer)
	if strings.Contains(tab(""), offer) {
		t.Fatal("the offer shows without a change")
	}
	if links() != 0 {
		t.Fatal("installing, approving or turning on made a link")
	}

	// One click links the pair, and a call from Phone reaches Phone Zoom.
	if form(x.staff, "contract-link", pair("phone", "phone-zoom")) == "" || links() != 0 {
		t.Fatal("staff linked two modules on the page")
	}
	if r := x.staff.do("GET", "/api/v1/modules/contract-link-options", nil); r.code != http.StatusForbidden {
		t.Fatalf("staff read the options: %d", r.code)
	}
	if problem := form(x.admin, "contract-link", pair("phone", "phone-zoom")); problem != "" {
		t.Fatal(problem)
	}
	tab("", "Phone uses Phone Zoom for calls.", "Phone stops using Phone Zoom for calls until you link them again.")
	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last("phone").Secrets["togavsu_api_token"]
	if r := bot.must(http.StatusOK, "POST", "/api/v1/modules/contracts/"+phoneContract+"/echo", map[string]any{}); !strings.Contains(r.body, "phone-zoom") {
		t.Fatalf("call: %s", r.body)
	}

	// Phone Zoom doesn't allow a second provider, for any consumer.
	linkModule(t, x, "phone-google", "Phone Google", true, true)
	x.approveOnTab("phone-google")
	linkModule(t, x, "front-desk", "Front Desk", false, false)
	x.approveOnTab("front-desk")
	got = want("taken", map[string]string{"phone phone-zoom": modules.LinkLinked, "phone phone-google": modules.LinkProviderTaken,
		"front-desk phone-zoom": modules.LinkReady, "front-desk phone-google": modules.LinkProviderTaken})
	if by, _ := got["front-desk phone-google"]["blocked_by"].(map[string]any); by["module_id"] != "phone-zoom" {
		t.Fatalf("taken by %v", by)
	}
	if problem := form(x.admin, "contract-link", pair("phone", "phone-google")); problem != "Phone Google can't be linked while Phone Zoom is. Unlink Phone Zoom first." {
		t.Fatalf("taken refusal: %q", problem)
	}
	if problem := form(x.admin, "contract-unlink", url.Values{"link_id": {got["phone phone-zoom"]["link_id"].(string)}}); problem != "" {
		t.Fatal(problem)
	}
	want("unlinked", map[string]string{"phone phone-zoom": modules.LinkReady, "phone phone-google": modules.LinkReady,
		"front-desk phone-zoom": modules.LinkReady, "front-desk phone-google": modules.LinkReady})

	// Two providers that both allow others can both be linked.
	linkModule(t, x, "phone-meet", "Phone Meet", true, true)
	x.approveOnTab("phone-meet")
	for _, provider := range []string{"phone-google", "phone-meet"} {
		if problem := form(x.admin, "contract-link", pair("phone", provider)); problem != "" {
			t.Fatal(problem)
		}
	}
	want("both", map[string]string{"phone phone-google": modules.LinkLinked, "phone phone-meet": modules.LinkLinked, "phone phone-zoom": modules.LinkProviderTaken,
		"front-desk phone-google": modules.LinkReady, "front-desk phone-meet": modules.LinkReady, "front-desk phone-zoom": modules.LinkProviderTaken})

	// Removing modules takes their links and rows away.
	for _, id := range []string{"phone-google", "phone-meet", "front-desk"} {
		if problem := form(x.admin, "uninstall", url.Values{"module_id": {id}, "data": {"keep"}, "confirmation": {id}}); problem != "" {
			t.Fatalf("remove %s: %s", id, problem)
		}
	}
	want("removed", map[string]string{"phone phone-zoom": modules.LinkReady})

	// A declined permission is named in plain words.
	linkModule(t, x, "phone-declined", "Phone Declined", true, true)
	view, err := x.app.Modules.Get(t.Context(), x.adminP(), "phone-declined")
	if err != nil {
		t.Fatal(err)
	}
	decisions := url.Values{"module_id": {"phone-declined"}}
	for _, perm := range view.Permissions {
		decisions.Set("scope:"+perm.Scope, "approve")
	}
	decisions.Set("scope:contracts:provide", "decline")
	if problem := form(x.admin, "permissions", decisions); problem != "" {
		t.Fatal(problem)
	}
	want("declined", map[string]string{"phone phone-zoom": modules.LinkReady, "phone phone-declined": modules.LinkNeedsApproval})
	if problem := form(x.admin, "contract-link", pair("phone", "phone-declined")); problem != "Phone Declined needs its permission to provide services approved first." {
		t.Fatalf("declined refusal: %q", problem)
	}
}
