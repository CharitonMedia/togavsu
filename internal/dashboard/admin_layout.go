package dashboard

import (
	"net/http"
	"slices"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The Administrative pages arrange their panels with the same layout store, setup bar
// and Customize buttons as the matter page (internal/pagelayout). Only admins open
// these pages, and pagelayout.Page.Admin keeps their layouts to admins too.

// adminAnchors keeps the element id each panel had before panels, so links and
// fragments such as /admin?tab=modules#trusted-keys still land on it. A panel whose
// form carries its own id (add-user, issue-token, install-module, edit-user) has none.
var adminAnchors = map[string]string{
	pagelayout.AdminPanelMarketplace:    "marketplace",
	pagelayout.AdminPanelModuleAlerts:   "module-alerts",
	pagelayout.AdminPanelInstalled:      "installed-modules",
	pagelayout.AdminPanelReplaced:       "replacements",
	pagelayout.AdminPanelContracts:      "contract-links",
	pagelayout.AdminPanelBannerOrder:    "banner-order",
	pagelayout.AdminPanelTrustedKeys:    "trusted-keys",
	pagelayout.AdminPanelOpeningInvoice: "opening-invoices",
	pagelayout.AdminPanelOpeningCSV:     "opening-csv",
	pagelayout.AdminPanelAICalls:        "ai-call-log",
	pagelayout.AdminPanelBackups:        "backups",
	pagelayout.AdminPanelDestinations:   "backup-destinations",
	pagelayout.AdminPanelRestore:        "restore",
	pagelayout.AdminPanelCarryover:      "carryover",
	pagelayout.AdminPanelUpdates:        "update-history",
	pagelayout.AdminPanelUserWalls:      "walls",
	pagelayout.AdminPanelUserDeactivate: "deactivate",
}

// adminCell is one panel of an admin page and the page data it draws from. CSRF is
// on the cell so the panel bodies keep writing $.CSRF.
type adminCell struct {
	P       pagelayout.Placed
	V       any
	CSRF    string
	Layout  pagelayout.Arrangement
	Top     bool
	End     bool
	Editing bool
	// Prev and Next are the shown panels above and below in the same column.
	Prev, Next string
}

// Anchor is the panel's element id, or "".
func (c adminCell) Anchor() string { return adminAnchors[c.P.ID] }

// adminPanelOp is one Customize button on a panel (the matter page's panel-op form).
type adminPanelOp struct {
	Base, CSRF, Back, ID, Title, Op, Label, Past string
}

func (c adminCell) op(op, label string) adminPanelOp {
	return adminPanelOp{Base: c.Layout.Base, CSRF: c.CSRF, Back: c.Layout.Back, ID: c.P.ID, Title: c.P.Title, Op: op, Label: label}
}

// Up, Down, Move, Hide and Show are the panel's Customize buttons. Up and Down name the
// shown panel they pass, as on the matter page.
func (c adminCell) Up() adminPanelOp {
	o := c.op(PanelUp, "Move up")
	o.Past = c.Prev
	return o
}

func (c adminCell) Down() adminPanelOp {
	o := c.op(PanelDown, "Move down")
	o.Past = c.Next
	return o
}

func (c adminCell) Hide() adminPanelOp { return c.op(PanelHide, "Hide") }
func (c adminCell) Show() adminPanelOp { return c.op(PanelShow, "Show") }
func (c adminCell) Move() adminPanelOp {
	if c.P.Side {
		return c.op(PanelMain, "Move to main column")
	}
	return c.op(PanelSide, "Move to side column")
}

// adminGrid is one tab of an admin page as the viewer arranged it.
type adminGrid struct {
	Main, Side, Hidden []adminCell
	Editing            bool
	// Any is true when the tab has panels at all, shown or hidden.
	Any bool
}

// arrangeGrid splits an arrangement's panels on tab into the main and side columns
// and the hidden list.
func arrangeGrid(l pagelayout.Arrangement, tab, csrf string, v any) adminGrid {
	g := adminGrid{Editing: l.Editing}
	cells := func(ps []pagelayout.Placed) []adminCell {
		out := make([]adminCell, len(ps))
		prev := ""
		for i, p := range ps {
			c := adminCell{P: p, V: v, CSRF: csrf, Layout: l, Prev: prev, Top: prev == "", End: i == len(ps)-1, Editing: l.Editing}
			if !c.End {
				c.Next = ps[i+1].ID
			}
			out[i] = c
			prev = p.ID
		}
		return out
	}
	g.Main, g.Side, g.Hidden = cells(l.In(tab, false, false)), cells(l.In(tab, true, false)), cells(l.HiddenIn(tab))
	g.Any = slices.ContainsFunc(l.Panels, func(p pagelayout.Placed) bool { return p.Tab == tab })
	return g
}

// arrangeAdmin is the viewer's arrangement of the panels of decl on tab, less the
// panels drop names (a panel with nothing to draw, such as Modules in the demo). A tab
// with no panels gets no arrangement and no setup bar.
func (h *Handler) arrangeAdmin(r *http.Request, p domain.Principal, decl pagelayout.Page, tab, back string, drop map[string]bool) (pagelayout.Arrangement, error) {
	pg := pagelayout.Page{ID: decl.ID, Title: decl.Title, Tabs: decl.Tabs, Admin: decl.Admin}
	for _, panel := range decl.OfTab(tab) {
		if !drop[panel.ID] {
			pg.Panels = append(pg.Panels, panel)
		}
	}
	if len(pg.Panels) == 0 {
		return pagelayout.Arrangement{Back: back}, nil
	}
	return h.Arrange(r, p, pg, back)
}

// Grid is the admin tab's arranged panels.
func (v adminView) Grid() adminGrid { return arrangeGrid(v.Layout, v.Tab, v.csrf, v) }

// Grid is the user page's arranged panels.
func (v userPageView) Grid() adminGrid { return arrangeGrid(v.Layout, "", v.csrf, v) }

// arrangeAdminTab sets v.Layout for the admin tab v shows. A panel with no data on
// this request (the Modules panels and the AI call log in the demo, or with no module
// runtime) is left out, as the page left those sections out before.
func (h *Handler) arrangeAdminTab(r *http.Request, p domain.Principal, v *adminView) error {
	drop := map[string]bool{pagelayout.AdminPanelAICalls: v.AICalls == nil}
	for _, panel := range pagelayout.AdminLayout().OfTab(pagelayout.AdminTabModules) {
		drop[panel.ID] = v.Modules == nil
	}
	for _, panel := range pagelayout.AdminLayout().OfTab(pagelayout.AdminTabBackups) {
		drop[panel.ID] = v.BackupsTab == nil
	}
	for _, panel := range pagelayout.AdminLayout().OfTab(pagelayout.AdminTabUpdates) {
		drop[panel.ID] = v.UpdatesTab == nil
	}
	l, err := h.arrangeAdmin(r, p, pagelayout.AdminLayout(), v.Tab, "/admin?tab="+v.Tab, drop)
	if err != nil {
		return err
	}
	v.Layout = l
	if h.CSRF != nil {
		v.csrf = h.CSRF(r)
	}
	return nil
}
