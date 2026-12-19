package calsync

import (
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The connected calendars screens keep per-user layouts like the other calendar pages
// (internal/calendar/layouts.go): each user shows, hides and reorders a page's panels,
// moves them between the main and side columns, and keeps named setups of the page.
// The dashboard stores the arrangements under these page and panel ids.
const (
	PageConnected = "calendar-connected"
	PageDeleted   = "calendar-connected-deleted"
	PageLink      = "calendar-connected-link"
)

// Panel ids. Accounts, Firm calendar and People's calendars are admin panels: a page
// drawn for anyone else leaves them out of the page it arranges.
const (
	PanelAccounts = "accounts"
	PanelFirm     = "firm"
	PanelPeople   = "people"
	PanelMine     = "mine"
	PanelMore     = "more"
	PanelAbout    = "about"
	PanelEvents   = "events"
	PanelEvent    = "event"
	PanelSearch   = "search"
	PanelMatches  = "matches"
)

var adminPanels = map[string]bool{PanelAccounts: true, PanelFirm: true, PanelPeople: true}

// Layouts declares the connected calendars pages and their panels in the default
// arrangement, which draws each page as it looked before it had panels: one column, in
// this order. The core registers them with the layout store at startup.
func Layouts() []pagelayout.Page {
	panel := func(id, title string) pagelayout.Panel { return pagelayout.Panel{ID: id, Title: title} }
	return []pagelayout.Page{
		{ID: PageConnected, Title: "Connected calendars", Panels: []pagelayout.Panel{
			panel(PanelAccounts, "Accounts"), panel(PanelFirm, "Firm calendar"), panel(PanelPeople, "People's calendars"),
			panel(PanelMine, "Your calendar"), panel(PanelMore, "Deleted events and settings"),
		}},
		{ID: PageDeleted, Title: "Deleted in outside calendars", Panels: []pagelayout.Panel{
			panel(PanelAbout, "About this list"), panel(PanelEvents, "Deleted events"),
		}},
		{ID: PageLink, Title: "Link to a matter", Panels: []pagelayout.Panel{
			panel(PanelEvent, "Event"), panel(PanelSearch, "Find a matter"), panel(PanelMatches, "Matching matters"),
		}},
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

// pageOf is the layout page a template draws; empty for a page without panels.
var pageOf = map[string]string{"connected.html": PageConnected, "deleted.html": PageDeleted, "link.html": PageLink}

// viewerPage is the page as this viewer may see it: Connected calendars leaves out the
// admin panels unless the viewer is an admin.
func viewerPage(id string, v page) pagelayout.Page {
	pg := layoutOf(id)
	d, ok := v.Data.(connectedData)
	if id != PageConnected || (ok && d.Admin) {
		return pg
	}
	var keep []pagelayout.Panel
	for _, p := range pg.Panels {
		if !adminPanels[p.ID] {
			keep = append(keep, p)
		}
	}
	pg.Panels = keep
	return pg
}

// backPath is the page a layout form returns to: this page with its query, less the
// Customize switch and any notice. A refused form on Connected calendars posts to a
// path of its own, so its page returns to Connected calendars.
func backPath(r *http.Request, id string) string {
	if r.Method != http.MethodGet {
		if id == PageConnected {
			return "/calendar/connected"
		}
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

// arrange puts the viewer's arrangement of the template's page on v. A template
// without panels is left as it is. A client-only viewer, and a handler without a
// layout store, get the page's default arrangement.
func (h *Handler) arrange(r *http.Request, name string, v *page) error {
	id, ok := pageOf[name]
	if !ok {
		return nil
	}
	pg, back := viewerPage(id, *v), backPath(r, id)
	v.Page = id
	var p domain.Principal
	if h.Layouts != nil {
		var err error
		if p, err = h.principal(r); err != nil {
			return err
		}
	}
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

// panelCell is one panel and the page it sits on, for the sync-panel template.
type panelCell struct {
	P pagelayout.Placed
	V page
	pagelayout.Controls
}

// Cell pairs a placed panel with the page's data. col is the panel's column as drawn,
// so Move up and Move down name the shown panel they pass.
func (v page) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	return panelCell{P: p, V: v, Controls: v.Layout.Controls(p, i, col, v.CSRF)}
}

// Editing reports Customize mode.
func (c panelCell) Editing() bool { return c.V.Layout.Editing }

// Empty reports a panel with nothing to show now. Outside Customize it is left out, as
// the search results were before the page had panels.
func (c panelCell) Empty() bool {
	if c.P.ID == PanelMatches {
		d, ok := c.V.Data.(linkEventData)
		return !ok || !d.Searched
	}
	return false
}
