package calendar

import (
	"html/template"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// Every calendar page is declared with a valid id, the shared Overdue deadlines and
// Reminders panels first, and unique panels that start shown in the main column, so the
// default arrangement draws the page as it was.
func TestCalendarLayoutsDeclareEveryPage(t *testing.T) {
	want := map[string][]string{
		PageCalendar:  {PanelOverdue, PanelReminders, PanelNewEvent, PanelToolbar, PanelFilters, PanelGrid},
		PageDeadlines: {PanelOverdue, PanelReminders, PanelNewDeadline, PanelFilters, PanelList},
		PageDeadline:  {PanelOverdue, PanelReminders, PanelDetails},
		PageEvent:     {PanelOverdue, PanelReminders, PanelDetails},
		PageAvailable: {PanelOverdue, PanelReminders, PanelFindMatter, PanelRequest, PanelResult},
		PageFeeds:     {PanelOverdue, PanelReminders, PanelNewLink, PanelFeeds},
	}
	pages := Layouts()
	if len(pages) != len(want) {
		t.Fatalf("%d pages, want %d", len(pages), len(want))
	}
	for _, pg := range pages {
		if !pagelayout.ValidPageID(pg.ID) || pg.Title == "" || len(pg.Tabs) != 0 {
			t.Fatalf("page %+v", pg)
		}
		var ids []string
		seen := map[string]bool{}
		for _, p := range pg.Panels {
			if seen[p.ID] || p.Title == "" || p.Side || p.Hidden || p.Tab != "" || p.Module != "" || pagelayout.IsModulePanel(p.ID) {
				t.Fatalf("%s panel %+v", pg.ID, p)
			}
			seen[p.ID] = true
			ids = append(ids, p.ID)
		}
		if strings.Join(ids, ",") != strings.Join(want[pg.ID], ",") {
			t.Fatalf("%s panels %v, want %v", pg.ID, ids, want[pg.ID])
		}
		if layoutOf(pg.ID).ID != pg.ID {
			t.Fatalf("layoutOf %s", pg.ID)
		}
	}
}

// fakeLayouts stands in for the dashboard's layout store: it moves and hides the panels
// it names and records what each page asked for.
type fakeLayouts struct {
	mu     sync.Mutex
	side   map[string]bool
	hidden map[string]bool
	asked  []string
}

func (l *fakeLayouts) Arrange(r *http.Request, _ domain.Principal, pg pagelayout.Page, back string) (pagelayout.Arrangement, error) {
	l.mu.Lock()
	l.asked = append(l.asked, pg.ID+" "+back)
	l.mu.Unlock()
	a := pagelayout.Default(pg, back)
	var main, side []pagelayout.Placed
	for _, p := range a.Panels {
		p.Side, p.Hidden = l.side[p.ID], l.hidden[p.ID]
		if p.Side {
			side = append(side, p)
		} else {
			main = append(main, p)
		}
	}
	a.Panels = append(main, side...)
	a.Editing = r.URL.Query().Get("edit") == "1"
	a.Base = "/pages/" + pg.ID
	a.Tools = template.HTML(`<div class="page-setups" id="page-setups" data-page="` + pg.ID + `"></div>`)
	return a, nil
}

func before(t *testing.T, body string, ids ...string) {
	t.Helper()
	at := -1
	for _, id := range ids {
		i := strings.Index(body, `data-panel="`+id+`"`)
		if i < 0 || i < at {
			t.Fatalf("panel %s missing or out of order in %v:\n%.4000s", id, ids, body)
		}
		at = i
	}
}

// With no layout store each page draws its default arrangement, in the old order, and
// a panel with nothing to show is left out as the old sections were.
func TestCalendarPagesDefaultArrangement(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	open := f.matter("Open case")
	ev := f.event(f.staff, EventInput{Title: "Status call", Kind: KindClientMeeting, MatterID: open.ID, StartsAt: at(t, "2026-11-10 09:00"), EndsAt: at(t, "2026-11-10 10:00"), Attendees: []domain.ID{f.staff.UserID}})
	dl := f.deadline(f.staff, DeadlineInput{MatterID: open.ID, Title: "Late answer", DueOn: "2026-11-02", ResponsibleUserID: f.staff.UserID})
	for path, ids := range map[string][]string{
		"/calendar":                            {PanelOverdue, PanelNewEvent, PanelToolbar, PanelFilters, PanelGrid},
		"/calendar/deadlines":                  {PanelOverdue, PanelNewDeadline, PanelFilters, PanelList},
		"/calendar/deadlines/" + string(dl.ID): {PanelOverdue, PanelDetails},
		"/calendar/events/" + string(ev.ID):    {PanelOverdue, PanelDetails},
		"/calendar/available-dates":            {PanelOverdue, PanelFindMatter, PanelRequest},
		"/calendar/feeds":                      {PanelOverdue, PanelNewLink, PanelFeeds},
	} {
		status, body := get(t, srv.URL, f.staff, path)
		if status != http.StatusOK {
			t.Fatalf("%s: %d", path, status)
		}
		before(t, body, ids...)
		for _, gone := range []string{`data-panel="reminders"`, `data-panel="result"`, `id="page-setups"`, `id="customize-hint"`, "panel-ops"} {
			if strings.Contains(body, gone) {
				t.Fatalf("%s draws %s", path, gone)
			}
		}
		if !strings.Contains(body, `class="matter-grid cal-grid one"`) {
			t.Fatalf("%s is not one column", path)
		}
	}
}

// With a layout store each page draws the viewer's arrangement: a panel moved to the
// side column, a hidden panel left out, the setup bar, and in Customize mode each
// panel's buttons and the hidden panels, posting back to the page with its query.
func TestCalendarPagesDrawTheViewersArrangement(t *testing.T) {
	f := newFixture(t)
	l := &fakeLayouts{side: map[string]bool{PanelFilters: true, PanelOverdue: true}, hidden: map[string]bool{PanelNewEvent: true}}
	srv := f.serverWith(l)
	open := f.matter("Open case")
	f.deadline(f.staff, DeadlineInput{MatterID: open.ID, Title: "Late answer", DueOn: "2026-11-02", ResponsibleUserID: f.staff.UserID})

	path := "/calendar?view=month&date=2026-11-10"
	_, body := get(t, srv.URL, f.staff, path)
	if !strings.Contains(body, `id="page-setups" data-page="calendar"`) || strings.Contains(body, `data-panel="new-event"`) {
		t.Fatalf("arranged page:\n%.4000s", body)
	}
	side := body[strings.Index(body, `<aside class="matter-side"`):]
	if !strings.Contains(side, `data-panel="filters"`) || !strings.Contains(side, `data-panel="overdue"`) || strings.Contains(side, `data-panel="grid"`) {
		t.Fatal("side column wrong")
	}
	before(t, body, PanelToolbar, PanelGrid, PanelOverdue, PanelFilters)

	_, edit := get(t, srv.URL, f.staff, path+"&edit=1")
	back := `name="back" value="/calendar?date=2026-11-10&amp;view=month"`
	for _, want := range []string{`id="customize-hint"`, `id="hidden-panels"`, `action="/pages/calendar/panels/new-event/show"`,
		`action="/pages/calendar/panels/grid/side"`, `action="/pages/calendar/panels/filters/main"`, `action="/pages/calendar/panels/toolbar/hide"`,
		`data-panel="reminders"`, "No reminders.", back,
		// A move names the shown panel it passes: Date and view moves down past the
		// calendar, skipping the hidden New event.
		`<input type="hidden" name="back" value="/calendar?date=2026-11-10&amp;view=month"><input type="hidden" name="past" value="grid">`} {
		if !strings.Contains(edit, want) {
			t.Fatalf("Customize lacks %s:\n%.6000s", want, edit)
		}
	}
	// The first panel of a column has no Move up; the last has no Move down.
	if strings.Contains(edit, `action="/pages/calendar/panels/reminders/up"`) || strings.Contains(edit, `action="/pages/calendar/panels/filters/down"`) {
		t.Fatal("end panels offer a move past the end")
	}

	// Every calendar page asks for its own layout, with its path and query as the way back.
	for _, p := range []string{"/calendar/deadlines?status=open&include_overdue=true", "/calendar/available-dates", "/calendar/feeds"} {
		if status, _ := get(t, srv.URL, f.staff, p); status != http.StatusOK {
			t.Fatalf("%s: %d", p, status)
		}
	}
	l.mu.Lock()
	asked := strings.Join(l.asked, "\n")
	l.mu.Unlock()
	for _, want := range []string{"calendar /calendar?date=2026-11-10&view=month", "calendar-deadlines /calendar/deadlines?include_overdue=true&status=open",
		"calendar-available-dates /calendar/available-dates", "calendar-feeds /calendar/feeds"} {
		if !strings.Contains(asked, want) {
			t.Fatalf("asked %s, want %s", asked, want)
		}
	}
}
