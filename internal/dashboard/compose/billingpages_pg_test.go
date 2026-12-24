package compose

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A payment's page draws its panels with the setup bar, and the Payments list links to it.
func TestPaymentScreenDrawsPanels(t *testing.T) {
	e := newEnv(t)
	id, _, clientID := e.matter("Estate of Quarry", nil)
	pay := str(t, e.atty.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": clientID, "matter_id": id,
		"amount_cents": 50_00, "destination": "operating", "method": "check"}).json, "id")
	has(t, e.atty.must(http.StatusOK, "GET", "/billing/payments", nil).body, `href="/billing/payments/`+pay+`"`)
	page := e.atty.must(http.StatusOK, "GET", "/billing/payments/"+pay, nil).body
	has(t, page, `data-page="billing-payment"`, `id="page-setups"`, `data-panel="summary"`, `data-panel="refund"`, `data-panel="reverse"`, "Estate of Quarry")
	lacks(t, page, `data-panel="finish"`, `data-panel="refunds"`)
	has(t, layoutPages(t, e.staff), `"id":"billing-payment"`)
}

// Every billing screen draws its panels on the page layout, with the setup bar and, in
// Customize, each panel's buttons, in the order the screen had before it had panels.
func TestBillingScreensDrawPanels(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Pell", nil)
	inv, number := e.invoice(id)
	for _, s := range []struct {
		path   string
		page   string
		panels []string
		wants  []string
	}{
		{"/billing", "billing-generate", []string{"flat-fees", "hourly"}, []string{"Flat-fee matters", "Hourly and mixed matters with unbilled work"}},
		{"/billing/invoices", "billing-invoices", []string{"invoices"}, []string{number}},
		{"/billing/invoices/" + inv, "billing-invoice", []string{"summary", "draft", "notes", "void", "history"}, []string{"Balance due", "Save draft", "Send by email"}},
		{"/billing/payments", "billing-payments", []string{"payments"}, []string{"No payments."}},
		{"/billing/reports/ar-aging", "billing-reports", []string{"options", "rows"}, []string{"As of", "Export CSV"}},
		{"/billing/expenses", "billing-expenses", []string{"bulk", "recent"}, []string{"New expense", "Record all rows"}},
	} {
		body := e.atty.must(http.StatusOK, "GET", s.path, nil).body
		has(t, body, s.wants...)
		has(t, body, `id="page-setups"`, `data-page="`+s.page+`"`, `id="edit-layout"`)
		last := -1
		for _, p := range s.panels {
			at := strings.Index(body, `data-panel="`+p+`"`)
			if at < 0 {
				t.Fatalf("%s lacks panel %s", s.path, p)
			}
			if at < last {
				t.Fatalf("%s draws %s out of its standard order", s.path, p)
			}
			last = at
		}
		// The standard setup is one column, as the screen was.
		has(t, body, `matter-grid billing-grid one`)
		lacks(t, body, `class="matter-side"`)
		sep := "?"
		if strings.Contains(s.path, "?") {
			sep = "&"
		}
		edit := e.atty.must(http.StatusOK, "GET", s.path+sep+"edit=1", nil).body
		has(t, edit, `id="customize-hint"`, `id="hidden-panels"`, `id="edit-done"`,
			`action="/pages/`+s.page+`/panels/`+s.panels[0]+`/hide"`, `action="/pages/`+s.page+`/panels/`+s.panels[0]+`/side"`)
	}
	// The layout pages list the billing screens for agents.
	pages := layoutPages(t, e.atty)
	has(t, pages, `"id":"billing-generate"`, `"id":"billing-invoice"`, `"id":"billing-reports"`, `"id":"hourly"`)
}

