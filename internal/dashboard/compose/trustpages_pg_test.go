package compose

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Every trust screen draws its panels with the setup bar, and a form the viewer may
// not use is not a panel at all.
func TestTrustPagesDrawPanelsAndSetupBar(t *testing.T) {
	e := newEnv(t)
	id, _, clientID := e.matter("Estate of Lindqvist", nil)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{"trust_account_id": e.account, "client_id": clientID, "matter_id": id,
		"entry_type": "deposit", "amount_cents": 640_00, "method": "check", "description": "Synthetic deposit"})
	for path, panels := range map[string][]string{
		"/trust/ledger":         {"new-entry", "entries"},
		"/trust/balances":       {"balance-filter", "balances"},
		"/trust/replenishment":  {"request-filter", "requests"},
		"/trust/flags":          {"flag-filter", "flag-list"},
		"/trust/reconciliation": {"reconcile", "recon-filter", "recon-history"},
		"/trust/matters/" + id:  {"summary", "evergreen", "post-entry", "matter-ledger"},
	} {
		for _, mode := range []string{"", "?edit=1"} {
			body := e.atty.must(http.StatusOK, "GET", path+mode, nil).body
			has(t, body, `id="page-setups"`)
			at := -1
			for _, p := range panels {
				i := strings.Index(body, `data-panel="`+p+`"`)
				if i <= at {
					t.Fatalf("%s%s: panel %s missing or out of order", path, mode, p)
				}
				at = i
			}
			if mode != "" {
				has(t, body, `id="edit-done"`, `id="customize-hint"`, `id="hidden-panels"`)
			}
		}
	}
	has(t, e.atty.must(http.StatusOK, "GET", "/trust/matters/"+id, nil).body, "Synthetic deposit", ">640.00<")
	// The accountant reads trust but posts nothing: no posting panels, the rest stay.
	ledger := e.acct.must(http.StatusOK, "GET", "/trust/ledger", nil).body
	has(t, ledger, `data-panel="entries"`, `id="page-setups"`)
	lacks(t, ledger, `data-panel="new-entry"`)
	matter := e.acct.must(http.StatusOK, "GET", "/trust/matters/"+id, nil).body
	has(t, matter, `data-panel="summary"`, `data-panel="matter-ledger"`)
	lacks(t, matter, `data-panel="evergreen"`, `data-panel="post-entry"`, `data-panel="apply-fee"`)
	// The layout API lists the trust pages for agents.
	has(t, e.atty.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body, `"id":"trust-ledger"`, `"id":"trust-matter"`, `"id":"entries"`)
}

