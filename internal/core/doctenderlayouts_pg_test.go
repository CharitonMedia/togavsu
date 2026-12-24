package core

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// dtHas fails unless body holds every part.
func dtHas(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Fatalf("page lacks %q", p)
		}
	}
}

// dtLacks fails if body holds any part.
func dtLacks(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(body, p) {
			t.Fatalf("page has %q", p)
		}
	}
}

// dtOrder fails unless the panels appear in body in this order.
func dtOrder(t *testing.T, body string, panels ...string) {
	t.Helper()
	at := -1
	for _, id := range panels {
		i := strings.Index(body, `data-panel="`+id+`"`)
		if i < 0 || i < at {
			t.Fatalf("panel %s is missing or out of order in %v", id, panels)
		}
		at = i
	}
}

// main and side places a panel in a page layout the way agents write it through
// PUT /api/v1/me/layout?page=: x 0 width 8 is the main column, x 8 width 4 the side.
func dtMain(id string, y int, hidden bool) map[string]any {
	return map[string]any{"widget_id": id, "x": 0, "y": y, "w": 8, "h": 1, "hidden": hidden}
}

func dtSide(id string, y int) map[string]any {
	return map[string]any{"widget_id": id, "x": 8, "y": y, "w": 4, "h": 1}
}

// The four Doc Tender screens (review queue, a review item, the guide and the admin
// settings page) draw their panels in the standard arrangement with the setup bar.
// Each user, staff included, arranges the screens they can open through the same
// layout API agents use, and the change reaches only that user. The admin page keeps
// layouts for admins only. Arranging a review item never changes its form.
func TestDocTenderScreensArrange(t *testing.T) {
	prov := NewProvider()
	defer prov.Close()
	d := newDocs(t, func(c *Config) {
		c.ProviderURLs = map[string]string{"openai": prov.URL()}
		c.NoBackground = true
	})
	d.useProvider()
	matter, _ := d.matter("Synthetic Layout Matter", "", nil)
	d.upload(d.staff, matter, "cut-off.pdf", "application/pdf", DamagedPDF(), nil)
	d.drain()
	var exception string
	for _, ex := range items(t, d.atty.must(http.StatusOK, "GET", "/api/v1/doc-tender/exceptions?status=open", nil)) {
		exception = ex["id"].(string)
	}
	if exception == "" {
		t.Fatal("no open Doc Tender exception for the damaged file")
	}

	// Agents see every page a user may arrange; the admin page only for an admin.
	for _, c := range []*client{d.atty, d.staff} {
		pages := layoutPages(t, c)
		dtHas(t, pages, `"id":"doctender-review"`, `"id":"doctender-item"`, `"id":"doctender-guide"`, `"id":"decide"`, `"id":"reads"`)
		dtLacks(t, pages, `"id":"doctender-admin"`)
	}
	dtHas(t, layoutPages(t, d.admin), `"id":"doctender-admin"`, `"id":"spend"`)

	// The review queue: standard order, then this attorney's arrangement.
	review := "/doc-tender/review"
	page := d.atty.must(http.StatusOK, "GET", review, nil).body
	dtHas(t, page, `id="page-setups" data-page="doctender-review"`, `class="matter-grid dt-grid one"`, "Damaged file", `href="/doc-tender/review/`+exception+`"`)
	dtOrder(t, page, "about", "filter", "items")
	dtHas(t, d.atty.must(http.StatusOK, "GET", review+"?edit=1", nil).body, `id="customize-hint"`, `action="/pages/doctender-review/panels/about/hide"`, `id="hidden-panels"`)
	d.atty.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=doctender-review", map[string]any{"widgets": []any{
		dtMain("items", 0, false), dtMain("filter", 1, false), dtMain("about", 2, true)}})
	page = d.atty.must(http.StatusOK, "GET", review, nil).body
	dtOrder(t, page, "items", "filter")
	dtLacks(t, page, `data-panel="about"`)
	dtHas(t, page, "Damaged file")
	// The admin's queue is untouched.
	dtOrder(t, d.admin.must(http.StatusOK, "GET", review, nil).body, "about", "filter", "items")

	// A review item: no evidence panel for a damaged file; the form stays whole when
	// the attorney moves Decide to the side column and hides the best answer.
	item := "/doc-tender/review/" + exception
	page = d.atty.must(http.StatusOK, "GET", item, nil).body
	dtHas(t, page, `data-page="doctender-item"`, `action="`+item+`" class="dt-resolve"`, "Keep as is", "Save decision")
	dtLacks(t, page, `data-panel="evidence"`)
	dtOrder(t, page, "file", "best", "decide")
	d.atty.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=doctender-item", map[string]any{"widgets": []any{
		dtMain("file", 0, false), dtMain("best", 1, true), dtSide("decide", 0)}})
	page = d.atty.must(http.StatusOK, "GET", item, nil).body
	dtLacks(t, page, `data-panel="best"`)
	dtOrder(t, page, "file", "decide")
	dtHas(t, page, `<aside class="matter-side"`, `action="`+item+`" class="dt-resolve"`, `name="action" value="accept"`, "Save decision")
	if strings.Index(page, `<aside class="matter-side"`) > strings.Index(page, `data-panel="decide"`) {
		t.Fatal("Decide is not in the side column")
	}
	dtOrder(t, d.admin.must(http.StatusOK, "GET", item, nil).body, "file", "best", "decide")

	// The guide: staff arrange it too, and only their copy changes.
	guide := "/doc-tender/guide"
	dtOrder(t, d.staff.must(http.StatusOK, "GET", guide, nil).body, "reads", "names", "category", "queue", "setup")
	d.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=doctender-guide", map[string]any{"widgets": []any{
		dtMain("queue", 0, false), dtMain("names", 1, false), dtMain("category", 2, false), dtMain("setup", 3, false), dtMain("reads", 4, true)}})
	page = d.staff.must(http.StatusOK, "GET", guide, nil).body
	dtHas(t, page, `data-page="doctender-guide"`)
	dtOrder(t, page, "queue", "names", "category", "setup")
	dtLacks(t, page, `data-panel="reads"`)
	dtOrder(t, d.atty.must(http.StatusOK, "GET", guide, nil).body, "reads", "names", "category", "queue", "setup")

	// The admin settings page: admins only.
	settings := "/admin/doc-tender"
	page = d.admin.must(http.StatusOK, "GET", settings, nil).body
	dtHas(t, page, `data-page="doctender-admin"`, `action="/admin/doc-tender/naming"`, `action="/admin/doc-tender/categories"`, `action="/admin/doc-tender/document-types"`)
	rejected := d.admin.do("POST", "/admin/doc-tender/naming", url.Values{"csrf": {d.admin.csrf}, "pattern": {"<status>.txt"}})
	if rejected.code != http.StatusUnprocessableEntity || !strings.Contains(rejected.body, `href="/admin/doc-tender?edit=1"`) {
		t.Fatalf("rejected naming form returns Customize to the POST path: %d", rejected.code)
	}
	if followed := d.admin.must(http.StatusOK, "GET", "/admin/doc-tender?edit=1", nil).body; !strings.Contains(followed, `data-page="doctender-admin"`) || !strings.Contains(followed, "Naming pattern") {
		t.Fatal("Customize after a rejected naming form did not open the admin page")
	}
	dtOrder(t, page, "status", "naming", "categories", "document-types", "spend")
	d.admin.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=doctender-admin", map[string]any{"widgets": []any{
		dtMain("spend", 0, false), dtMain("status", 1, false), dtMain("naming", 2, false), dtSide("categories", 0)}})
	page = d.admin.must(http.StatusOK, "GET", settings, nil).body
	dtOrder(t, page, "spend", "status", "naming", "categories")
	dtHas(t, page, `<aside class="matter-side"`)
	d.atty.must(http.StatusNotFound, "PUT", "/api/v1/me/layout?page=doctender-admin", map[string]any{"widgets": []any{dtMain("spend", 0, false)}})
	working := d.admin.must(http.StatusOK, "GET", "/api/v1/me/layout?page=doctender-admin", nil).body
	dtHas(t, working, `"widget_id":"categories"`)
}
