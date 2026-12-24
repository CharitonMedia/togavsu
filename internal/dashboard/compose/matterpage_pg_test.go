package compose

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// idInput finds a form field that takes a raw user or contact id.
var idInput = regexp.MustCompile(`name="[^"]*(user_id|contact_id)[^"]*"`)

func has(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Fatalf("page lacks %q:\n%.6000s", w, body)
		}
	}
}

func lacks(t *testing.T, body string, nots ...string) {
	t.Helper()
	for _, n := range nots {
		if strings.Contains(body, n) {
			t.Fatalf("page has %q:\n%.6000s", n, body)
		}
	}
}

// The matter page on the Unified layout: header, actions, tabs and panels; Details
// saved one field at a time; people chosen by name; and no raw id inputs anywhere.
func TestMatterPageHeaderActionsPanelsAndPickers(t *testing.T) {
	e := newEnv(t)
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	id, number, clientID := e.matter("Estate of Penrose", nil)
	path := "/practice/matters/" + id
	e.invoice(id)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{"trust_account_id": e.account, "client_id": clientID, "matter_id": id,
		"entry_type": "deposit", "amount_cents": 1250_00, "method": "check", "description": "Synthetic retainer"})
	start := time.Now().Truncate(time.Hour).Add(48 * time.Hour).UTC()
	e.atty.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Hearing on accounts", "kind": "court_date", "matter_id": id,
		"starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339), "all_day": false, "attendee_user_ids": []string{e.atty.id}})

	// Inline edit: assigned staff is chosen by name and saved on its own, audited like the
	// full edit form.
	r := e.atty.form(path+"/field", url.Values{"field": {"assigned_staff"}, "value": {e.staff.id}})
	if !strings.Contains(r.loc, "tab=overview") || !strings.Contains(r.loc, "notice=") {
		t.Fatalf("field save went to %s", r.loc)
	}
	e.atty.form(path+"/field", url.Values{"field": {"flat_fee"}, "value": {"1,500.00"}})
	// A refused value comes back as a plain sentence beside the field, not problem+json.
	if bad := e.atty.do("POST", path+"/field", url.Values{"csrf": {e.atty.csrf}, "field": {"flat_fee"}, "value": {"lots"}}); bad.code != http.StatusSeeOther || !strings.Contains(bad.loc, "field=flat_fee") || !strings.Contains(bad.loc, "field_error=") {
		t.Fatalf("a bad amount saved: %d %s", bad.code, bad.loc)
	}
	if bad := e.atty.do("POST", path+"/field", url.Values{"csrf": {e.atty.csrf}, "field": {"number"}, "value": {"X"}}); bad.code < 400 || bad.code >= 500 {
		t.Fatalf("an unknown field saved: %d", bad.code)
	}
	hist := e.atty.must(http.StatusOK, "GET", "/api/v1/matters/"+id+"/history", nil)
	has(t, hist.body, "assigned_staff_id", "flat_fee_cents")

	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	// Dates read as the staff pages show them, in the firm's time zone.
	when := start.In(chicago).Format("Jan 2, 2006 3:04 PM")
	opened := regexp.MustCompile(`Opened <b>([^<]+)</b>`).FindStringSubmatch(page)
	if opened == nil {
		t.Fatal("no opened date")
	}
	if _, err := time.Parse("Jan 2, 2006", opened[1]); err != nil {
		t.Fatalf("opened date %q: %v", opened[1], err)
	}
	has(t, page, `<span class="when">`+when+`</span> <a href="/calendar/events/`)
	lacks(t, page, "Practice area for Also asked about")
	has(t, page, "Also asked about (practice area)")
	// Trust balance shows once: in its own panel, not in At a glance.
	if n := strings.Count(page, "$1,250.00"); n != 1 {
		t.Fatalf("trust balance shows %d times", n)
	}
	has(t, page,
		// Header: number, name, type, billing, opened, lead attorney and assigned staff.
		"Matter "+number, "Estate of Penrose", "<b>Probate</b>", "Hourly", "Opened <b>", "Lead attorney <b>Ada Attorney</b>", "Assigned staff <b>Sam Staff</b>",
		// Actions, each to an existing page.
		`href="/calendar?matter_id=`+id+`" id="act-event"`, `href="/practice/matters/`+id+`/files" id="act-document"`,
		`href="/practice/matters/`+id+`?tab=notes#note-form" id="act-note"`, `href="/billing/time/log?matter_id=`+id+`" data-popout="/billing/ui/log-time?matter_id=`+id+`" id="act-time"`,
		`href="/practice/matters/`+id+`/close" id="act-close"`,
		// Tabs and the overview's panels.
		">Overview<", ">People<", ">Notes<", ">Documents<", ">Time and billing<", ">Trust<", ">Calendar<", ">Conflicts<", ">Timeline<",
		`data-panel="glance"`, `data-panel="details"`, `data-panel="upcoming"`, `data-panel="description"`, `data-panel="activity"`,
		`data-panel="people"`, `data-panel="trust-balance"`, `data-panel="custom-fields"`, `data-panel="markers"`,
		"Hearing on accounts", "$1,250.00", "$1,500.00", `id="page-setups"`, `id="edit-layout"`)
	for _, tab := range []struct {
		tab   string
		wants []string
	}{
		{"people", []string{`data-panel="parties"`, `name="party_contact"`, "Client Penrose"}},
		{"notes", []string{`data-panel="notes"`, `id="note-form"`}},
		{"documents", []string{`data-panel="documents"`, "Open files"}},
		{"time", []string{`data-panel="time-entries"`, `data-panel="invoices"`, "Synthetic drafting"}},
		{"trust", []string{`data-panel="trust-activity"`, "Synthetic retainer", "$1,250.00"}},
		{"calendar", []string{`data-panel="events"`, "Hearing on accounts", "<td>" + when + "</td>"}},
		{"conflicts", []string{`data-panel="conflicts"`, "Run conflict check"}},
		{"timeline", []string{`data-panel="timeline"`, `data-panel="history"`, "Edit history"}},
	} {
		has(t, e.atty.must(http.StatusOK, "GET", path+"?tab="+tab.tab, nil).body, tab.wants...)
	}

	// People are added by name: find narrows the list, the picker posts the person.
	pat := str(t, e.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Pat", "family_name": "Witness"}).json, "id")
	found := e.atty.must(http.StatusOK, "GET", path+"?tab=people&find=witness", nil).body
	has(t, found, `<option value="`+pat+`">Pat Witness</option>`)
	lacks(t, found, ">Client Penrose</option>")
	r = e.atty.form(path+"/parties", url.Values{"party_contact": {pat}, "role": {"witness"}})
	if r.loc != path+"?tab=people" {
		t.Fatalf("party add went to %s", r.loc)
	}
	has(t, e.atty.must(http.StatusOK, "GET", path+"?tab=people", nil).body, `>Pat Witness</a>`)

	// No raw user or contact id input on any tab, in either mode, for any staff role.
	for _, c := range []*client{e.atty, e.staff, e.admin} {
		for _, tab := range []string{"", "people", "notes", "documents", "time", "trust", "calendar", "conflicts", "timeline"} {
			for _, mode := range []string{"", "&edit=1"} {
				body := c.must(http.StatusOK, "GET", path+"?tab="+tab+mode, nil).body
				if m := idInput.FindString(body); m != "" {
					t.Fatalf("tab %q%s has an id input %s", tab, mode, m)
				}
			}
		}
	}
}

