package compose

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// formTag finds form open and close tags in a page.
var formTag = regexp.MustCompile(`<form[\s>]|</form>`)

// flatForms fails when a page opens a form inside another or leaves one open: a
// browser would fold the next panel's controls into the open form.
func flatForms(t *testing.T, name, body string) {
	t.Helper()
	depth := 0
	for _, tag := range formTag.FindAllString(body, -1) {
		if tag == "</form>" {
			depth--
		} else {
			depth++
		}
		if depth < 0 || depth > 1 {
			t.Fatalf("%s: forms nest or close twice (depth %d)", name, depth)
		}
	}
	if depth != 0 {
		t.Fatalf("%s: %d form(s) left open", name, depth)
	}
}

// Every admin panel tab and the user page close each form they open, in the default
// layout and in Customize, so each button posts where it says.
func TestAdminPanelFormsClose(t *testing.T) {
	e := newEnv(t)
	for _, tab := range []string{"users_roles", "system", "agents_api", "modules", "migration", "help", "home_screen", "appearance", "ai"} {
		for _, q := range []string{"", "&edit=1"} {
			path := "/admin?tab=" + tab + q
			flatForms(t, path, e.admin.must(http.StatusOK, "GET", path, nil).body)
		}
	}
	for _, q := range []string{"", "?edit=1"} {
		path := "/admin/users/" + e.atty.id + q
		flatForms(t, path, e.admin.must(http.StatusOK, "GET", path, nil).body)
	}
	// The Replaced domains Switch button sits in its own form, after the install form.
	mods := e.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil).body
	install := strings.Index(mods, `action="/admin/modules/install"`)
	domain := strings.Index(mods, `action="/admin/modules/domain"`)
	if install < 0 || domain < 0 || !strings.Contains(mods[install:domain], "</form>") {
		t.Fatalf("install form not closed before the domain form (install %d, domain %d)", install, domain)
	}
}

// The Administrative page draws each panel tab with the matter page's setup bar and
// panels: the default is today's one column; an admin hides, moves and saves setups;
// settings-only tabs and other users are untouched; only admins reach admin layouts.
func TestAdminPagePanelsAndSetups(t *testing.T) {
	e := newEnv(t)
	path := "/admin?tab=users_roles"
	formBack := func(p string, extra url.Values) resp {
		t.Helper()
		v := url.Values{"back": {path}}
		for k, vs := range extra {
			v[k] = vs
		}
		r := e.admin.form(p, v)
		if !strings.HasPrefix(r.loc, "/admin?") || strings.Contains(r.loc, "error=") {
			t.Fatalf("POST %s went to %s", p, r.loc)
		}
		return r
	}

	// Default: one column, the panels in the page's own order, the setup bar on top.
	page := e.admin.must(http.StatusOK, "GET", path, nil).body
	has(t, page, `id="page-setups"`, `data-page="admin"`, `id="edit-layout"`, `class="matter-grid admin-grid one"`,
		`data-panel="user-seats"`, `data-panel="users"`, `data-panel="add-user"`, `<h2>Add a user</h2>`, `id="add-user"`)
	lacks(t, page, `class="matter-side"`, `id="customize-hint"`)
	if strings.Index(page, `data-panel="user-seats"`) > strings.Index(page, `data-panel="users"`) {
		t.Fatal("default order changed")
	}
	edit := e.admin.must(http.StatusOK, "GET", path+"&edit=1", nil).body
	has(t, edit, `id="customize-hint"`, `id="edit-done"`, `id="hidden-panels"`,
		`action="/pages/admin/panels/users/up"`, `name="past" value="user-seats"`, `action="/pages/admin/panels/add-user/hide"`, `action="/pages/admin/panels/user-seats/side"`)

	// Customize: hide Add a user, move Seats to the side column. A reload keeps both.
	r := formBack("/pages/admin/panels/add-user/hide", nil)
	if !strings.Contains(r.loc, "edit=1") {
		t.Fatalf("panel change left Customize: %s", r.loc)
	}
	formBack("/pages/admin/panels/user-seats/side", nil)
	page = e.admin.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="add-user"`, `id="add-user"`)
	has(t, page, `<aside class="matter-side"`, `data-panel="user-seats"`)

	// Named setups: save, change, switch back, rename, make default.
	formBack("/pages/admin/layouts", url.Values{"name": {"Seat check"}})
	formBack("/pages/admin/panels/add-user/show", nil)
	formBack("/pages/admin/layouts", url.Values{"name": {"Onboarding"}})
	setups := items(t, e.admin.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=admin", nil))
	ids := map[string]string{}
	for _, s := range setups {
		ids[s["name"].(string)] = s["id"].(string)
	}
	if len(ids) != 2 || ids["Seat check"] == "" {
		t.Fatalf("setups %v", setups)
	}
	formBack("/pages/admin/reset", url.Values{"layout_id": {ids["Seat check"]}})
	page = e.admin.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Seat check")
	lacks(t, page, `data-panel="add-user"`)
	formBack("/pages/admin/layouts/"+ids["Seat check"]+"/rename", url.Values{"name": {"Seats aside"}})
	formBack("/pages/admin/layouts/"+ids["Onboarding"]+"/default", nil)
	formBack("/pages/admin/layouts/"+ids["Seat check"]+"/delete", nil)
	page = e.admin.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Onboarding (default)", `data-panel="add-user"`)
	lacks(t, page, "Seats aside")

	// Other tabs keep their own panels; a settings-only tab draws no setup bar.
	sys := e.admin.must(http.StatusOK, "GET", "/admin?tab=system", nil).body
	has(t, sys, `data-panel="system-seats"`, `data-panel="audit-log"`, "<h2>Audit log</h2>")
	lacks(t, e.admin.must(http.StatusOK, "GET", "/admin?tab=firm_profile", nil).body, `id="page-setups"`)
	// Home keeps its own layouts.
	if ls := items(t, e.admin.must(http.StatusOK, "GET", "/api/v1/me/layouts", nil)); len(ls) != 0 {
		t.Fatalf("home lists admin setups: %v", ls)
	}

	// The user edit page: its form, walls and deactivate panels.
	user := "/admin/users/" + e.atty.id
	up := e.admin.must(http.StatusOK, "GET", user, nil).body
	has(t, up, `data-page="admin-user"`, `data-panel="user-details"`, `id="edit-user"`, `id="walls"`, `id="deactivate"`)
	r = e.admin.form("/pages/admin-user/panels/user-walls/hide", url.Values{"back": {user}})
	if !strings.HasPrefix(r.loc, user+"?") {
		t.Fatalf("user page panel change went to %s", r.loc)
	}
	lacks(t, e.admin.must(http.StatusOK, "GET", user, nil).body, `id="walls"`)

	// Only admins keep admin layouts, and the page list hides admin pages from others.
	for _, c := range []*client{e.atty, e.staff} {
		c.must(http.StatusNotFound, "GET", "/api/v1/me/layouts?page=admin", nil)
		if r := c.do("POST", "/pages/admin/panels/users/hide", url.Values{"csrf": {c.csrf}, "back": {path}}); r.code == http.StatusSeeOther && !strings.Contains(r.loc, "error=") {
			t.Fatalf("non-admin arranged the admin page: %d %s", r.code, r.loc)
		}
		if body := c.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body; strings.Contains(body, `"id":"admin`) {
			t.Fatalf("layout pages offer admin pages to a non-admin: %s", body)
		}
	}
	if body := e.admin.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body; !strings.Contains(body, `"id":"admin"`) || !strings.Contains(body, `"id":"admin-user"`) {
		t.Fatalf("layout pages for an admin: %s", body)
	}
}