// A user arranges a billing screen and keeps named setups of it: hide, move to the
// side column, save, switch, rename, make default and delete. Each user's arrangement
// is their own, and home and the matter page keep theirs.
func TestBillingScreenArrangementAndSetups(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Wren", nil)
	e.invoice(id)
	path := "/billing/reports/ar-aging?as_of=2026-01-31"
	form := func(c *client, p string, extra url.Values) resp {
		t.Helper()
		v := url.Values{"back": {path}}
		for k, vs := range extra {
			v[k] = vs
		}
		r := c.form(p, v)
		if !strings.HasPrefix(r.loc, "/billing/reports/ar-aging?") || !strings.Contains(r.loc, "as_of=2026-01-31") {
			t.Fatalf("POST %s went to %s", p, r.loc)
		}
		return r
	}

	// Move the options to the side column and hide nothing: two columns now, the
	// filter kept on reload.
	form(e.atty, "/pages/billing-reports/panels/options/side", nil)
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, `class="matter-side"`, `value="2026-01-31"`)
	side := page[strings.Index(page, `class="matter-side"`):]
	has(t, side, `data-panel="options"`)
	form(e.atty, "/pages/billing-reports/layouts", url.Values{"name": {"Filters aside"}})

	// Hide the rows and save a second setup.
	form(e.atty, "/pages/billing-reports/panels/rows/hide", nil)
	lacks(t, e.atty.must(http.StatusOK, "GET", path, nil).body, `data-panel="rows"`)
	has(t, e.atty.must(http.StatusOK, "GET", path+"&edit=1", nil).body, `action="/pages/billing-reports/panels/rows/show"`)
	form(e.atty, "/pages/billing-reports/layouts", url.Values{"name": {"Options only"}})
	// Another user's screen is untouched.
	has(t, e.staff.must(http.StatusOK, "GET", path, nil).body, `data-panel="rows"`)

	setups := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=billing-reports", nil))
	if len(setups) != 2 {
		t.Fatalf("setups %v", setups)
	}
	ids := map[string]string{}
	for _, s := range setups {
		ids[s["name"].(string)] = s["id"].(string)
	}

	// Switch with the picker, then open the other from Manage setups.
	form(e.atty, "/pages/billing-reports/reset", url.Values{"layout_id": {ids["Filters aside"]}})
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, `data-panel="rows"`, "Showing Filters aside")
	form(e.atty, "/pages/billing-reports/layouts/"+ids["Options only"]+"/apply", nil)
	lacks(t, e.atty.must(http.StatusOK, "GET", path, nil).body, `data-panel="rows"`)

	// The setups belong to the reports screen: the same setup is not found on another.
	if r := e.atty.do("POST", "/pages/billing-invoices/layouts/"+ids["Options only"]+"/apply", url.Values{"csrf": {e.atty.csrf}, "back": {"/billing/invoices"}}); !strings.Contains(r.loc, "error=") {
		t.Fatalf("a reports setup opened on invoices: %d %s", r.code, r.loc)
	}

	// Make default: it opens now and on load; rename and delete the other.
	r := form(e.atty, "/pages/billing-reports/layouts/"+ids["Filters aside"]+"/default", nil)
	if !strings.Contains(r.loc, "notice=") {
		t.Fatalf("make default: %s", r.loc)
	}
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Filters aside", "Filters aside (default)", `data-panel="rows"`)
	form(e.atty, "/pages/billing-reports/layouts/"+ids["Options only"]+"/rename", url.Values{"name": {"Just options"}})
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, "Just options")
	form(e.atty, "/pages/billing-reports/layouts/"+ids["Options only"]+"/delete", nil)
	if s := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=billing-reports", nil)); len(s) != 1 || s[0]["name"] != "Filters aside" {
		t.Fatalf("after delete %v", s)
	}

	// Standard brings back the screen's own arrangement.
	form(e.atty, "/pages/billing-reports/reset", url.Values{"layout_id": {string(dashboard.RoleOptionID)}})
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `class="matter-side"`)

	// Home and the matter page keep their own layouts.
	if ls := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts", nil)); len(ls) != 0 {
		t.Fatalf("home lists billing setups: %v", ls)
	}
	if ls := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter", nil)); len(ls) != 0 {
		t.Fatalf("the matter page lists billing setups: %v", ls)
	}
}

// A client sees an invoice shared with them in its standard arrangement with no setup
// controls, and cannot change a billing screen's layout.
func TestBillingScreenLayoutsRefuseClients(t *testing.T) {
	e := newEnv(t)
	e.createUser("Cora Client", "cora@client.example", "", domain.RoleClient)
	cl := e.signIn("Cora Client", "cora@client.example")
	if r := cl.do("POST", "/pages/billing-invoices/panels/invoices/hide", url.Values{"csrf": {cl.csrf}, "back": {"/billing/invoices"}}); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Fatalf("client changed a billing layout: %d %s", r.code, r.loc)
	}
	if r := cl.do("GET", "/api/v1/me/layouts?page=billing-invoices", nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Fatalf("client read billing setups: %d", r.code)
	}
}