// The trust ledger's arrangement is kept per user; named setups save, open, rename,
// delete and become the default; the ledger's rows are the same in every setup.
func TestTrustLedgerArrangementAndNamedSetups(t *testing.T) {
	e := newEnv(t)
	id, _, clientID := e.matter("Estate of Okafor", nil)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{"trust_account_id": e.account, "client_id": clientID, "matter_id": id,
		"entry_type": "deposit", "amount_cents": 300_00, "method": "check", "description": "Synthetic retainer"})
	path := "/trust/ledger"
	formBack := func(p string, extra url.Values) resp {
		t.Helper()
		v := url.Values{"back": {path}}
		for k, vs := range extra {
			v[k] = vs
		}
		r := e.atty.form(p, v)
		if !strings.HasPrefix(r.loc, path) || strings.Contains(r.loc, "error=") {
			t.Fatalf("POST %s went to %s", p, r.loc)
		}
		return r
	}

	// Customize: move Entries up, then to the side column; hide New entry. A reload keeps it.
	formBack("/pages/trust-ledger/panels/entries/up", nil)
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	if strings.Index(page, `data-panel="entries"`) > strings.Index(page, `data-panel="new-entry"`) {
		t.Fatal("Entries did not move up")
	}
	formBack("/pages/trust-ledger/panels/entries/side", nil)
	formBack("/pages/trust-ledger/panels/new-entry/hide", nil)
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, `<aside class="matter-side"`, "Synthetic retainer")
	lacks(t, page, `data-panel="new-entry"`)
	if strings.Index(page, `data-panel="entries"`) < strings.Index(page, `<aside class="matter-side"`) {
		t.Fatal("Entries is not in the side column")
	}
	has(t, e.atty.must(http.StatusOK, "GET", path+"?edit=1", nil).body, `action="/pages/trust-ledger/panels/new-entry/show"`)
	// Another user's ledger and the attorney's other trust pages are untouched.
	has(t, e.staff.must(http.StatusOK, "GET", path, nil).body, `data-panel="new-entry"`)
	lacks(t, e.atty.must(http.StatusOK, "GET", "/trust/balances", nil).body, `<aside class="matter-side"`)

	formBack("/pages/trust-ledger/layouts", url.Values{"name": {"Review"}})
	formBack("/pages/trust-ledger/panels/new-entry/show", nil)
	formBack("/pages/trust-ledger/panels/entries/main", nil)
	formBack("/pages/trust-ledger/layouts", url.Values{"name": {"Posting"}})
	setups := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=trust-ledger", nil))
	if len(setups) != 2 {
		t.Fatalf("setups %v", setups)
	}
	ids := map[string]string{}
	for _, s := range setups {
		if s["page"] != "trust-ledger" {
			t.Fatalf("setup page %v", s)
		}
		ids[s["name"].(string)] = s["id"].(string)
	}
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, "Showing Posting", `data-panel="new-entry"`)

	// Switch with the picker, and back with Open.
	formBack("/pages/trust-ledger/reset", url.Values{"layout_id": {ids["Review"]}})
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Review", `<aside class="matter-side"`, "Synthetic retainer")
	lacks(t, page, `data-panel="new-entry"`)
	formBack("/pages/trust-ledger/layouts/"+ids["Posting"]+"/apply", nil)
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, "Showing Posting", `data-panel="new-entry"`, "Synthetic retainer")

	// Make Review the default: it opens now and is marked in the picker.
	r := formBack("/pages/trust-ledger/layouts/"+ids["Review"]+"/default", nil)
	if !strings.Contains(r.loc, "notice=") {
		t.Fatalf("make default: %s", r.loc)
	}
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Review", "Review (default)")
	lacks(t, page, `data-panel="new-entry"`)

	// Rename and delete; a ledger setup is not a home or matter setup.
	formBack("/pages/trust-ledger/layouts/"+ids["Review"]+"/rename", url.Values{"name": {"Quiet ledger"}})
	formBack("/pages/trust-ledger/layouts/"+ids["Posting"]+"/delete", nil)
	setups = items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=trust-ledger", nil))
	if len(setups) != 1 || setups[0]["name"] != "Quiet ledger" {
		t.Fatalf("after rename and delete %v", setups)
	}
	e.atty.must(http.StatusNotFound, "POST", "/api/v1/me/layouts/"+ids["Review"]+"/default?page=home", nil)
	if ls := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter", nil)); len(ls) != 0 {
		t.Fatalf("matter page lists ledger setups: %v", ls)
	}
	// A setup form for one page cannot touch another page's setup.
	if r := e.atty.do("POST", "/pages/trust-balances/layouts/"+ids["Review"]+"/delete", url.Values{"csrf": {e.atty.csrf}, "back": {"/trust/balances"}}); !strings.Contains(r.loc, "error=") {
		t.Fatalf("balances form deleted a ledger setup: %d %s", r.code, r.loc)
	}
}

// A client never changes a trust page's layout.
func TestTrustPageLayoutsRefuseClients(t *testing.T) {
	e := newEnv(t)
	e.createUser("Cleo Client", "cleo@client.example", "", "client")
	cl := e.signIn("Cleo Client", "cleo@client.example")
	if r := cl.do("POST", "/pages/trust-ledger/panels/entries/hide", url.Values{"csrf": {cl.csrf}, "back": {"/trust/ledger"}}); r.code != http.StatusNotFound {
		t.Fatalf("client changed the trust ledger layout: %d %s", r.code, r.loc)
	}
	if r := cl.do("GET", "/api/v1/me/layouts?page=trust-ledger", nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Fatalf("client read trust setups: %d", r.code)
	}
}

// Move up passes the panel the viewer sees: on a matter with no flat fee to apply, the
// Apply flat fee panel is not offered, and Post to this matter still moves above
// Evergreen minimum in one step.
func TestTrustMatterMoveSkipsPanelsNotOffered(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Vance", nil)
	path := "/trust/matters/" + id
	edit := e.atty.must(http.StatusOK, "GET", path+"?edit=1", nil).body
	lacks(t, edit, `data-panel="apply-fee"`)
	has(t, edit, `action="/pages/trust-matter/panels/post-entry/up"`, `name="past" value="evergreen"`)
	e.atty.form("/pages/trust-matter/panels/post-entry/up", url.Values{"back": {path}, "past": {"evergreen"}})
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	if strings.Index(page, `data-panel="post-entry"`) > strings.Index(page, `data-panel="evergreen"`) {
		t.Fatal("Post to this matter did not move above Evergreen minimum")
	}
}
