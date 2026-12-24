package compose

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// timeScreen is one of the time screens (internal/billing/timelayouts.go) as a user
// opens it: its path, layout page id, the panels it draws in their standard order, a
// line of the screen's content, and who opens it.
type timeScreen struct {
	path, page string
	panels     []string
	want       string
	who        *client
}

func timeScreens(t *testing.T, e *env) []timeScreen {
	t.Helper()
	id, _, _ := e.matter("Estate of Teal", nil)
	entry := str(t, e.staff.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": id, "worked_on": firmToday(), "increments": 3,
		"description": "Synthetic call with the executor", "activity_type_id": e.activityID, "billable": true, "rate_cents": 200_00}).json, "id")
	expType := str(t, e.admin.must(http.StatusCreated, "POST", "/api/v1/expense-types", map[string]any{"name": "Filing fees"}).json, "id")
	expense := str(t, e.staff.must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{"matter_id": id, "incurred_on": firmToday(),
		"description": "Synthetic filing fee", "amount_cents": 45_00, "expense_type_id": expType, "billable": true}).json, "id")
	return []timeScreen{
		{"/billing/time", "billing-time", []string{"summary", "filters", "log", "entries", "bulk"}, "Synthetic call with the executor", e.staff},
		{"/billing/time/log", "billing-time-log", []string{"log"}, "Save time entry", e.staff},
		{"/billing/timers", "billing-timers", []string{"timers", "add"}, "No timers running.", e.staff},
		{"/billing/time/" + entry, "billing-time-entry", []string{"summary", "edit", "delete", "history"}, "Synthetic call with the executor", e.staff},
		{"/billing/types", "billing-types", []string{"about", "activity", "expense", "fee"}, "Filing fees", e.admin},
		{"/billing/expenses/" + expense, "billing-expense", []string{"summary", "edit", "history"}, "Synthetic filing fee", e.staff},
	}
}

// panelAt is where body draws the named panel, -1 when it is not drawn.
func panelAt(body, id string) int { return strings.Index(body, `data-panel="`+id+`"`) }

// Every time screen draws its panels on the page layout, with the setup bar and, in
// Customize, each panel's buttons, in the order the screen had before it had panels.
// Staff arrange them like everyone else.
func TestTimeScreensDrawPanels(t *testing.T) {
	e := newEnv(t)
	for _, s := range timeScreens(t, e) {
		body := s.who.must(http.StatusOK, "GET", s.path, nil).body
		has(t, body, s.want, `id="page-setups"`, `data-page="`+s.page+`"`, `id="edit-layout"`)
		last := -1
		for _, p := range s.panels {
			at := panelAt(body, p)
			if at < 0 {
				t.Fatalf("%s lacks panel %s", s.path, p)
			}
			if at < last {
				t.Fatalf("%s draws %s out of its standard order", s.path, p)
			}
			last = at
		}
		lacks(t, body, `class="matter-side"`)
		edit := s.who.must(http.StatusOK, "GET", s.path+"?edit=1", nil).body
		has(t, edit, `id="customize-hint"`, `id="hidden-panels"`,
			`action="/pages/`+s.page+`/panels/`+s.panels[0]+`/hide"`, `action="/pages/`+s.page+`/panels/`+s.panels[0]+`/side"`)
	}
	// The time page keeps its section ids and its table's phone layout (not the billing grid's).
	page := e.staff.must(http.StatusOK, "GET", "/billing/time", nil).body
	has(t, page, `id="time-summary"`, `id="time-filters"`, `id="time-log"`, `id="time-entries"`, `id="time-bulk"`, `class="matter-grid time-grid one"`, `<table class="time-table">`)
	lacks(t, page, "billing-grid")
	// The layout pages list the time screens for agents.
	pages := layoutPages(t, e.staff)
	for _, id := range []string{"billing-time", "billing-time-log", "billing-timers", "billing-time-entry", "billing-expense"} {
		has(t, pages, `"id":"`+id+`"`)
	}
	lacks(t, pages, `"id":"billing-types"`)
	has(t, layoutPages(t, e.admin), `"id":"billing-types"`)
}

