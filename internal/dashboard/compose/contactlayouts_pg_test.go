package compose

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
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
	pages := layoutPages(t, e.staff)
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

	// A capture stays reviewable when Contact details is hidden, and Customize
	// brings it back with the form.
	card := "BEGIN:VCARD\r\nVERSION:3.0\r\nN:Lovelace;Ada;;;\r\nFN:Ada Lovelace\r\nEMAIL:ada@example.test\r\nEND:VCARD\r\n"
	captured := e.staff.do("POST", "/practice/contacts/capture", url.Values{"csrf": {e.staff.csrf}, "kind": {"person"}, "text": {card}}, "X-CSRF-Token", "")
	if captured.code != http.StatusOK || !strings.Contains(captured.body, "Ada Lovelace") || !strings.Contains(captured.body, `id="contact-capture-review"`) || !strings.Contains(captured.body, `form="contact-form"`) || strings.Contains(captured.body, `id="contact-capture-apply"`) {
		t.Fatalf("capture review %d", captured.code)
	}
	link := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(regexp.MustCompile(`<a [^>]*id="edit-layout"`).FindString(captured.body))
	if link == nil {
		t.Fatal("capture has no customize link")
	}
	back := html.UnescapeString(link[1])
	if !strings.Contains(back, "capture=") {
		t.Fatalf("customize drops the capture: %s", back)
	}
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=practice-contact-new", map[string]any{"widgets": widgets(
		contactMain("capture", 0), contactMain("form", 1), contactSide("tips", 0, false), contactSide("sensitive", 1, false))})
	e.staff.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/form/hide?page=practice-contact-new", nil)
	hidden := e.staff.must(http.StatusOK, "GET", back, nil).body
	if strings.Contains(hidden, `data-panel="form"`) || !strings.Contains(hidden, "Ada Lovelace") || !strings.Contains(hidden, `id="contact-capture-apply"`) || !strings.Contains(hidden, "ada@example.test") {
		t.Fatal("a hidden contact form hid the capture review")
	}
	shown := e.staff.form("/pages/practice-contact-new/panels/form/show", url.Values{"back": {back}})
	if !strings.Contains(shown.loc, "capture=") {
		t.Fatalf("showing the form dropped the capture: %s", shown.loc)
	}
	restored := e.staff.must(http.StatusOK, "GET", shown.loc, nil).body
	if !strings.Contains(restored, `data-panel="form"`) || !strings.Contains(restored, "Ada Lovelace") || !strings.Contains(restored, "ada@example.test") {
		t.Fatal("Customize did not bring the capture back with the form")
	}
	// The fetch the page uses, with Contact details hidden, returns a review the
	// script can turn into Create. The public API does not use this path.
	e.staff.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/form/hide?page=practice-contact-new", nil)
	fetched := e.staff.do("POST", "/practice/contacts/capture", url.Values{
		"csrf": {e.staff.csrf}, "kind": {"person"}, "text": {card},
	}, "Accept", "application/json", "X-CSRF-Token", "")
	if fetched.code != http.StatusOK || !strings.Contains(fetched.body, `"capture_id"`) || !strings.Contains(fetched.body, "Ada Lovelace") {
		t.Fatalf("fetch capture %d %s", fetched.code, fetched.body)
	}
	var review struct {
		Candidates []struct {
			Fields map[string]string `json:"fields"`
			Kind   string            `json:"kind"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(fetched.body), &review); err != nil || len(review.Candidates) == 0 {
		t.Fatalf("capture json: %v %s", err, fetched.body)
	}
	create := url.Values{"csrf": {e.staff.csrf}, "kind": {review.Candidates[0].Kind}, "idempotency_key": {"capture-create-1"}}
	for name, value := range review.Candidates[0].Fields {
		create.Set(name, value)
	}
	made := e.staff.do("POST", "/practice/contacts", create, "X-CSRF-Token", "")
	if made.code != http.StatusSeeOther || !strings.Contains(made.loc, "/practice/contacts/") {
		t.Fatalf("create from the hidden-form review: %d %s %s", made.code, made.loc, made.body)
	}
}

// The editable contact form is what Create posts, for the page the server drew and
// for the review the page fetches. A correction and a cleared email are what is saved.
func TestContactCaptureUsesLiveForm(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" || os.Getenv("CHROME") == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES and CHROME are not set")
	}
	e := newEnv(t)
	u, _ := url.Parse(e.srv.URL)
	var cookies []map[string]string
	for _, ck := range e.staff.http.Jar.Cookies(u) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	raw, _ := json.Marshal(map[string]any{"base": e.srv.URL, "cookies": cookies})
	plan := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(plan, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/contact-capture.mjs", plan)
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("contact capture browser case: %v", err)
	}
}

// A refused create keeps the review when Contact details is hidden. One case
// corrects the phone and saves. Another cancels, and the old address cannot restore it.
func TestRejectedCaptureCreateStaysReviewable(t *testing.T) {
	e := newEnv(t)
	e.staff.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/form/hide?page=practice-contact-new", nil)
	card := "BEGIN:VCARD\r\nVERSION:3.0\r\nN:Lovelace;Ada;;;\r\nFN:Ada Lovelace\r\nEMAIL:ada.fix@example.test\r\nEND:VCARD\r\n"
	open := func(text string) (string, string) {
		t.Helper()
		res := e.staff.do("POST", "/practice/contacts/capture", url.Values{"csrf": {e.staff.csrf}, "kind": {"person"}, "text": {text}}, "X-CSRF-Token", "")
		if res.code != http.StatusOK || !strings.Contains(res.body, `id="contact-capture-apply"`) {
			t.Fatalf("hidden review %d", res.code)
		}
		link := regexp.MustCompile(`id="edit-layout"[^>]*href="([^"]+)"`).FindStringSubmatch(res.body)
		if link == nil {
			link = regexp.MustCompile(`href="([^"]+)"[^>]*id="edit-layout"`).FindStringSubmatch(res.body)
		}
		if link == nil || !strings.Contains(link[1], "capture=") {
			t.Fatal("review has no address")
		}
		q, _ := url.Parse(html.UnescapeString(link[1]))
		return q.Query().Get("capture"), html.UnescapeString(link[1])
	}
	capID, back := open(card)
	bad := e.staff.do("POST", "/practice/contacts", url.Values{
		"csrf": {e.staff.csrf}, "kind": {"person"}, "capture": {capID}, "given_name": {"Ada"}, "family_name": {"Lovelace"},
		"email": {"ada.fix@example.test"}, "phone_1": {"12"}, "idempotency_key": {"reject-create-1"},
	}, "X-CSRF-Token", "")
	if bad.code != http.StatusUnprocessableEntity || !strings.Contains(bad.body, "Ada Lovelace") || !strings.Contains(bad.body, "capture="+url.QueryEscape(capID)) || !strings.Contains(bad.body, `action="/practice/contacts/capture/cancel"`) {
		t.Fatalf("rejected create %d %s", bad.code, bad.body)
	}
	fixed := e.staff.do("POST", "/practice/contacts", url.Values{
		"csrf": {e.staff.csrf}, "kind": {"person"}, "capture": {capID}, "given_name": {"Ada"}, "family_name": {"Lovelace"},
		"email": {"ada.fix@example.test"}, "phone_1": {"(660) 555-0142"}, "idempotency_key": {"reject-create-2"},
	}, "X-CSRF-Token", "")
	if fixed.code != http.StatusSeeOther || !strings.Contains(fixed.loc, "/practice/contacts/") {
		t.Fatalf("corrected create %d %s %s", fixed.code, fixed.loc, fixed.body)
	}
	capID, back = open("BEGIN:VCARD\r\nVERSION:3.0\r\nN:Cancel;Cara;;;\r\nFN:Cara Cancel\r\nEMAIL:cara.cancel@example.test\r\nEND:VCARD\r\n")
	refused := e.staff.do("POST", "/practice/contacts", url.Values{
		"csrf": {e.staff.csrf}, "kind": {"person"}, "capture": {capID}, "given_name": {"Cara"}, "family_name": {"Cancel"},
		"phone_1": {"12"}, "idempotency_key": {"reject-create-3"},
	}, "X-CSRF-Token", "")
	if refused.code != http.StatusUnprocessableEntity || !strings.Contains(refused.body, "Cara Cancel") {
		t.Fatalf("second rejection %d", refused.code)
	}
	cancelled := e.staff.do("POST", "/practice/contacts/capture/cancel", url.Values{"csrf": {e.staff.csrf}, "capture": {capID}}, "X-CSRF-Token", "")
	if cancelled.code != http.StatusSeeOther {
		t.Fatalf("cancel %d %s", cancelled.code, cancelled.body)
	}
	if strings.Contains(e.staff.must(http.StatusOK, "GET", back, nil).body, "Cara Cancel") {
		t.Fatal("cancel left the review at its address")
	}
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
