package courtcal

import (
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The court dates screens keep per-user layouts like the other calendar pages
// (internal/calendar/layouts.go): each user shows, hides and reorders a page's panels,
// moves them between the main and side columns, and keeps named setups of the page.
// The dashboard stores the arrangements under these page and panel ids.
const (
	PageQueue  = "calendar-court-proposals"
	PageReview = "calendar-court-proposal"
)

// Panel ids.
const (
	PanelRules     = "rules"
	PanelDrop      = "drop"
	PanelProposals = "proposals"
	PanelDocument  = "document"
	PanelPassage   = "passage"
	PanelChecks    = "checks"
	PanelDecide    = "decide"
)

// Layouts declares the court dates pages and their panels in the default arrangement,
// which draws each page as it looked before it had panels: one column, in this order.
// The core registers them with the layout store at startup.
func Layouts() []pagelayout.Page {
	panel := func(id, title string) pagelayout.Panel { return pagelayout.Panel{ID: id, Title: title} }
	return []pagelayout.Page{
		{ID: PageQueue, Title: "Court dates to review", Panels: []pagelayout.Panel{
			panel(PanelRules, "Deadline rules"), panel(PanelDrop, "Add a court document"), panel(PanelProposals, "Dates to review"),
		}},
		{ID: PageReview, Title: "Review court date", Panels: []pagelayout.Panel{
			panel(PanelDocument, "Document"), panel(PanelPassage, "Supporting passage"), panel(PanelChecks, "Overlaps and open questions"),
			panel(PanelDecide, "Your decision"),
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

// backPath is the page a layout form returns to: this page with its query, less the
// Customize switch and the one-time notices.
func backPath(r *http.Request) string {
	if r.Method != http.MethodGet {
		return r.URL.Path
	}
	q := r.URL.Query()
	for _, k := range []string{"edit", "notice", "error", "waiting", "bulk_error"} {
		q.Del(k)
	}
	if len(q) == 0 {
		return r.URL.Path
	}
	return r.URL.Path + "?" + q.Encode()
}

// shell is the layout part of a court dates page: its page id and the viewer's
// arrangement with the setup bar.
type shell struct {
	Page   string
	Layout pagelayout.Arrangement
}

// arrange returns the viewer's arrangement of page. A client-only viewer, and a
// handler without a layout store, get the page's default arrangement.
func (h *Handler) arrange(r *http.Request, p domain.Principal, page string) (shell, error) {
	pg, back := layoutOf(page), backPath(r)
	if h.Layouts == nil || practice.ClientOnly(p) {
		return shell{Page: page, Layout: pagelayout.Default(pg, back)}, nil
	}
	a, err := h.Layouts.Arrange(r, p, pg, back)
	if err != nil {
		return shell{}, err
	}
	a.Back = back
	return shell{Page: page, Layout: a}, nil
}

// panelCell is one panel and the page it sits on, for the court-panel template.
type panelCell struct {
	P    pagelayout.Placed
	V    any
	Page string
	pagelayout.Controls
	editing, empty bool
}

func cell(s shell, v any, csrf string, p pagelayout.Placed, i int, col []pagelayout.Placed, empty bool) panelCell {
	return panelCell{P: p, V: v, Page: s.Page, Controls: s.Layout.Controls(p, i, col, csrf), editing: s.Layout.Editing, empty: empty}
}

// Editing reports Customize mode.
func (c panelCell) Editing() bool { return c.editing }

// Empty reports a panel with nothing to show now. Outside Customize it is left out.
func (c panelCell) Empty() bool { return c.empty }

// Cell pairs a placed panel of the queue with the page's data. col is the panel's
// column as drawn, so Move up and Move down name the shown panel they pass.
func (v queueView) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	return cell(v.shell, v, v.CSRF, p, i, col, false)
}

// Cell pairs a placed panel of the review page with its data. Overlaps and open
// questions is empty when the proposal has neither.
func (v reviewView) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	empty := p.ID == PanelChecks && v.Row.Conflict == "" && v.Row.Resolution == ""
	return cell(v.shell, v, v.CSRF, p, i, col, empty)
}
