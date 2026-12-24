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
// time screens (timelayouts.go) are arranged the same way; their panels keep the time
// page's section ids and its phone layout for the entries table.

// Billing layout page ids, as /api/v1/layout-pages lists them.
const (
	LayoutGenerate = "billing-generate"
	LayoutInvoices = "billing-invoices"
	LayoutInvoice  = "billing-invoice"
	LayoutPayments = "billing-payments"
	LayoutPayment  = "billing-payment"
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
	grid     string
}

// GridClass is the panel grid's class: billing-grid, or the screen's own grid class.
func (l screenLayout) GridClass() string {
	if l.grid != "" {
		return l.grid
	}
	return "billing-grid"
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
	// grid replaces billing-grid on the panel grid, for a screen with its own phone layout.
	grid string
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
		Page: pagelayout.Page{ID: LayoutPayment, Title: "Payment", Panels: []pagelayout.Panel{
			panel("summary", "Payment"),
			panel("finish", "Finish this payment"),
			panel("refunds", "Refunds"),
			panel("refund", "Refund"),
			panel("reverse", "Reverse"),
		}},
		tpl: "payment.html",
		// An action shows only when the service would accept it from this viewer.
		has: func(pg *page, id string) bool {
			switch id {
			case "finish":
				return pg.Pay.CanComplete || pg.Pay.CanFail
			case "refunds":
				return len(pg.Pay.Refunds) > 0
			case "refund":
				return pg.Pay.CanRefund
			case "reverse":
				return pg.Pay.CanReverse
			}
			return true
		},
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
	timeDecl, timeLogDecl, timersDecl, timeEntryDecl, typesDecl, expenseDecl,
}

// Layouts lists the billing screens whose panels users arrange, for the core to register
// with the dashboard's layout store.
func Layouts() []pagelayout.Page {
	out := make([]pagelayout.Page, 0, len(screenDecls)+len(payScreens))
	for _, s := range screenDecls {
		out = append(out, s.Page)
	}
	// The payment screens the core draws (planlayouts.go).
	return append(out, PayLayouts()...)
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
	pg.LayoutID, pg.fold, pg.class, pg.grid = s.Page.ID, s.fold, s.class, s.grid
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
	P  pagelayout.Placed
	Pg *page
	pagelayout.Controls
	Fold bool
	// Class is the panel's extra card class, such as warn.
	Class string
}

// Key names the panel's body template branch: the screen's layout id and the panel id.
func (c panelCell) Key() string { return c.Pg.LayoutID + "/" + c.P.ID }

// Cell pairs a panel with the screen data for the billing-panel template; col is the
// panel's column (or the hidden list) and i its place there.
func (pg *page) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	return panelCell{P: p, Pg: pg, Controls: pg.Layout.Controls(p, i, col, pg.CSRF), Fold: pg.fold[p.ID] && !pg.Layout.Editing, Class: pg.class[p.ID]}
}
