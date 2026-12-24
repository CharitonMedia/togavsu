package doctender

import (
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The Doc Tender screens draw their content as panels each user arranges, with named
// setups per screen, through the pagelayout contract the matter page uses. Only how a
// screen is laid out changes here: every panel shows what the page handler already
// read, the review form posts the same fields, and person-locked fields are never
// touched by an arrangement.

// Doc Tender layout page ids, as /api/v1/layout-pages lists them.
const (
	LayoutReview = "doctender-review"
	LayoutItem   = "doctender-item"
	LayoutGuide  = "doctender-guide"
	LayoutAdmin  = "doctender-admin"
)

// screenDecl is one arrangeable Doc Tender screen: its declared panels and the
// template that draws it.
type screenDecl struct {
	Page pagelayout.Page
	tpl  string
}

func dtPanel(id, title string) pagelayout.Panel { return pagelayout.Panel{ID: id, Title: title} }

// screenDecls lists the Doc Tender screens. Each declares its panels in the order the
// screen drew them before it had panels, all in the main column, so the standard setup
// looks the same.
var screenDecls = []screenDecl{
	{
		Page: pagelayout.Page{ID: LayoutReview, Title: "Doc Tender review queue", Panels: []pagelayout.Panel{
			dtPanel("about", "About the queue"),
			dtPanel("filter", "Show"),
			dtPanel("items", "Files to review"),
		}},
		tpl: "review.html",
	},
	{
		Page: pagelayout.Page{ID: LayoutItem, Title: "Doc Tender review item", Panels: []pagelayout.Panel{
			dtPanel("file", "File and problem"),
			dtPanel("evidence", "Text written to give orders to an AI model"),
			dtPanel("best", "Doc Tender's best answer"),
			dtPanel("decide", "Decide"),
		}},
		tpl: "item.html",
	},
	{
		Page: pagelayout.Page{ID: LayoutGuide, Title: "Doc Tender guide", Panels: []pagelayout.Panel{
			dtPanel("reads", "Doc Tender reads each file as it lands"),
			dtPanel("names", "How names are made"),
			dtPanel("category", "How a category is picked"),
			dtPanel("queue", "Only exceptions reach the review queue"),
			dtPanel("setup", "Admins set it on two pages and the AI tab"),
		}},
		tpl: "guide.html",
	},
	{
		// The settings page is for admins only, so only admins keep layouts of it.
		Page: pagelayout.Page{ID: LayoutAdmin, Title: "Doc Tender settings", Admin: true, Panels: []pagelayout.Panel{
			dtPanel("status", "Doc Tender status"),
			dtPanel("naming", "Naming pattern"),
			dtPanel("categories", "Categories"),
			dtPanel("document-types", "Document types"),
			dtPanel("spend", "AI spend by day, matter, and file type"),
		}},
		tpl: "admin.html",
	},
}

// Layouts lists the Doc Tender screens whose panels users arrange, for the core to
// register with the dashboard's layout store.
func Layouts() []pagelayout.Page {
	out := make([]pagelayout.Page, zero, len(screenDecls))
	for _, s := range screenDecls {
		out = append(out, s.Page)
	}
	return out
}

func layoutFor(tpl string) (screenDecl, bool) {
	for _, s := range screenDecls {
		if s.tpl == tpl {
			return s, true
		}
	}
	return screenDecl{}, false
}

// has reports whether the screen has something to show in a panel. A review item
// without quoted injection text has no evidence panel, as the screen always worked.
func (d *pageData) has(id string) bool {
	if id == "evidence" {
		return d.Item != nil && len(d.Item.Evidence()) > zero
	}
	return true
}

// screenBack is the screen's address, filters kept, without the one-time notice,
// error and Customize flags, for the layout forms to return to.
func screenBack(r *http.Request) string {
	q := r.URL.Query()
	for _, k := range []string{"edit", "notice", "error"} {
		q.Del(k)
	}
	// Naming, category and document type forms POST to their own paths and, on a validation error,
	// draw this screen in place. Layout controls must return to the admin page's GET.
	path := r.URL.Path
	if path == "/admin/doc-tender/naming" || path == "/admin/doc-tender/categories" || path == "/admin/doc-tender/document-types" {
		path = "/admin/doc-tender"
	}
	u := url.URL{Path: path, RawQuery: q.Encode()}
	return u.String()
}

// arrange sets d.Layout for the screen drawn with tpl: the viewer's arrangement and the
// setup bar, or the declared arrangement with no setup controls for a client or when no
// layout store is wired. Every firm user arranges the screens they can open.
func (h *Handler) arrange(r *http.Request, p domain.Principal, d *pageData, tpl string) error {
	s, ok := layoutFor(tpl)
	if !ok {
		return nil
	}
	view := pagelayout.Page{ID: s.Page.ID, Title: s.Page.Title, Admin: s.Page.Admin}
	for _, panel := range s.Page.Panels {
		if d.has(panel.ID) {
			view.Panels = append(view.Panels, panel)
		}
	}
	back := screenBack(r)
	d.LayoutID = s.Page.ID
	if h.Layouts == nil || !staffLike(p) {
		d.Layout = pagelayout.Default(view, back)
		return nil
	}
	a, err := h.Layouts.Arrange(r, p, view, back)
	if err != nil {
		return err
	}
	d.Layout = a
	return nil
}

// panelCell is one panel and the screen it sits on, for the dt-panel template.
type panelCell struct {
	P pagelayout.Placed
	D *pageData
	pagelayout.Controls
}

// Key names the panel's body template branch: the screen's layout id and the panel id.
func (c panelCell) Key() string { return c.D.LayoutID + "/" + c.P.ID }

// Cell pairs a panel with the screen data for the dt-panel template; col is the
// panel's column (or the hidden list) and i its place there.
func (d *pageData) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	return panelCell{P: p, D: d, Controls: d.Layout.Controls(p, i, col, d.CSRF)}
}