// An agent sets a user's arrangement of each time screen through the API: the first
// panel hidden and the last moved to the top. The screen draws that for that user only.
func TestTimeScreenLayoutAPIIsPerUser(t *testing.T) {
	e := newEnv(t)
	for _, s := range timeScreens(t, e) {
		other := e.atty
		if s.who == e.atty {
			other = e.staff
		}
		n := len(s.panels)
		var ws []dashboard.LayoutWidget
		ws = append(ws, dashboard.LayoutWidget{WidgetID: s.panels[0], X: domain.PanelMainX, Y: n, W: domain.PanelMainW, H: domain.PanelHeight, Hidden: true})
		for i, p := range s.panels[1:] {
			y := i + 1
			if i == n-2 {
				y = 0
			}
			ws = append(ws, dashboard.LayoutWidget{WidgetID: p, X: domain.PanelMainX, Y: y, W: domain.PanelMainW, H: domain.PanelHeight})
		}
		s.who.must(http.StatusOK, "PUT", "/api/v1/me/layout?page="+s.page, map[string]any{"widgets": ws})
		got := s.who.must(http.StatusOK, "GET", "/api/v1/me/layout?page="+s.page, nil).body
		has(t, got, `"widget_id":"`+s.panels[0]+`"`, `"hidden":true`)

		body := s.who.must(http.StatusOK, "GET", s.path, nil).body
		if panelAt(body, s.panels[0]) >= 0 {
			t.Fatalf("%s still draws hidden panel %s", s.path, s.panels[0])
		}
		if n > 2 && panelAt(body, s.panels[n-1]) > panelAt(body, s.panels[1]) {
			t.Fatalf("%s did not move %s to the top", s.path, s.panels[n-1])
		}
		if n == 2 && panelAt(body, s.panels[1]) < 0 {
			t.Fatalf("%s lost panel %s", s.path, s.panels[1])
		}
		has(t, s.who.must(http.StatusOK, "GET", s.path+"?edit=1", nil).body, `action="/pages/`+s.page+`/panels/`+s.panels[0]+`/show"`)

		// Another user's arrangement is untouched. Activity types are an admin screen,
		// so another role is not offered the page or its layout.
		if s.page == "billing-types" {
			if r := other.do("GET", "/api/v1/me/layout?page="+s.page, nil); r.code != http.StatusNotFound {
				t.Fatalf("non-admin read the types layout: %d %s", r.code, r.body)
			}
			if r := e.staff.do("PUT", "/api/v1/me/layout?page="+s.page, map[string]any{"widgets": ws}); r.code != http.StatusNotFound {
				t.Fatalf("staff wrote the types layout: %d %s", r.code, r.body)
			}
			if r := e.admin.do("PUT", "/api/v1/role-layouts/staff?page="+s.page, map[string]any{"role": "staff", "page": s.page, "widgets": ws}); r.code != http.StatusBadRequest {
				t.Fatalf("staff role default for an admin page: %d %s", r.code, r.body)
			}
			continue
		}
		if o := other.must(http.StatusOK, "GET", "/api/v1/me/layout?page="+s.page, nil).body; strings.Contains(o, `"hidden":true`) {
			t.Fatalf("%s: another user's layout changed: %s", s.page, o)
		}
		if s.page != "billing-types" {
			if o := other.must(http.StatusOK, "GET", s.path, nil).body; panelAt(o, s.panels[0]) < 0 {
				t.Fatalf("%s: another user lost panel %s", s.path, s.panels[0])
			}
		}
	}
}

// The shell's Timers and Log time popouts stay plain fragments, not arranged pages, and
// the Timers page's forms post as plain forms while the popout's post with htmx.
func TestTimePopoutsStayFragments(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Rook", nil)
	e.staff.form("/billing/timers", url.Values{"matter_id": {id}, "description": {"Synthetic research"}, "back": {"/billing/timers"}})
	pop := e.staff.must(http.StatusOK, "GET", "/billing/ui/timers", nil).body
	has(t, pop, `id="timers-panel"`, `hx-target="this"`, `id="popout-title"`, "Synthetic research", `hx-post="/billing/timers"`, "A timer becomes a time entry only when you save it.")
	lacks(t, pop, `data-panel=`, `id="page-setups"`)
	page := e.staff.must(http.StatusOK, "GET", "/billing/timers", nil).body
	has(t, page, `data-panel="timers"`, `data-panel="add"`, "Synthetic research", `action="/billing/timers"`)
	lacks(t, page, `hx-post="/billing/timers"`, `id="popout-title"`)
	log := e.staff.must(http.StatusOK, "GET", "/billing/ui/log-time?matter_id="+id, nil).body
	has(t, log, `id="log-panel"`, `id="popout-title"`, `hx-post="/billing/time"`)
	lacks(t, log, `data-panel=`, `id="page-setups"`)
}
