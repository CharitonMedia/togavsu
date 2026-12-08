package compose

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The calendar pages keep each user's arrangement and named setups in the same layout
// store as the matter page: arrange the deadlines page, save it, switch setups, make
// one the default, and the page and the API agree. Other users and home are untouched.
func TestCalendarPagesArrangementAndNamedSetups(t *testing.T) {
	e := newEnv(t)
	path := "/calendar/deadlines?status=open&include_overdue=true"
	form := func(c *client, p string, extra url.Values) resp {
		t.Helper()
		v := url.Values{"back": {path}}
		for k, vs := range extra {
			v[k] = vs
		}
		r := c.form(p, v)
		if !strings.HasPrefix(r.loc, "/calendar/deadlines?") || strings.Contains(r.loc, "error=") {
			t.Fatalf("POST %s went to %s", p, r.loc)
		}
		return r
	}

	// The default arrangement: one column in the old order, with the setup bar.
	page := e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, `id="page-setups" data-page="calendar-deadlines"`, `id="edit-layout"`, `data-panel="new-deadline"`, `data-panel="filters"`, `data-panel="list"`)
	if strings.Index(page, `data-panel="filters"`) > strings.Index(page, `data-panel="list"`) {
		t.Fatal("default order changed")
	}
	pages := e.atty.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body
	has(t, pages, `"id":"calendar"`, `"id":"calendar-deadlines"`, `"id":"calendar-available-dates"`, `"id":"calendar-feeds"`, `"id":"calendar-event"`, `"id":"calendar-deadline"`)

	// Customize: hide New deadline, move Filters to the side column. A reload keeps both.
	r := form(e.atty, "/pages/calendar-deadlines/panels/new-deadline/hide", nil)
	if !strings.Contains(r.loc, "edit=1") {
		t.Fatalf("panel change left Customize: %s", r.loc)
	}
	form(e.atty, "/pages/calendar-deadlines/panels/filters/side", nil)
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="new-deadline"`)
	side := page[strings.Index(page, `<aside class="matter-side"`):]
	has(t, side, `data-panel="filters"`)
	edit := e.atty.must(http.StatusOK, "GET", path+"&edit=1", nil).body
	has(t, edit, `id="hidden-panels"`, `action="/pages/calendar-deadlines/panels/new-deadline/show"`, `id="edit-done"`, `id="customize-hint"`)
	// Another user's page and the other calendar pages are untouched.
	has(t, e.staff.must(http.StatusOK, "GET", path, nil).body, `data-panel="new-deadline"`)
	has(t, e.atty.must(http.StatusOK, "GET", "/calendar", nil).body, `data-panel="new-event"`, `data-page="calendar"`)

	// Save it, change the page, save again, then switch between the two.
	form(e.atty, "/pages/calendar-deadlines/layouts", url.Values{"name": {"Docket review"}})
	form(e.atty, "/pages/calendar-deadlines/panels/new-deadline/show", nil)
	form(e.atty, "/pages/calendar-deadlines/panels/filters/main", nil)
	form(e.atty, "/pages/calendar-deadlines/layouts", url.Values{"name": {"Entry"}})
	setups := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=calendar-deadlines", nil))
	if len(setups) != 2 {
		t.Fatalf("setups %v", setups)
	}
	ids := map[string]string{}
	for _, s := range setups {
		if s["page"] != "calendar-deadlines" {
			t.Fatalf("setup page %v", s)
		}
		ids[s["name"].(string)] = s["id"].(string)
	}
	form(e.atty, "/pages/calendar-deadlines/reset", url.Values{"layout_id": {ids["Docket review"]}})
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Showing Docket review")
	lacks(t, page, `data-panel="new-deadline"`)
	form(e.atty, "/pages/calendar-deadlines/layouts/"+ids["Entry"]+"/apply", nil)
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, "Showing Entry", `data-panel="new-deadline"`)

	// Make Docket review the default: it is marked in the picker, and an agent reads it.
	r = form(e.atty, "/pages/calendar-deadlines/layouts/"+ids["Docket review"]+"/default", nil)
	if !strings.Contains(r.loc, "notice=") {
		t.Fatalf("make default: %s", r.loc)
	}
	form(e.atty, "/pages/calendar-deadlines/layouts/"+ids["Docket review"]+"/apply", nil)
	page = e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, page, "Docket review (default)", "Showing Docket review")
	working := e.atty.must(http.StatusOK, "GET", "/api/v1/me/layout?page=calendar-deadlines", nil)
	if !strings.Contains(working.body, `"widget_id":"new-deadline"`) || !strings.Contains(working.body, `"hidden":true`) {
		t.Fatalf("working layout API %s", working.body)
	}

	// Rename and delete.
	form(e.atty, "/pages/calendar-deadlines/layouts/"+ids["Entry"]+"/rename", url.Values{"name": {"Data entry"}})
	form(e.atty, "/pages/calendar-deadlines/layouts/"+ids["Entry"]+"/delete", nil)
	setups = items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=calendar-deadlines", nil))
	if len(setups) != 1 || setups[0]["name"] != "Docket review" {
		t.Fatalf("after rename and delete %v", setups)
	}

	// Home keeps its own layouts.
	if ls := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts", nil)); len(ls) != 0 {
		t.Fatalf("home lists calendar setups: %v", ls)
	}
	lacks(t, e.atty.must(http.StatusOK, "GET", "/", nil).body, "Docket review")
}

// Every calendar page draws its setup bar and, in Customize mode, its panels' buttons.
func TestCalendarPagesRenderSetupBar(t *testing.T) {
	e := newEnv(t)
	for path, page := range map[string]string{
		"/calendar": "calendar", "/calendar/deadlines": "calendar-deadlines",
		"/calendar/available-dates": "calendar-available-dates", "/calendar/feeds": "calendar-feeds",
	} {
		body := e.atty.must(http.StatusOK, "GET", path, nil).body
		has(t, body, `id="page-setups" data-page="`+page+`"`, `class="matter-grid cal-grid one"`)
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		has(t, e.atty.must(http.StatusOK, "GET", path+sep+"edit=1", nil).body, `id="customize-hint"`, `action="/pages/`+page+`/panels/reminders/hide"`)
	}
}
