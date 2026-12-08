package trust

import (
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The trust screens draw their content as panels the viewer arranges, with named setups
// per page, through the same pagelayout contract the matter page uses. Only how a
// screen is laid out changes here: every panel shows what the page handler already
// read, and ledger rows and totals are read exactly as before.

// arrange sets v.Layout to the viewer's arrangement of decl, leaving out the panels in
// drop (a form the viewer may not use). It answers false after writing an error page.
func (h *Handler) arrange(w http.ResponseWriter, r *http.Request, p domain.Principal, v *view, decl pagelayout.Page, drop ...string) bool {
	skip := map[string]bool{}
	for _, id := range drop {
		skip[id] = true
	}
	pg := pagelayout.Page{ID: decl.ID, Title: decl.Title, Tabs: decl.Tabs}
	for _, panel := range decl.Panels {
		if !skip[panel.ID] {
			pg.Panels = append(pg.Panels, panel)
		}
	}
	back := pageBack(r)
	// Setups are a staff feature: a client who reaches a trust screen sees its standard
	// arrangement with no setup controls.
	if h.Layouts == nil || clientOnly(p) {
		v.Layout = pagelayout.Default(pg, back)
		return true
	}
	a, err := h.Layouts.Arrange(r, p, pg, back)
	if err != nil {
		h.fail(w, r, err)
		return false
	}
	a.Back = back
	v.Layout = a
	return true
}

// pageBack is the screen's own path and filters, where a layout form returns; the
// notice, error and Customize flags are left off.
func pageBack(r *http.Request) string {
	q := url.Values{}
	for k, vs := range r.URL.Query() {
		if k != "edit" && k != "notice" && k != "error" {
			q[k] = vs
		}
	}
	if len(q) == 0 {
		return r.URL.Path
	}
	return r.URL.Path + "?" + q.Encode()
}

// firstPanel is the place of the top panel in a column.
const firstPanel = int(0)

// panelCell is one panel and the screen it sits on, for the trust-panel template.
type panelCell struct {
	P   pagelayout.Placed
	V   *view
	Top bool
	End bool
	// Prev and Next are the shown panels above and below in the same column.
	Prev, Next string
}

// Cell pairs a panel, at place i of its column col, with the screen's data for the
// trust-panel template.
func (v *view) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	c := panelCell{P: p, V: v, Top: i == firstPanel, End: i == len(col)-1}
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
	return panelOp{Base: c.V.Layout.Base, CSRF: c.V.CSRF, Back: c.V.Layout.Back, ID: c.P.ID, Title: c.P.Title, Op: op, Label: label}
}

// Up, Down, Move, Hide and Show are the panel's Customize buttons. Up and Down name the
// shown panel they pass, so a panel this viewer is not offered is skipped.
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

// dropUnless lists panels to leave out of a screen when the viewer lacks what they need.
func dropUnless(ok bool, panels ...string) []string {
	if ok {
		return nil
	}
	return panels
}
