package calendar

import (
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The calendar area's pages keep per-user layouts like the matter page
// (internal/pagelayout): each user shows, hides and reorders a page's panels, moves
// them between the wide main column and the narrow side column, and keeps named
// setups of the page. The dashboard stores the arrangements; these are the page and
// panel ids it stores them under.
const (
	PageCalendar  = "calendar"
	PageDeadlines = "calendar-deadlines"
	PageDeadline  = "calendar-deadline"
	PageEvent     = "calendar-event"
	PageAvailable = "calendar-available-dates"
	PageFeeds     = "calendar-feeds"
)

// Panel ids. Overdue deadlines and Reminders sit on every calendar page.
const (
	PanelOverdue     = "overdue"
	PanelReminders   = "reminders"
	PanelNewEvent    = "new-event"
	PanelToolbar     = "toolbar"
	PanelFilters     = "filters"
	PanelGrid        = "grid"
	PanelNewDeadline = "new-deadline"
	PanelList        = "list"
	PanelDetails     = "details"
	PanelFindMatter  = "find-matter"
	PanelRequest     = "request"
	PanelResult      = "result"
	PanelNewLink     = "new-link"
	PanelFeeds       = "feeds"
)

// Layouts declares the calendar pages and their panels in the default arrangement,
// which draws each page as it looked before it had panels: one column, in this order.
// The core registers them with the layout store at startup.
func Layouts() []pagelayout.Page {
	panel := func(id, title string) pagelayout.Panel { return pagelayout.Panel{ID: id, Title: title} }
	page := func(id, title string, panels ...pagelayout.Panel) pagelayout.Page {
		all := append([]pagelayout.Panel{panel(PanelOverdue, "Overdue deadlines"), panel(PanelReminders, "Reminders")}, panels...)
		return pagelayout.Page{ID: id, Title: title, Panels: all}
	}
	return []pagelayout.Page{
		page(PageCalendar, "Calendar",
			panel(PanelNewEvent, "New event"), panel(PanelToolbar, "Date and view"), panel(PanelFilters, "Filters"), panel(PanelGrid, "Calendar")),
		page(PageDeadlines, "Deadlines",
			panel(PanelNewDeadline, "New deadline"), panel(PanelFilters, "Filters"), panel(PanelList, "Deadlines")),
		page(PageDeadline, "Deadline", panel(PanelDetails, "Deadline")),
		page(PageEvent, "Event", panel(PanelDetails, "Event")),
		page(PageAvailable, "Available dates",
			panel(PanelFindMatter, "Find a matter"), panel(PanelRequest, "Dates and court papers"), panel(PanelResult, "Available dates")),
		page(PageFeeds, "Calendar feeds", panel(PanelNewLink, "New link"), panel(PanelFeeds, "Feeds")),
	}
}

func layoutOf(id string) pagelayout.Page {
	for _, pg := range Layouts() {
		if pg.ID == id {
			return pg
		}
	}
	return pagelayout.Page{ID: id}
}

// backPath is the page a layout form returns to: this page with its query, less the
// Customize switch and any notice.
func backPath(r *http.Request) string {
	if r.Method != http.MethodGet {
		return r.URL.Path
	}
	q := r.URL.Query()
	for _, k := range []string{"edit", "notice", "error"} {
		q.Del(k)
	}
	if len(q) == 0 {
		return r.URL.Path
	}
	return r.URL.Path + "?" + q.Encode()
}

// arrange puts the viewer's arrangement of page and its setup bar on v. A client-only
// viewer, and a handler without a layout store, get the page's default arrangement.
func (h *Handler) arrange(r *http.Request, p domain.Principal, v *view, page string) error {
	pg, back := layoutOf(page), backPath(r)
	v.Page = page
	if h.Layouts == nil || practice.ClientOnly(p) {
		v.Layout = pagelayout.Default(pg, back)
		return nil
	}
	a, err := h.Layouts.Arrange(r, p, pg, back)
	if err != nil {
		return err
	}
	a.Back = back
	v.Layout = a
	return nil
}

// panelCell is one panel and the page it sits on, for the cal-panel template.
type panelCell struct {
	P   pagelayout.Placed
	V   view
	Top bool
	End bool
	// Prev and Next are the shown panels above and below in the same column.
	Prev, Next string
}

// firstPlace is a panel's place at the top of its column.
const firstPlace = int(0)

// Cell pairs a placed panel with the page's data. col is the panel's column as drawn,
// so Move up and Move down name the shown panel they pass.
func (v view) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	c := panelCell{P: p, V: v, Top: i == firstPlace, End: i == len(col)-1}
	if !c.Top {
		c.Prev = col[i-1].ID
	}
	if !c.End {
		c.Next = col[i+1].ID
	}
	return c
}

// Editing reports Customize mode.
func (c panelCell) Editing() bool { return c.V.Layout.Editing }

// Empty reports a panel with nothing to show now. Outside Customize it is left out,
// as these sections were before the page had panels.
func (c panelCell) Empty() bool {
	switch c.P.ID {
	case PanelOverdue:
		return len(c.V.Overdue) == 0
	case PanelReminders:
		return len(c.V.Remind) == 0
	case PanelResult:
		d, ok := c.V.Data.(availableData)
		return !ok || d.Result == nil
	}
	return false
}

// panelOp is one Customize button on a panel.
type panelOp struct {
	Base, CSRF, Back, ID, Title, Op, Label, Past string
}

func (c panelCell) op(op, label string) panelOp {
	return panelOp{Base: c.V.Layout.Base, CSRF: c.V.CSRF, Back: c.V.Layout.Back, ID: c.P.ID, Title: c.P.Title, Op: op, Label: label}
}

// Up, Down, Move, Hide and Show are the panel's Customize buttons. Up and Down name the
// shown panel they pass, so panels this viewer does not see are skipped.
func (c panelCell) Up() panelOp {
	o := c.op("up", "Move up")
	o.Past = c.Prev
	return o
}

func (c panelCell) Down() panelOp {
	o := c.op("down", "Move down")
	o.Past = c.Next
	return o
}
func (c panelCell) Hide() panelOp { return c.op("hide", "Hide") }
func (c panelCell) Show() panelOp { return c.op("show", "Show") }
func (c panelCell) Move() panelOp {
	if c.P.Side {
		return c.op("main", "Move to main column")
	}
	return c.op("side", "Move to side column")
}
