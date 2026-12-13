package billing

import (
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The billing screens are arranged the way the matter page is (internal/pagelayout):
// each screen declares its panels, each user shows, hides and reorders them and moves
// them between the main and side columns, and keeps named setups of the screen. The
// time entry screens are not here; they keep their own layout.

// Billing layout page ids, as /api/v1/layout-pages lists them.
const (
	LayoutGenerate = "billing-generate"
	LayoutInvoices = "billing-invoices"
	LayoutInvoice  = "billing-invoice"
	LayoutPayments = "billing-payments"
	LayoutReports  = "billing-reports"
	LayoutExpenses = "billing-expenses"
)

// screenLayout is the arranged part of a billing screen's page data: the viewer's
// arrangement of the screen's panels, the screen's layout page id, the panels drawn
// folded, and the extra card classes some panels carry.
type screenLayout struct {
	Layout   pagelayout.Arrangement
	LayoutID string
	fold     map[string]bool
	class    map[string]string
}

// screenDecl is one arrangeable billing screen: its declared panels, the template
// that draws it, which panels the screen has for this page view, the panels drawn
// folded (closed until opened) outside Customize, and extra card classes by panel (the
// Overdue panel keeps today's warning card).
type screenDecl struct {
	Page  pagelayout.Page
	tpl   string
	has   func(pg *page, id string) bool
	fold  map[string]bool
	class map[string]string
}

func panel(id, title string) pagelayout.Panel { return pagelayout.Panel{ID: id, Title: title} }

func always(*page, string) bool { return true }

// screenDecls lists the arrangeable billing screens. Each declares its panels in the
// order today's screen draws them, all in the main column, so the standard setup looks
// like the screen did before it had panels.
var screenDecls = []screenDecl{
	{
		Page: pagelayout.Page{ID: LayoutGenerate, Title: "Billing / Generate", Panels: []pagelayout.Panel{
			panel("flat-fees", "Flat-fee matters"),
			panel("hourly", "Hourly and mixed matters with unbilled work"),
		}},
		tpl: "worklist.html", has: always,
	},
	{
		Page: pagelayout.Page{ID: LayoutInvoices, Title: "Invoices", Panels: []pagelayout.Panel{
			panel("overdue", "Overdue"),
			panel("invoices", "Invoices"),
		}},
		tpl: "invoices.html",
		// Overdue shows only while an invoice is overdue, as it always has.
		has: func(pg *page, id string) bool { return id != "overdue" || len(pg.Overdue) > 0 },
		// Overdue keeps the warning card it has always had.
		class: map[string]string{"overdue": "warn"},
	},
	{
		Page: pagelayout.Page{ID: LayoutInvoice, Title: "Invoice", Panels: []pagelayout.Panel{
			panel("summary", "Invoice"),
			panel("draft", "Edit draft"),
			panel("notes", "Messages, notes and dispute"),
			panel("collections", "Collections"),
			panel("payments", "Payments"),
			panel("void", "Void this invoice"),
			panel("history", "Edit history"),
		}},
		tpl: "invoice.html",
		// The same conditions the screen used for each section: a panel the viewer may
		// not use, or that has nothing to show, is not offered.
		has: func(pg *page, id string) bool {
			inv := pg.Invoice
			switch id {
			case "draft":
				return inv.Status == StatusDraft && pg.CanWrite && pg.Staff
			case "notes":
				return pg.CanWrite && pg.Staff && inv.Status != StatusVoid
			case "collections":
				return pg.Collections.Show
			case "payments":
				return len(pg.Payments) > 0
			case "void":
				return pg.CanApprove && inv.Status != StatusVoid
			case "history":
				return pg.Staff
			}
			return true
		},
		fold: map[string]bool{"notes": true, "void": true, "history": true},
	},
	{
		Page: pagelayout.Page{ID: LayoutPayments, Title: "Payments", Panels: []pagelayout.Panel{
			panel("payments", "Payments"),
		}},
		tpl: "payments.html", has: always,
	},
	{
		Page: pagelayout.Page{ID: LayoutReports, Title: "Reports", Panels: []pagelayout.Panel{
			panel("options", "Report options"),
			panel("rows", "Report"),
		}},
		tpl: "report.html", has: always,
	},
	{
		Page: pagelayout.Page{ID: LayoutExpenses, Title: "Expenses", Panels: []pagelayout.Panel{
			panel("bulk", "Bulk entry"),
			panel("recent", "Recent expenses"),
		}},
		tpl:  "expenses.html",
		has:  func(pg *page, id string) bool { return id != "bulk" || pg.CanWrite },
		fold: map[string]bool{"bulk": true},
	},
}

// Layouts lists the billing screens whose panels users arrange, for the core to register
// with the dashboard's layout store.
func Layouts() []pagelayout.Page {
	out := make([]pagelayout.Page, 0, len(screenDecls))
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

// screenBack is the screen's own address, filters kept, without the one-time notice,
// error and Customize flags, for the layout forms to return to.
func screenBack(r *http.Request) string {
	q := r.URL.Query()
	for _, k := range []string{"edit", "notice", "error", "new"} {
		q.Del(k)
	}
	u := url.URL{Path: r.URL.Path, RawQuery: q.Encode()}
	return u.String()
}

// arrange sets pg.Layout for the screen drawn with tpl: the viewer's arrangement and the
// setup bar, or the declared arrangement with no setup controls for a client or when no
// layout store is wired.
func (h *Handler) arrange(r *http.Request, p domain.Principal, pg *page, tpl string) error {
	s, ok := layoutFor(tpl)
	if !ok {
		return nil
	}
	view := pagelayout.Page{ID: s.Page.ID, Title: s.Page.Title}
	for _, panel := range s.Page.Panels {
		if s.has(pg, panel.ID) {
			view.Panels = append(view.Panels, panel)
		}
	}
	back := screenBack(r)
	pg.LayoutID, pg.fold, pg.class = s.Page.ID, s.fold, s.class
	if h.Layouts == nil || ClientOnly(p) {
		pg.Layout = pagelayout.Default(view, back)
		return nil
	}
	a, err := h.Layouts.Arrange(r, p, view, back)
	if err != nil {
		return err
	}
	pg.Layout = a
	return nil
}

// panelCell is one panel and the screen it sits on, for the billing-panel template.
type panelCell struct {
	P    pagelayout.Placed
	Pg   *page
	Top  bool
	End  bool
	Fold bool
	// Class is the panel's extra card class, such as warn.
	Class string
	// Prev and Next are the shown panels above and below in the same column.
	Prev, Next string
}

// Key names the panel's body template branch: the screen's layout id and the panel id.
func (c panelCell) Key() string { return c.Pg.LayoutID + "/" + c.P.ID }

// Cell pairs a panel with the screen data for the billing-panel template; col is the
// panel's column (or the hidden list) and i its place there.
func (pg *page) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	c := panelCell{P: p, Pg: pg, Top: isZero(int64(i)), End: isZero(int64(len(col) - i - 1)), Fold: pg.fold[p.ID] && !pg.Layout.Editing, Class: pg.class[p.ID]}
	if !c.Top {
		c.Prev = col[i-1].ID
	}
	if !c.End {
		c.Next = col[i+1].ID
	}
	return c
}

// panelOp is one Customize button on a panel.
type panelOp struct {
	Base, CSRF, Back, ID, Title, Op, Label, Past string
}

func (c panelCell) op(op, label string) panelOp {
	return panelOp{Base: c.Pg.Layout.Base, CSRF: c.Pg.CSRF, Back: c.Pg.Layout.Back, ID: c.P.ID, Title: c.P.Title, Op: op, Label: label}
}

// Up, Down, Move, Hide and Show are the panel's Customize buttons, as on the matter page.
// Up and Down name the shown panel they pass, so panels this screen leaves out are
// skipped.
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
