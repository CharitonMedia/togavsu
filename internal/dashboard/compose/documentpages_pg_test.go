package compose

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// before reports that a comes before b in body.
func before(t *testing.T, body, a, b string) {
	t.Helper()
	i, j := strings.Index(body, a), strings.Index(body, b)
	if i < 0 || j < 0 || i > j {
		t.Fatalf("%q is not before %q (%d, %d)", a, b, i, j)
	}
}

// A matter's Files tab and the storage page draw their panels in the standard
// arrangement with the setup bar; a user hides and moves panels, keeps named setups
// of the page, switches between them and opens a default, all without touching another
// user's page, the matter page or home.
func TestDocumentPagesArrangeAndNamedSetups(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Fenwick", nil)
	path := "/practice/matters/" + id + "/files"

	// The standard arrangement looks as the page always did: one column, Upload,
	// Folders, then Files.
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, `id="page-setups"`, `data-page="matter-files"`, `id="edit-layout"`, `class="matter-grid one"`,
		`id="upload" data-panel="upload" data-matter="`+id+`"`, `data-panel="folders"`, `data-panel="files"`,
		"Drop files or", "Search files", "No files here yet.")
	lacks(t, page, `class="matter-side"`, `id="hidden-panels"`, `class="panel-ops"`)
	before(t, page, `data-panel="upload"`, `data-panel="folders"`)
	before(t, page, `data-panel="folders"`, `data-panel="files"`)
	edit := e.atty.must(http.StatusOK, "GET", path+"?edit=1", nil).body
	has(t, edit, `id="customize-hint"`, `id="edit-done"`, `id="hidden-panels"`, "No hidden panels on this page.",
		`action="/pages/matter-files/panels/upload/hide"`, `action="/pages/matter-files/panels/folders/side"`, `name="back" value="`+path+`"`,
		// Move up names the shown panel it passes, so a hidden one between is skipped.
		`action="/pages/matter-files/panels/files/up" class="inline panel-op"><input type="hidden" name="csrf"`, `<input type="hidden" name="past" value="folders">`)

	// A panel change returns to the view the user was on, in Customize.
	form := func(c *client, p, back string, extra url.Values) string {
		t.Helper()
		v := url.Values{"back": {back}}
		for k, vs := range extra {
			v[k] = vs
		}
		r := c.form(p, v)
		u, err := url.Parse(r.loc)
		if err != nil || u.Path != strings.Split(back, "?")[0] || strings.Contains(r.loc, "error=") {
			t.Fatalf("POST %s went to %s", p, r.loc)
		}
		return r.loc
	}
	if loc := form(e.atty, "/pages/matter-files/panels/upload/hide", path+"?trashed=true", nil); !strings.Contains(loc, "edit=1") || !strings.Contains(loc, "trashed=true") {
		t.Fatalf("panel change left the view or Customize: %s", loc)
	}
	form(e.atty, "/pages/matter-files/panels/folders/side", path, nil)
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="upload"`, `class="matter-grid one"`)
	has(t, page, `<aside class="matter-side"`, "Unsaved changes")
	before(t, page, `<aside class="matter-side"`, `data-panel="folders"`)
	has(t, e.atty.must(http.StatusOK, "GET", path+"?edit=1", nil).body, `action="/pages/matter-files/panels/upload/show"`, `action="/pages/matter-files/panels/folders/main"`)
	// Another user's Files tab, and the matter page, are untouched.
	has(t, e.staff.must(http.StatusOK, "GET", path, nil).body, `data-panel="upload"`, `class="matter-grid one"`)
	has(t, e.atty.must(http.StatusOK, "GET", "/practice/matters/"+id, nil).body, `data-panel="glance"`, `data-page="matter"`)

	// Named setups: save two, switch with the picker and with Apply, rename, delete.
	form(e.atty, "/pages/matter-files/layouts", path, url.Values{"name": {"Filing"}})
	form(e.atty, "/pages/matter-files/reset", path, url.Values{"layout_id": {string(dashboard.RoleOptionID)}})
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, `data-panel="upload"`, `class="matter-grid one"`)
	form(e.atty, "/pages/matter-files/panels/files/up", path, nil)
	form(e.atty, "/pages/matter-files/layouts", path, url.Values{"name": {"Browse"}})
	setups := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter-files", nil))
	ids := map[string]string{}
	for _, s := range setups {
		if s["page"] != "matter-files" {
			t.Fatalf("setup page %v", s)
		}
		ids[s["name"].(string)] = s["id"].(string)
	}
	if len(ids) != 2 || ids["Filing"] == "" || ids["Browse"] == "" {
		t.Fatalf("setups %v", setups)
	}
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Browse", `<option value="`+ids["Filing"]+`">Filing</option>`)
	before(t, page, `data-panel="files"`, `data-panel="folders"`)
	form(e.atty, "/pages/matter-files/reset", path, url.Values{"layout_id": {ids["Filing"]}})
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Filing", `<aside class="matter-side"`)
	lacks(t, page, `data-panel="upload"`)
	form(e.atty, "/pages/matter-files/layouts/"+ids["Browse"]+"/apply", path, nil)
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, "Showing Browse", `data-panel="upload"`)

	// The default: Filing opens when the user has no working arrangement of the page.
	form(e.atty, "/pages/matter-files/layouts/"+ids["Filing"]+"/default", path, nil)
	form(e.atty, "/pages/matter-files/layouts/"+ids["Filing"]+"/apply", path, nil)
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Filing", "Filing (default)")
	lacks(t, page, `data-panel="upload"`)
	form(e.atty, "/pages/matter-files/layouts/"+ids["Browse"]+"/rename", path, url.Values{"name": {"Reading"}})
	form(e.atty, "/pages/matter-files/layouts/"+ids["Browse"]+"/delete", path, nil)
	setups = items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter-files", nil))
	if len(setups) != 1 || setups[0]["name"] != "Filing" || setups[0]["default"] != true {
		t.Fatalf("after delete %v", setups)
	}
	// None of it reaches the matter page or home.
	for _, p := range []string{"/api/v1/me/layouts?page=matter", "/api/v1/me/layouts"} {
		if ls := items(t, e.atty.must(http.StatusOK, "GET", p, nil)); len(ls) != 0 {
			t.Fatalf("%s lists files setups: %v", p, ls)
		}
	}

	// The storage page: backends, moves and alerts, arranged the same way.
	storage := e.admin.must(http.StatusOK, "GET", "/files/admin/storage", nil).body
	has(t, storage, `data-page="file-storage"`, `class="matter-grid one"`, `data-panel="backends"`, `data-panel="moves"`, `data-panel="alerts"`, `id="move-form"`)
	before(t, storage, `data-panel="backends"`, `data-panel="moves"`)
	before(t, storage, `data-panel="moves"`, `data-panel="alerts"`)
	form(e.admin, "/pages/file-storage/panels/alerts/side", "/files/admin/storage", nil)
	form(e.admin, "/pages/file-storage/panels/backends/hide", "/files/admin/storage", nil)
	storage = e.admin.must(http.StatusOK, "GET", "/files/admin/storage", nil).body
	lacks(t, storage, `data-panel="backends"`)
	before(t, storage, `<aside class="matter-side"`, `data-panel="alerts"`)

	// Agents read the pages' panels through the API. The storage page is admin-only,
	// so only an admin is offered it.
	pages := e.atty.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body
	has(t, pages, `"id":"matter-files"`, `"id":"upload"`)
	lacks(t, pages, `"id":"file-storage"`)
	pages = e.admin.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body
	has(t, pages, `"id":"matter-files"`, `"id":"file-storage"`, `"id":"upload"`, `"id":"alerts"`)
}

// A client-only user still opens their own matter's Files tab, with the layout store
// wired: they get the page's standard arrangement and no setup controls, and cannot
// change a document page's layout.
func TestDocumentPagesClientGetsStandardArrangement(t *testing.T) {
	e := newEnv(t)
	id, _, clientID := e.matter("Estate of Ashby", nil)
	e.createUser("Cal Client", "cal@client.example", domain.ID(clientID), domain.RoleClient)
	cl := e.signIn("Cal Client", "cal@client.example")
	path := "/practice/matters/" + id + "/files"
	for _, p := range []string{path, path + "?edit=1"} {
		page := cl.must(http.StatusOK, "GET", p, nil).body
		has(t, page, `data-panel="upload"`, `data-panel="folders"`, `data-panel="files"`, `class="matter-grid one"`)
		lacks(t, page, `id="page-setups"`, `class="panel-ops"`, `id="hidden-panels"`, `id="customize-hint"`)
	}
	if r := cl.do("POST", "/pages/matter-files/panels/upload/hide", url.Values{"csrf": {cl.csrf}, "back": {path}}); r.code != http.StatusNotFound {
		t.Fatalf("client changed the files layout: %d", r.code)
	}
}
