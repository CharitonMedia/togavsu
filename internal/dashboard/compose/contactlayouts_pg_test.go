package compose

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func contactMain(id string, y int) dashboard.LayoutWidget {
	return dashboard.LayoutWidget{WidgetID: id, X: domain.PanelMainX, Y: y, W: domain.PanelMainW, H: domain.PanelHeight}
}

func contactSide(id string, y int, hidden bool) dashboard.LayoutWidget {
	return dashboard.LayoutWidget{WidgetID: id, X: domain.PanelSideX, Y: y, W: domain.PanelSideW, H: domain.PanelHeight, Hidden: hidden}
}

// The contact screens (list, contact page, new contact) keep each user's arrangement in
// the same layout store as the matter page. Staff arrange them like anyone else, an
// agent reads and writes them through the API, and one person's arrangement never
// changes another's.
func TestContactScreensArrangePerUser(t *testing.T) {
	e := newEnv(t)
	contact := str(t, e.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Lane", "family_name": "Synthetic"}).json, "id")
	list, page, fresh := "/practice/contacts", "/practice/contacts/"+contact, "/practice/contacts/new"

	// Every screen is listed for agents.
	pages := e.staff.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body
	has(t, pages, `"id":"practice-contacts"`, `"id":"practice-contact"`, `"id":"practice-contact-new"`)

	// The standard setup draws each screen in its old order, with the setup bar.
	body := e.staff.must(http.StatusOK, "GET", list, nil).body
	has(t, body, `id="page-setups" data-page="practice-contacts"`, `id="edit-layout"`, "Lane Synthetic", `href="/practice/contacts/new"`)
	before(t, body, `data-panel="new"`, `data-panel="list"`)
	body = e.staff.must(http.StatusOK, "GET", page, nil).body
	has(t, body, `id="page-setups" data-page="practice-contact"`, `id="panel-contact-identity"`, `id="edit-history"`)
	before(t, body, `data-panel="contact.identity"`, `data-panel="contact.info"`)
	before(t, body, `data-panel="contact.info"`, `data-panel="contact.custom_fields"`)
	before(t, body, `data-panel="contact.custom_fields"`, `data-panel="contact.matters"`)
	before(t, body, `data-panel="contact.matters"`, `data-panel="contact.history"`)
	body = e.staff.must(http.StatusOK, "GET", fresh, nil).body
	has(t, body, `id="page-setups" data-page="practice-contact-new"`, `id="contact-capture-form"`, `<form class="contact-form" id="contact-form"`, "Before you save")
	before(t, body, `data-panel="capture"`, `data-panel="form"`)
	before(t, body, `data-panel="form"`, `data-panel="tips"`)
	before(t, body, `data-panel="tips"`, `data-panel="sensitive"`)

	// Customize mode, for staff: every panel has its buttons and the hint shows.
	for path, id := range map[string]string{list + "?edit=1": "practice-contacts", page + "?edit=1": "practice-contact", fresh + "?edit=1": "practice-contact-new"} {
		body := e.staff.must(http.StatusOK, "GET", path, nil).body
		has(t, body, `id="customize-hint"`, `id="hidden-panels"`, `action="/pages/`+id+`/panels/`)
	}
	has(t, e.staff.must(http.StatusOK, "GET", page+"?edit=1", nil).body, `action="/pages/practice-contact/panels/contact.history/hide"`)

	// An agent writes the staff member's list layout: the list first, then New.
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=practice-contacts", map[string]any{"widgets": widgets(contactMain("list", 0), contactMain("new", 1))})
	before(t, e.staff.must(http.StatusOK, "GET", list, nil).body, `data-panel="list"`, `data-panel="new"`)
	before(t, e.atty.must(http.StatusOK, "GET", list, nil).body, `data-panel="new"`, `data-panel="list"`)

	// Matters first, edit history hidden, on the contact page.
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=practice-contact", map[string]any{"widgets": widgets(
		contactMain("contact.matters", 0), contactMain("contact.identity", 1), contactMain("contact.info", 2), contactMain("contact.custom_fields", 3), contactSide("contact.history", 0, true))})
	body = e.staff.must(http.StatusOK, "GET", page, nil).body
	before(t, body, `data-panel="contact.matters"`, `data-panel="contact.identity"`)
	lacks(t, body, `data-panel="contact.history"`)
	has(t, body, `class="contact-hub one"`)
	working := e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page=practice-contact", nil).body
	has(t, working, `"widget_id":"contact.history"`, `"hidden":true`)
	has(t, e.atty.must(http.StatusOK, "GET", page, nil).body, `data-panel="contact.history"`)

	// Tips hidden on the new contact form; the form still posts and the paste tool stays.
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=practice-contact-new", map[string]any{"widgets": widgets(
		contactMain("form", 0), contactMain("capture", 1), contactSide("tips", 0, true), contactSide("sensitive", 1, false))})
	body = e.staff.must(http.StatusOK, "GET", fresh, nil).body
	lacks(t, body, `data-panel="tips"`)
	before(t, body, `data-panel="form"`, `data-panel="capture"`)
	has(t, body, `id="contact-capture-form"`, `action="/practice/contacts"`)
	has(t, e.atty.must(http.StatusOK, "GET", fresh, nil).body, `data-panel="tips"`)

	// The Customize buttons work for staff and return to the screen in Customize mode.
	r := e.staff.form("/pages/practice-contacts/panels/new/hide", url.Values{"back": {list}})
	if !strings.HasPrefix(r.loc, list+"?") || !strings.Contains(r.loc, "edit=1") || strings.Contains(r.loc, "error=") {
		t.Fatalf("hide went to %s", r.loc)
	}
	lacks(t, e.staff.must(http.StatusOK, "GET", list, nil).body, `data-panel="new"`)
	has(t, e.staff.must(http.StatusOK, "GET", list+"?edit=1", nil).body, `action="/pages/practice-contacts/panels/new/show"`)
	r = e.staff.form("/pages/practice-contact/panels/contact.identity/side", url.Values{"back": {page}})
	if !strings.HasPrefix(r.loc, page+"?") || strings.Contains(r.loc, "error=") {
		t.Fatalf("move went to %s", r.loc)
	}
	side := e.staff.must(http.StatusOK, "GET", page, nil).body
	has(t, side[strings.Index(side, `class="contact-col contact-side"`):], `data-panel="contact.identity"`)
}

// A client-only user cannot read or change a contact screen's layout.
func TestContactScreenLayoutsRefuseClients(t *testing.T) {
	e := newEnv(t)
	e.createUser("Cora Client", "cora@client.example", "", domain.RoleClient)
	cl := e.signIn("Cora Client", "cora@client.example")
	for _, id := range []string{"practice-contacts", "practice-contact", "practice-contact-new"} {
		if r := cl.do("POST", "/pages/"+id+"/panels/new/hide", url.Values{"csrf": {cl.csrf}, "back": {"/practice/contacts"}}); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
			t.Fatalf("client changed the %s layout: %d %s", id, r.code, r.loc)
		}
		if r := cl.do("GET", "/api/v1/me/layout?page="+id, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
			t.Fatalf("client read the %s layout: %d", id, r.code)
		}
	}
}