// Move up on the invoice screen passes the shown panel above, even when the screen
// leaves out panels between them (no payments on this invoice).
func TestBillingInvoiceMoveSkipsPanelsLeftOut(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Fenn", nil)
	inv, _ := e.invoice(id)
	path := "/billing/invoices/" + inv
	edit := e.atty.must(http.StatusOK, "GET", path+"?edit=1", nil).body
	lacks(t, edit, `data-panel="payments"`)
	order := regexp.MustCompile(`data-panel="([a-z-]+)"`).FindAllStringSubmatch(edit[:strings.Index(edit, `id="hidden-panels"`)], -1)
	var shown []string
	for _, m := range order {
		shown = append(shown, m[1])
	}
	at := slices.Index(shown, "void")
	if at < 1 {
		t.Fatalf("panels %v", shown)
	}
	above := shown[at-1]
	has(t, edit, `action="/pages/billing-invoice/panels/void/up" class="inline panel-op"><input type="hidden" name="csrf" value="`+e.atty.csrf+`"><input type="hidden" name="back" value="`+path+`"><input type="hidden" name="past" value="`+above+`">`)
	e.atty.form("/pages/billing-invoice/panels/void/up", url.Values{"back": {path}, "past": {above}})
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	if strings.Index(page, `data-panel="void"`) > strings.Index(page, `data-panel="`+above+`"`) {
		t.Fatalf("void did not pass %s", above)
	}
}

// At phone width the billing panels stack each table row with its column names and
// keep every control and fieldset inside the panel (the visual QC run measures it);
// here the labels and the served styles are checked.
func TestBillingPanelsFitPhoneWidth(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Lark", nil)
	e.atty.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": id, "worked_on": firmToday(), "increments": 4,
		"description": "Synthetic review of the inventory", "activity_type_id": e.activityID, "billable": true, "rate_cents": 300_00})
	draft := items(t, e.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": id}))[0]["id"].(string)
	page := e.atty.must(http.StatusOK, "GET", "/billing/invoices/"+draft, nil).body
	has(t, page, `data-panel="draft"`, `<td data-label="Description"><input name="line.0.description"`, `<td data-label="Amount" class="num"><input name="line.0.amount"`)
	has(t, e.atty.must(http.StatusOK, "GET", "/billing/expenses", nil).body, `<td data-label="Description"><input name="items.0.description"`)
	has(t, e.atty.must(http.StatusOK, "GET", "/billing/reports/ar-aging", nil).body, `<thead>`)
	css := e.atty.must(http.StatusOK, "GET", "/ui/static/app.css", nil).body
	has(t, css, ".area-billing .billing-grid fieldset{min-width:0;max-width:100%;box-sizing:border-box}",
		".area-billing .billing-grid td[data-label]::before{content:attr(data-label)")
}

// The Overdue panel keeps the warning card it had before panels (a red border and
// heading), in the standard setup and in Customize.
func TestBillingOverduePanelKeepsWarning(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Quill", nil)
	old := time.Now().UTC().AddDate(0, 0, -120).Format("2006-01-02")
	e.atty.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{
		"matter_id": id, "worked_on": old, "increments": 10,
		"description": "Synthetic drafting", "activity_type_id": e.activityID, "billable": true, "rate_cents": 300_00})
	inv := items(t, e.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": id}))[0]["id"].(string)
	e.atty.must(http.StatusOK, "PATCH", "/api/v1/invoices/"+inv, map[string]any{"issued_on": old})
	e.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/approve", nil)
	e.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/send", map[string]any{"deliver": "file"})
	for _, path := range []string{"/billing/invoices", "/billing/invoices?edit=1"} {
		body := e.atty.must(http.StatusOK, "GET", path, nil).body
		has(t, body, `<section class="card panel warn" id="panel-overdue" data-panel="overdue">`, `href="/billing/invoices/`+inv+`"`)
		// Only Overdue carries the warning.
		lacks(t, body, `class="card panel warn" id="panel-invoices"`)
	}
}
