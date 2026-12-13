package files

import (
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The files pages keep each user's arrangement and named setups in the dashboard's
// layout store, the same way the matter page does (internal/pagelayout): a page draws
// the setup bar (Layout.Tools), its shown panels in the main and side columns, and in
// Customize mode the panel buttons and the hidden panels.

// arrange fills data.Layout with p's arrangement of pg. back is the page with its
// view (folder, trash, search) so the setup forms return to the same view. A client
// reading their own matter's files keeps no layouts (the store is for firm users), so
// they get the page's declared arrangement with no setup controls.
func (h *Handler) arrange(r *http.Request, p domain.Principal, pg pagelayout.Page, back string, data *pageData) error {
	if h.Layouts == nil || !keepsLayouts(p) {
		data.Layout = pagelayout.Default(pg, back)
		return nil
	}
	a, err := h.Layouts.Arrange(r, p, pg, back)
	if err != nil {
		return err
	}
	a.Back = back
	data.Layout = a
	return nil
}

// keepsLayouts reports a viewer the layout store serves: anyone holding a role other
// than client, as the dashboard decides.
func keepsLayouts(p domain.Principal) bool {
	for _, r := range p.Roles {
		if r != domain.RoleClient {
			return true
		}
	}
	return false
}

// viewPath is path with the query keys that pick a view, and no others (no edit,
// notice or error), so a setup form returns to what the user was looking at.
func viewPath(path string, q url.Values, keys ...string) string {
	v := url.Values{}
	for _, k := range keys {
		if s := q.Get(k); s != "" {
			v.Set(k, s)
		}
	}
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

// Main and Side list the shown panels of each column; Hidden lists the hidden ones.
func (d *pageData) Main() []pagelayout.Placed { return d.Layout.In("", false, false) }
func (d *pageData) Side() []pagelayout.Placed { return d.Layout.In("", true, false) }
func (d *pageData) Hidden() []pagelayout.Placed {
	return d.Layout.HiddenIn("")
}

// first is a column's first place.
const first = int(0)

// panelCell is one panel and the page it sits on, for the doc-panel template.
type panelCell struct {
	P   pagelayout.Placed
	D   *pageData
	Top bool
	End bool
	// Prev and Next are the shown panels above and below in the same column.
	Prev, Next string
}

// Cell pairs a panel with the page data; col is the column it is shown in.
func (d *pageData) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	c := panelCell{P: p, D: d, Top: i == first, End: i == len(col)-1}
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
	return panelOp{Base: c.D.Layout.Base, CSRF: c.D.CSRF, Back: c.D.Layout.Back, ID: c.P.ID, Title: c.P.Title, Op: op, Label: label}
}

// Up, Down, Move, Hide and Show are the panel's Customize buttons. Up and Down name the
// shown panel they pass, so hidden panels are skipped.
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
