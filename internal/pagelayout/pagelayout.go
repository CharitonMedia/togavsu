// Package pagelayout is the contract between a staff page and the per-user layouts
// the dashboard keeps (PRD 8.6, on every page). A page declares its panels and their
// default arrangement; each user can show, hide and reorder them, move them between
// the main and side columns, and keep named setups of the page, one of them the
// default. The dashboard stores the arrangement and draws the setup controls, so an
// area (practice, billing, trust) never imports the dashboard: it asks a Layouts
// value the core hands it, the way it asks frame for the shell.
//
// Access never lives here. A page puts only the panels its viewer may read into the
// Page it passes, and each panel's data still comes from the domain service called as
// the viewer.
package pagelayout

import (
	"html/template"
	"net/http"
	"regexp"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Panel is one block of information a page can show.
type Panel struct {
	ID    string
	Title string
	// Tab is the page tab the panel sits on; empty on a page without tabs.
	Tab string
	// Side starts the panel in the narrow side column.
	Side bool
	// Hidden starts the panel hidden.
	Hidden bool
	// Module is the contributing module's id; empty for core panels.
	Module string
}

// Tab is one tab of a page. Path, when set, is a page of its own the tab opens (a
// module's framed matter tab) instead of a set of panels.
type Tab struct {
	ID     string
	Title  string
	Path   string
	Module string
}

// Page declares a page's tabs and panels, in their default order.
type Page struct {
	// ID is the layout key, such as "matter". "home" is the home screen's grid.
	ID     string
	Title  string
	Tabs   []Tab
	Panels []Panel
	// Admin marks a page only admins open; only admins keep layouts of it.
	Admin bool
	// Roles optionally narrows layout access and role defaults to listed staff
	// roles. The panel's data still requires its own service authorization.
	Roles []domain.Role
	// ValidatePanel opts a core page into resizable panels with page-owned,
	// validated presentation filters. It receives the complete preferences
	// for one panel; an empty filter map is a valid default.
	ValidatePanel func(id string, prefs PanelPreferences) error
}

// PanelPreferences is a panel's presentation only: no data access, authority,
// task state or membership is derived from these settings.
type PanelPreferences struct {
	Width   int
	Height  int
	Filters map[string]string
}

// Placed is a panel as the viewer has arranged it.
type Placed struct {
	Panel
	PanelPreferences
	// Order is the panel's place in its column.
	Order int
}

// Arrangement is the viewer's layout of one page and the controls to change it.
type Arrangement struct {
	// Panels are every panel of the page in display order, side column after main,
	// hidden ones included (Hidden set).
	Panels []Placed
	// Editing is true while the viewer customizes the page (?edit=1).
	Editing bool
	// Base is where the panel and setup forms post, such as /pages/matter.
	Base string
	// Back is the page path the forms return to.
	Back string
	// Tools is the setup bar: setup picker, Customize, Save as, Reset and Manage setups.
	Tools template.HTML
}

// Visible reports whether the panel is shown.
func (a Arrangement) Visible(id string) bool {
	for _, p := range a.Panels {
		if p.ID == id {
			return !p.Hidden
		}
	}
	return false
}

// In lists the panels of one tab and column, shown ones only unless hidden is true.
func (a Arrangement) In(tab string, side, hidden bool) []Placed {
	var out []Placed
	for _, p := range a.Panels {
		if p.Tab == tab && p.Side == side && p.Hidden == hidden {
			out = append(out, p)
		}
	}
	return out
}

// HiddenIn lists the hidden panels of one tab, in order.
func (a Arrangement) HiddenIn(tab string) []Placed {
	var out []Placed
	for _, p := range a.Panels {
		if p.Tab == tab && p.Hidden {
			out = append(out, p)
		}
	}
	return out
}

// Layouts is what the core gives an area: the viewer's arrangement of a page with its
// setup controls. back is the path the setup forms return to.
type Layouts interface {
	Arrange(r *http.Request, p domain.Principal, page Page, back string) (Arrangement, error)
}

// slug is the page id rule. A panel id's module part follows domain.ValidModuleID.
var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ModulePanelID is the panel id of a module's panel on a page: "module.<module>.<id>".
func ModulePanelID(module, id string) string { return "module." + module + "." + id }

// IsModulePanel reports a well-formed module panel id.
func IsModulePanel(id string) bool {
	rest, ok := strings.CutPrefix(id, "module.")
	if !ok {
		return false
	}
	mod, item, ok := strings.Cut(rest, ".")
	return ok && domain.ValidModuleID(mod) && item != "" && len(item) <= domain.PanelItemMaxLen && !strings.ContainsAny(item, "/?#&")
}

// ValidPageID reports a page id a layout may be stored under: a core page's slug or a
// module page's "m.<module>.<page>" (ModulePageID).
func ValidPageID(id string) bool { return slug.MatchString(id) || IsModulePage(id) }

// Default is a page's declared arrangement with no setup controls, for a page drawn
// without a Layouts value (an area served on its own, as in its package tests).
func Default(pg Page, back string) Arrangement {
	a := Arrangement{Back: back}
	for _, side := range []bool{false, true} {
		var n int
		for _, p := range pg.Panels {
			if p.Side == side {
				a.Panels = append(a.Panels, Placed{Panel: p, Order: n})
				n++
			}
		}
	}
	return a
}

// TabOf is the tab a panel belongs on: its own, or the page's first tab for a module
// panel that names none.
func (pg Page) TabOf(p Panel) string {
	if p.Tab != "" || len(pg.Tabs) == 0 {
		return p.Tab
	}
	return pg.Tabs[0].ID
}

// Controls describes the Customize buttons for one panel in a displayed column.
type Controls struct {
	Top, End   bool
	Prev, Next string
	side       bool
	button     PanelOp
}

// PanelOp is one Customize form, including the visible neighbor to pass.
type PanelOp struct {
	Base, CSRF, Back, ID, Title, Op, Label, Past string
}

// Controls uses the displayed column so moving a panel skips hidden neighbors.
func (a Arrangement) Controls(p Placed, i int, col []Placed, csrf string) Controls {
	const first = int(0)
	c := Controls{Top: i == first, End: i == len(col)-1, side: p.Side,
		button: PanelOp{Base: a.Base, CSRF: csrf, Back: a.Back, ID: p.ID, Title: p.Title}}
	if !c.Top {
		c.Prev = col[i-1].ID
	}
	if !c.End {
		c.Next = col[i+1].ID
	}
	return c
}

func (c Controls) op(op, label, past string) PanelOp {
	c.button.Op, c.button.Label, c.button.Past = op, label, past
	return c.button
}

func (c Controls) Up() PanelOp   { return c.op("up", "Move up", c.Prev) }
func (c Controls) Down() PanelOp { return c.op("down", "Move down", c.Next) }
func (c Controls) Hide() PanelOp { return c.op("hide", "Hide", "") }
func (c Controls) Show() PanelOp { return c.op("show", "Show", "") }
func (c Controls) Move() PanelOp {
	if c.side {
		return c.op("main", "Move to main column", "")
	}
	return c.op("side", "Move to side column", "")
}
