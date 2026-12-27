package practice

import (
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The matters list, new matter, close matter, missing case numbers, notes, activity
// and search screens are arranged the way the matter page is (internal/pagelayout):
// each screen declares its panels, and each firm user shows, hides and reorders them,
// moves them between the main and side columns, and keeps named setups of the screen.

// Layout page ids of these screens, as /api/v1/layout-pages lists them.
const (
	LayoutMatters         = "practice-matters"
	LayoutMatterNew       = "practice-matter-new"
	LayoutMatterClose     = "practice-matter-close"
	LayoutNeedsCaseNumber = "practice-needs-case-number"
	LayoutNotes           = "practice-notes"
	LayoutActivity        = "practice-activity"
	LayoutSearch          = "practice-search"
)

// arrangedScreen is one arrangeable screen: its declared panels, the template that
// draws it, and which panels the screen has for this page view.
type arrangedScreen struct {
	Page pagelayout.Page
	tpl  string
	has  func(pg *page, id string) bool
}

func screenPanel(id, title string) pagelayout.Panel { return pagelayout.Panel{ID: id, Title: title} }

func everyPanel(*page, string) bool { return true }

// arrangedScreens declares each screen's panels in the order the screen drew them
// before it had panels, all in the main column, so the standard setup looks the same.
var arrangedScreens = []arrangedScreen{
	{
		Page: pagelayout.Page{ID: LayoutMatters, Title: "Matters", Panels: []pagelayout.Panel{
			screenPanel("list", "Matters"),
			screenPanel("case-numbers", "Missing case numbers"),
		}},
		tpl: "matters.html", has: everyPanel,
	},
	{
		Page: pagelayout.Page{ID: LayoutMatterNew, Title: "New matter", Panels: []pagelayout.Panel{
			screenPanel("details", "Matter"),
			screenPanel("billing", "Billing"),
		}},
		tpl: "matter_new.html", has: everyPanel,
	},
	{
		Page: pagelayout.Page{ID: LayoutMatterClose, Title: "Close matter", Panels: []pagelayout.Panel{
			screenPanel("money", "Money on this matter"),
			screenPanel("close", "Close matter"),
		}},
		tpl: "close.html", has: everyPanel,
	},
	{
		Page: pagelayout.Page{ID: LayoutNeedsCaseNumber, Title: "Matters missing a case number", Panels: []pagelayout.Panel{
			screenPanel("about", "About this list"),
			screenPanel("matters", "Matters"),
		}},
		tpl: "needs_case_number.html", has: everyPanel,
	},
	{
		Page: pagelayout.Page{ID: LayoutNotes, Title: "Notes", Panels: []pagelayout.Panel{
			screenPanel("filters", "Filter notes"),
			screenPanel("notes", "Notes"),
		}},
		tpl: "notes.html", has: everyPanel,
	},
	{
		Page: pagelayout.Page{ID: LayoutActivity, Title: "Activities Feed", Panels: []pagelayout.Panel{
			screenPanel("tabs", "Show"),
			screenPanel("people", "People"),
			screenPanel("feed", "Activity"),
		}},
		tpl: "activity.html",
		// People shows only when the feed names people, as it always has.
		has: func(pg *page, id string) bool { return id != "people" || len(pg.Feed.People) > 0 },
	},
	{
		Page: pagelayout.Page{ID: LayoutSearch, Title: "Search", Panels: []pagelayout.Panel{
			screenPanel("form", "Search"),
			screenPanel(ScopeMatters, "Matters"),
			screenPanel(ScopePeople, "People"),
			screenPanel(ScopeInvoices, "Invoices"),
			screenPanel(ScopeFiles, "Files"),
		}},
		tpl: "search.html",
		// The form is always there, so an empty or short query still leaves a way to
		// search. A scope shows only when the search read it: the viewer may read it
		// and it is in the search's scope.
		has: func(pg *page, id string) bool {
			if id == "form" {
				return true
			}
			for _, g := range pg.Search.Groups {
				if g.Scope == id {
					return true
				}
			}
			return false
		},
	},
}

// ScreenLayouts lists these screens' layout pages, for the core to register with the
// dashboard's layout store.
func ScreenLayouts() []pagelayout.Page {
	out := make([]pagelayout.Page, 0, len(arrangedScreens))
	for _, s := range arrangedScreens {
		out = append(out, s.Page)
	}
	return out
}

func arrangedFor(tpl string) (arrangedScreen, bool) {
	for _, s := range arrangedScreens {
		if s.tpl == tpl {
			return s, true
		}
	}
	return arrangedScreen{}, false
}

// Arranged is the arranged part of one of these screens' page data: the viewer's
// arrangement of the screen's panels and the screen's layout page id.
type Arranged struct {
	Layout pagelayout.Arrangement
	ID     string
	pg     *page
}

// arrangedCell is one panel and the screen it sits on, for the practice-arranged-panel
// template.
type arrangedCell struct {
	P  pagelayout.Placed
	Pg *page
	pagelayout.Controls
	Editing bool
}

// Key names the panel's body: the screen's layout id and the panel id.
func (c arrangedCell) Key() string { return c.Pg.Arranged.ID + "/" + c.P.ID }

// Cell pairs a panel with the screen data; col is the panel's column (or the hidden
// list) and i its place there.
func (a *Arranged) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) arrangedCell {
	return arrangedCell{P: p, Pg: a.pg, Controls: a.Layout.Controls(p, i, col, a.pg.CSRF), Editing: a.Layout.Editing}
}

// arrangedBack is the screen's address, filters kept, without the one-time notice,
// error and Customize flags, for the layout forms to return to.
func arrangedBack(r *http.Request) string {
	q := r.URL.Query()
	for _, k := range []string{"edit", "notice", "error"} {
		q.Del(k)
	}
	u := url.URL{Path: r.URL.Path, RawQuery: q.Encode()}
	return u.String()
}

// renderArranged draws one of these screens with the viewer's arrangement and the
// setup bar. A client, or a handler with no layout store, gets the declared
// arrangement with no setup controls.
func (h *Handler) renderArranged(w http.ResponseWriter, r *http.Request, p domain.Principal, name string, data page) {
	s, ok := arrangedFor(name)
	if !ok {
		h.render(w, r, name, data)
		return
	}
	view := pagelayout.Page{ID: s.Page.ID, Title: s.Page.Title}
	for _, panel := range s.Page.Panels {
		if s.has(&data, panel.ID) {
			view.Panels = append(view.Panels, panel)
		}
	}
	back := arrangedBack(r)
	a := &Arranged{ID: s.Page.ID}
	if h.Layouts == nil || ClientOnly(p) {
		a.Layout = pagelayout.Default(view, back)
	} else {
		l, err := h.Layouts.Arrange(r, p, view, back)
		if err != nil {
			writeErr(w, err)
			return
		}
		a.Layout = l
	}
	data.Arranged = a
	a.pg = &data
	h.renderFramed(w, r, name, data, data.Scripts, false)
}

// searchPanel is one search scope's hits and the query, for a search screen panel.
type searchPanel struct {
	Group SearchGroup
	Query string
}

// SearchGroup is the search result's group for scope.
func (pg *page) SearchGroup(scope string) searchPanel {
	out := searchPanel{Query: pg.Query}
	for _, g := range pg.Search.Groups {
		if g.Scope == scope {
			out.Group = g
		}
	}
	return out
}