// A client-only user never loads the staff matter page, even for a matter they are on,
// and cannot read or change a page's layout.
func TestMatterPageRefusesClientUsers(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Quill", nil)
	e.createUser("Cora Client", "cora@client.example", "", domain.RoleClient)
	cl := e.signIn("Cora Client", "cora@client.example")
	for _, p := range []string{"/practice/matters/" + id, "/practice/matters/" + id + "?tab=trust"} {
		if r := cl.do("GET", p, nil); r.code != http.StatusNotFound {
			t.Fatalf("client GET %s: %d %.300s", p, r.code, r.body)
		}
	}
	for _, p := range []string{"/api/v1/me/layout?page=matter", "/api/v1/me/layouts?page=matter"} {
		if r := cl.do("GET", p, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
			t.Fatalf("client GET %s: %d %.300s", p, r.code, r.body)
		}
	}
	if r := cl.do("POST", "/pages/matter/panels/details/hide", url.Values{"csrf": {cl.csrf}, "back": {"/practice/matters/" + id}}); r.code != http.StatusNotFound {
		t.Fatalf("client changed the matter layout: %d", r.code)
	}
	lacks(t, cl.do("GET", "/practice/matters/"+id, nil).body, "Estate of Quill")
}

// Each user's arrangement of the matter page is kept per user, survives a reload, and
// named setups can be saved, opened, renamed, deleted and made the default. Home keeps
// its own layouts.
func TestMatterPageArrangementAndNamedSetups(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Rowe", nil)
	path := "/practice/matters/" + id
	back := url.Values{"back": {path + "?tab=overview"}}
	formBack := func(c *client, p string, extra url.Values) resp {
		t.Helper()
		v := url.Values{"back": back["back"]}
		for k, vs := range extra {
			v[k] = vs
		}
		r := c.form(p, v)
		if !strings.HasPrefix(r.loc, path+"?") {
			t.Fatalf("POST %s went to %s", p, r.loc)
		}
		return r
	}

	// Customize: hide Markers, move Recent activity up. A reload keeps both.
	r := formBack(e.atty, "/pages/matter/panels/markers/hide", nil)
	if !strings.Contains(r.loc, "edit=1") {
		t.Fatalf("panel change left Customize: %s", r.loc)
	}
	formBack(e.atty, "/pages/matter/panels/activity/up", nil)
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="markers"`)
	if strings.Index(page, `data-panel="activity"`) > strings.Index(page, `data-panel="description"`) {
		t.Fatal("Recent activity did not move up")
	}
	edit := e.atty.must(http.StatusOK, "GET", path+"?edit=1", nil).body
	has(t, edit, `id="hidden-panels"`, "Markers", `action="/pages/matter/panels/markers/show"`, `id="edit-done"`, `id="customize-hint"`)
	// Another user's page is untouched.
	has(t, e.staff.must(http.StatusOK, "GET", path, nil).body, `data-panel="markers"`)

	// Two named setups.
	formBack(e.atty, "/pages/matter/layouts", url.Values{"name": {"Hearing prep"}})
	formBack(e.atty, "/pages/matter/panels/markers/show", nil)
	formBack(e.atty, "/pages/matter/panels/glance/hide", nil)
	formBack(e.atty, "/pages/matter/layouts", url.Values{"name": {"Billing review"}})
	setups := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter", nil))
	if len(setups) != 2 {
		t.Fatalf("setups %v", setups)
	}
	ids := map[string]string{}
	for _, s := range setups {
		if s["page"] != "matter" {
			t.Fatalf("setup page %v", s)
		}
		ids[s["name"].(string)] = s["id"].(string)
	}
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, `<option value="`+ids["Hearing prep"]+`">Hearing prep</option>`, `<option value="`+ids["Billing review"]+`" selected>Billing review</option>`, "Showing Billing review")

	// Switch with the picker, then with Open in Manage setups.
	formBack(e.atty, "/pages/matter/reset", url.Values{"layout_id": {ids["Hearing prep"]}})
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="markers"`)
	has(t, page, `data-panel="glance"`, "Showing Hearing prep")
	formBack(e.atty, "/pages/matter/layouts/"+ids["Billing review"]+"/apply", nil)
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="glance"`)
	has(t, page, `data-panel="markers"`)

	// Rename and delete.
	formBack(e.atty, "/pages/matter/layouts/"+ids["Billing review"]+"/rename", url.Values{"name": {"Fees view"}})
	formBack(e.atty, "/pages/matter/layouts/"+ids["Hearing prep"]+"/delete", nil)
	setups = items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter", nil))
	if len(setups) != 1 || setups[0]["name"] != "Fees view" {
		t.Fatalf("after rename and delete %v", setups)
	}
	// Staff cannot touch the attorney's setup.
	if r := e.staff.do("POST", "/pages/matter/layouts/"+ids["Billing review"]+"/delete", url.Values{"csrf": {e.staff.csrf}, "back": {path}}); r.code == http.StatusSeeOther && !strings.Contains(r.loc, "error=") {
		t.Fatalf("staff deleted the attorney's setup: %d %s", r.code, r.loc)
	}

	// The default opens on load: make a fresh setup the default, change the page, and
	// the default is what Reset and the picker offer first; choosing it opens it now.
	formBack(e.atty, "/pages/matter/reset", url.Values{"layout_id": {string(dashboard.RoleOptionID)}})
	formBack(e.atty, "/pages/matter/panels/description/hide", nil)
	formBack(e.atty, "/pages/matter/layouts", url.Values{"name": {"Quiet"}})
	setups = items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter", nil))
	quiet := ""
	for _, s := range setups {
		if s["name"] == "Quiet" {
			quiet = s["id"].(string)
		}
	}
	// The API's set default checks page=: a matter setup is not a home layout.
	e.atty.must(http.StatusNotFound, "POST", "/api/v1/me/layouts/"+quiet+"/default?page=home", nil)
	e.atty.must(http.StatusOK, "POST", "/api/v1/me/layouts/"+ids["Billing review"]+"/default?page=matter", nil)
	formBack(e.atty, "/pages/matter/layouts/"+ids["Billing review"]+"/apply", nil)
	r = formBack(e.atty, "/pages/matter/layouts/"+quiet+"/default", nil)
	if !strings.Contains(r.loc, "notice=") {
		t.Fatalf("make default: %s", r.loc)
	}
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Quiet", "Quiet (default)", `data-panel="glance"`)
	lacks(t, page, `data-panel="description"`)
	// An agent reads the same arrangement through the API.
	working := e.atty.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter", nil)
	if !strings.Contains(working.body, `"widget_id":"description"`) || !strings.Contains(working.body, `"hidden":true`) {
		t.Fatalf("working layout API %s", working.body)
	}

	// Home is unchanged: its own layouts, none of the matter page's setups.
	home := e.atty.must(http.StatusOK, "GET", "/", nil).body
	has(t, home, `id="save-as"`, `id="saved-h"`)
	lacks(t, home, "Quiet", "Fees view")
	if ls := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts", nil)); len(ls) != 0 {
		t.Fatalf("home lists matter setups: %v", ls)
	}
}

// Upcoming dates are read on their own: a matter with more past events than the
// calendar tab lists still shows what is coming.
func TestMatterPageUpcomingAfterManyPastEvents(t *testing.T) {
	e := newEnv(t)
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ := e.matter("Estate of Hale", nil)
	path := "/practice/matters/" + id
	event := func(title string, at time.Time) {
		e.atty.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": title, "kind": "client_meeting", "matter_id": id,
			"starts_at": at.Format(time.RFC3339), "ends_at": at.Add(time.Hour).Format(time.RFC3339), "all_day": false, "attendee_user_ids": []string{e.atty.id}})
	}
	past := time.Now().Truncate(time.Hour).AddDate(0, 0, -40).UTC()
	for i := range domain.MatterPanelRows + 3 {
		event(fmt.Sprintf("Past meeting %d", i), past.Add(time.Duration(i)*time.Hour))
	}
	soon := time.Now().Truncate(time.Hour).AddDate(0, 0, 3).UTC()
	event("Hearing on the estate", soon)
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, `data-panel="upcoming"`, "Hearing on the estate", `<span class="when">`+soon.In(chicago).Format("Jan 2, 2006 3:04 PM")+`</span>`)
	panel := page[strings.Index(page, `data-panel="upcoming"`):]
	lacks(t, panel[:strings.Index(panel, "</section>")], "Past meeting")
}

// The matter page shows each time entry's amount and hours as billing does: amounts
// round half away from zero (175.55 an hour for 15 minutes is $43.89, not $43.88), and
// hours show two decimals (0.25, not 0.2; 0.75, not 0.8).
func TestMatterPageTimeMatchesBilling(t *testing.T) {
	e := newEnv(t)
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/billing.time_increment_minutes", map[string]any{"value": "15"})
	id, _, _ := e.matter("Estate of Rowe", nil)
	for _, n := range []struct {
		increments int
		what       string
	}{{1, "Quarter hour call"}, {3, "Three quarter review"}} {
		e.atty.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{
			"matter_id": id, "worked_on": time.Now().UTC().Format("2006-01-02"), "increments": n.increments,
			"description": n.what, "activity_type_id": e.activityID, "billable": true, "rate_cents": 175_55})
	}
	page := e.atty.must(http.StatusOK, "GET", "/practice/matters/"+id+"?tab=time", nil).body
	has(t, page, `<td class="num">0.25</td><td class="num">$43.89</td>`, `<td class="num">0.75</td><td class="num">$131.66</td>`)
	lacks(t, page, "$43.88", `<td class="num">0.2</td>`, `<td class="num">0.8</td>`)
}

// Move up on the matter page passes a hidden panel: hide Description, and Recent
// activity moves above the shown panel before it.
func TestMatterPageMoveUpPassesHiddenPanel(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Moss", nil)
	path := "/practice/matters/" + id
	back := url.Values{"back": {path + "?tab=overview"}}
	e.atty.form("/pages/matter/panels/description/hide", back)
	edit := e.atty.must(http.StatusOK, "GET", path+"?edit=1", nil).body
	m := regexp.MustCompile(`action="/pages/matter/panels/activity/up"[^>]*>.*?name="past" value="([a-z-]+)"`).FindStringSubmatch(edit)
	if m == nil {
		t.Fatalf("no Move up on Recent activity naming its neighbor:\n%.4000s", edit)
	}
	prev := m[1]
	if prev == "description" {
		t.Fatal("the hidden panel was named as the neighbor")
	}
	r := e.atty.form("/pages/matter/panels/activity/up", url.Values{"back": back["back"], "past": {prev}})
	if !strings.Contains(r.loc, "notice=") {
		t.Fatalf("move up went to %s", r.loc)
	}
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	if a, p := strings.Index(page, `data-panel="activity"`), strings.Index(page, `data-panel="`+prev+`"`); a < 0 || p < 0 || a > p {
		t.Fatalf("Recent activity is not above %s (%d, %d)", prev, a, p)
	}
	lacks(t, page, `data-panel="description"`)
}

// The matter page's document count is the matter's live files the viewer may read, in
// At a glance and on the Documents panel; a matter with none says 0.
func TestMatterPageCountsTheMattersFiles(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Halloway", nil)
	empty, _, _ := e.matter("Estate of Quill", nil)
	p := e.principal(e.atty)
	for _, name := range []string{"Inventory.txt", "Petition.txt"} {
		body := []byte("synthetic " + name)
		if _, err := e.app.Files.Create(context.Background(), p, files.NewFile{Name: name, MatterID: domain.ID(id), MediaType: "text/plain"},
			bytes.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
	}
	path := "/practice/matters/" + id
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, `<span class="label">Documents</span><span class="value">2</span>`)
	has(t, e.atty.must(http.StatusOK, "GET", path+"?tab=documents", nil).body, "2 documents on this matter.")
	has(t, e.atty.must(http.StatusOK, "GET", "/practice/matters/"+empty, nil).body, `<span class="label">Documents</span><span class="value">0</span>`)
	has(t, e.atty.must(http.StatusOK, "GET", "/practice/matters/"+empty+"?tab=documents", nil).body, "0 documents on this matter.")
}
