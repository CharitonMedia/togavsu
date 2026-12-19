package core

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/calfake"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The court dates and connected calendars screens keep each user's arrangement like
// the other calendar pages. Every one is listed for agents, draws its old order by
// default, and an agent's PUT of a new arrangement for one user moves and hides that
// user's panels only. Staff arrange them like anyone else.
func TestCalendarMoreScreensKeepEachUsersLayout(t *testing.T) {
	fake := calfake.New()
	d := newDocs(t, func(c *Config) {
		c.NoBackground = true
		c.CalendarProviders = map[string]calsync.Connector{calsync.ProviderGoogle: fake.Connector(), calsync.ProviderMicrosoft: fake.Connector()}
	})
	riley, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Riley Placeholder", "riley@firm.example", domain.RoleStaff)

	pages := riley.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body
	for _, id := range []string{"calendar-court-proposals", "calendar-court-proposal", "calendar-connected", "calendar-connected-deleted", "calendar-connected-link"} {
		if !strings.Contains(pages, `"id":"`+id+`"`) {
			t.Fatalf("layout pages lack %s: %s", id, pages)
		}
	}

	// A synthetic outside event on Riley's calendar, for the link screen.
	page := d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	submit(t, d.admin, form(t, page, "/calendar/connected/accounts", "Save Google account"),
		map[string]string{"secret": googleKey, "delegated_admin": "admin@firm.example"}, http.StatusOK)
	mine := riley.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	submit(t, riley, form(t, mine, "/calendar/connected/links", "Link your calendar"), map[string]string{"calendar_id": "riley@firm.example"}, http.StatusOK)
	mine = riley.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	var sync string
	for _, f := range pageForms(t, mine) {
		if strings.HasSuffix(f.Action, "/sync") {
			sync = f.Action
		}
	}
	day := time.Now().UTC().AddDate(0, 0, 6).Truncate(24 * time.Hour)
	fake.OutsideAdd("riley@firm.example", calsync.Remote{Title: "Dentist", Start: day.Add(15 * time.Hour), End: day.Add(16 * time.Hour)}, "riley@firm.example")
	submit(t, riley, form(t, mine, sync, "Sync now"), nil, http.StatusOK)
	ext := riley.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external", nil).json["data"].([]any)[0].(map[string]any)["id"].(string)

	at := func(id string, y int, hidden bool) dashboard.LayoutWidget {
		return dashboard.LayoutWidget{WidgetID: id, X: domain.PanelMainX, Y: y, W: domain.PanelMainW, H: domain.PanelHeight, Hidden: hidden}
	}
	inOrder := func(where, body string, ids ...string) {
		t.Helper()
		last := -1
		for _, id := range ids {
			i := strings.Index(body, `data-panel="`+id+`"`)
			if i < 0 || i < last {
				t.Fatalf("%s: panel %s missing or out of order in %v", where, id, ids)
			}
			last = i
		}
	}
	missing := "00000000-0000-4000-8000-000000000000"
	for _, c := range []struct {
		page, path string
		// def is the default order; put the new arrangement; after its drawn order;
		// gone the panel it hides.
		def   []string
		put   []dashboard.LayoutWidget
		after []string
		gone  string
		other *client
	}{
		{"calendar-court-proposals", "/calendar/court-proposals", []string{"rules", "drop", "proposals"},
			[]dashboard.LayoutWidget{at("proposals", 0, false), at("drop", 1, false), at("rules", 2, true)}, []string{"proposals", "drop"}, "rules", d.admin},
		{"calendar-court-proposal", "/calendar/court-proposals/" + missing, []string{"document", "passage", "decide"},
			[]dashboard.LayoutWidget{at("decide", 0, false), at("passage", 1, false), at("document", 2, true), at("checks", 3, false)}, []string{"decide", "passage"}, "document", d.admin},
		{"calendar-connected", "/calendar/connected", []string{"mine", "more"},
			[]dashboard.LayoutWidget{at("more", 0, false), at("mine", 1, false)}, []string{"more", "mine"}, "", d.staff},
		{"calendar-connected-deleted", "/calendar/connected/deleted", []string{"about", "events"},
			[]dashboard.LayoutWidget{at("events", 0, false), at("about", 1, true)}, []string{"events"}, "about", d.admin},
		{"calendar-connected-link", "/calendar/connected/events/" + ext + "/link", []string{"event", "search"},
			[]dashboard.LayoutWidget{at("search", 0, false), at("event", 1, true), at("matches", 2, false)}, []string{"search"}, "event", nil},
	} {
		body := riley.must(http.StatusOK, "GET", c.path, nil).body
		if !strings.Contains(body, `id="page-setups" data-page="`+c.page+`"`) || !strings.Contains(body, `class="matter-grid cal-grid one"`) {
			t.Fatalf("%s has no setup bar: %.3000s", c.path, body)
		}
		inOrder(c.path+" default", body, c.def...)
		sep := "?"
		if strings.Contains(c.path, "?") {
			sep = "&"
		}
		edit := riley.must(http.StatusOK, "GET", c.path+sep+"edit=1", nil).body
		if !strings.Contains(edit, `id="customize-hint"`) || !strings.Contains(edit, `action="/pages/`+c.page+`/panels/`+c.def[0]+`/hide"`) {
			t.Fatalf("%s Customize has no panel buttons", c.path)
		}

		riley.must(http.StatusOK, "PUT", "/api/v1/me/layout?page="+c.page, map[string]any{"widgets": c.put})
		body = riley.must(http.StatusOK, "GET", c.path, nil).body
		inOrder(c.path+" arranged", body, c.after...)
		if c.gone != "" && strings.Contains(body, `data-panel="`+c.gone+`"`) {
			t.Fatalf("%s still draws hidden panel %s", c.path, c.gone)
		}
		// Another user's page is untouched.
		if c.other != nil {
			inOrder(c.path+" other user", c.other.must(http.StatusOK, "GET", c.path, nil).body, c.def...)
		}
		working := d.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page="+c.page, nil).body
		if strings.Contains(working, `"hidden":true`) {
			t.Fatalf("%s: another user's layout changed: %s", c.page, working)
		}
	}

	// The admin's Connected calendars page keeps the admin panels, in the old order.
	inOrder("admin connected", d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body, "accounts", "firm", "people", "mine", "more")
	if strings.Contains(riley.must(http.StatusOK, "GET", "/calendar/connected", nil).body, `data-panel="accounts"`) {
		t.Fatal("staff see the admin Accounts panel")
	}
	// The court drop zone court.js works on is still on the queue.
	if q := d.admin.must(http.StatusOK, "GET", "/calendar/court-proposals", nil).body; !strings.Contains(q, `id="court-drop"`) || !strings.Contains(q, `id="court-file"`) {
		t.Fatal("the queue lost the court.js drop zone")
	}
}
