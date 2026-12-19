package modules

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// LayoutPage is one module screen whose panels each user arranges, the way core screens
// are arranged (PRD 8.6): manifest layout_pages. The core keeps each user's arrangement
// and saved setups under the page id m.<module>.<id>; the module draws the panels in
// that order and asks the core to change it (pkg/modulekit layout calls).
type LayoutPage struct {
	ID     string            `json:"id"`
	Title  string            `json:"title"`
	Tabs   []LayoutPageTab   `json:"tabs"`
	Panels []LayoutPagePanel `json:"panels"`
}

// LayoutPageTab is one tab of a module layout page.
type LayoutPageTab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// LayoutPagePanel is one panel of a module layout page, in the order the page draws it
// before anyone arranges it. Tab names one of the page's tabs; on a page with tabs an
// empty tab means the first one. Side starts it in the side column, Hidden hidden.
type LayoutPagePanel struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Tab    string `json:"tab"`
	Side   bool   `json:"side"`
	Hidden bool   `json:"hidden"`
}

// LayoutPages is what the module runtime needs from the dashboard for module screens:
// listing an enabled module's layout pages and dropping them when it goes. The module
// layout calls a frame's module makes go through it too (layouthttp.go).
// *dashboard.Service satisfies it.
type LayoutPages interface {
	AddModulePages(module string, pages []pagelayout.Page) error
	RemoveModulePages(module string)
	ModuleArrange(ctx context.Context, p domain.Principal, module, page string) (dashboard.ModuleArrangement, error)
	ModulePanelOp(ctx context.Context, p domain.Principal, module, page, panel, op, past string) error
	ModuleSaveSetup(ctx context.Context, p domain.Principal, module, page, name string, makeDefault bool) (dashboard.Layout, error)
	ModuleApplySetup(ctx context.Context, p domain.Principal, module, page string, id domain.ID) (dashboard.Layout, error)
	ModuleDefaultSetup(ctx context.Context, p domain.Principal, module, page string, id domain.ID) (dashboard.Layout, error)
	ModuleDeleteSetup(ctx context.Context, p domain.Principal, module, page string, id domain.ID) error
	ModuleReset(ctx context.Context, p domain.Principal, module, page string, id domain.ID) (dashboard.Layout, error)
	ModuleRenameSetup(ctx context.Context, p domain.Principal, module, page, name string, id domain.ID) (dashboard.Layout, error)
	ModuleOverwriteSetup(ctx context.Context, p domain.Principal, module, page string, id domain.ID) (dashboard.Layout, error)
	ModuleSetRoleLayout(ctx context.Context, p domain.Principal, module, page, role string) (dashboard.RoleLayout, error)
}

// PageLayouts converts the manifest's layout pages for the dashboard's page registry.
// A panel with no tab on a page with tabs goes on the first tab.
func (m Manifest) PageLayouts() []pagelayout.Page {
	out := make([]pagelayout.Page, 0, len(m.LayoutPages))
	for _, lp := range m.LayoutPages {
		pg := pagelayout.Page{ID: pagelayout.ModulePageID(m.ID, lp.ID), Title: lp.Title}
		for _, t := range lp.Tabs {
			pg.Tabs = append(pg.Tabs, pagelayout.Tab{ID: t.ID, Title: t.Title})
		}
		for _, p := range lp.Panels {
			tab := p.Tab
			if tab == "" && len(lp.Tabs) > 0 {
				tab = lp.Tabs[0].ID
			}
			pg.Panels = append(pg.Panels, pagelayout.Panel{ID: p.ID, Title: p.Title, Tab: tab, Side: p.Side, Hidden: p.Hidden})
		}
		out = append(out, pg)
	}
	return out
}

// LayoutPage returns the layout page with id.
func (m Manifest) LayoutPage(id string) (LayoutPage, bool) {
	for _, lp := range m.LayoutPages {
		if lp.ID == id {
			return lp, true
		}
	}
	return LayoutPage{}, false
}

// layoutTitle is a title a layout page, tab or panel may show: not blank, one line, at
// most domain.ModuleLayoutTitleMax characters.
func layoutTitle(t string) bool {
	if strings.TrimSpace(t) == "" || utf8.RuneCountInString(t) > domain.ModuleLayoutTitleMax {
		return false
	}
	return strings.IndexFunc(t, unicode.IsControl) < int(0)
}

var (
	layoutIDRule    = fmt.Sprintf("a lower-case slug that starts with a letter, at most %d characters", domain.ModuleLayoutIDMaxLen)
	layoutTitleRule = fmt.Sprintf("a title of one line, at most %d characters", domain.ModuleLayoutTitleMax)
)

func (m Manifest) validateLayoutPages(ok func(error) bool) bool {
	if len(m.LayoutPages) > domain.ModuleLayoutPagesMax {
		return ok(invalid("layout_pages", fmt.Sprintf("a module declares at most %d layout pages", domain.ModuleLayoutPagesMax)))
	}
	pages := map[string]bool{}
	for i, lp := range m.LayoutPages {
		f := fmt.Sprintf("layout_pages[%d]", i)
		if !pagelayout.ValidModuleItemID(lp.ID) || pages[lp.ID] {
			if !ok(invalid(f+".id", "layout page ids are unique; each is "+layoutIDRule)) {
				return false
			}
			continue
		}
		pages[lp.ID] = true
		if !layoutTitle(lp.Title) && !ok(invalid(f+".title", "a layout page needs "+layoutTitleRule)) {
			return false
		}
		if len(lp.Tabs) > domain.ModuleLayoutTabsMax && !ok(invalid(f+".tabs", fmt.Sprintf("a layout page has at most %d tabs", domain.ModuleLayoutTabsMax))) {
			return false
		}
		tabs := map[string]bool{}
		for j, t := range lp.Tabs {
			tf := fmt.Sprintf("%s.tabs[%d]", f, j)
			if !pagelayout.ValidModuleItemID(t.ID) || tabs[t.ID] {
				if !ok(invalid(tf+".id", "tab ids are unique on the page; each is "+layoutIDRule)) {
					return false
				}
				continue
			}
			tabs[t.ID] = true
			if !layoutTitle(t.Title) && !ok(invalid(tf+".title", "a tab needs "+layoutTitleRule)) {
				return false
			}
		}
		if (len(lp.Panels) == int(0) || len(lp.Panels) > domain.ModuleLayoutPanelsMax) &&
			!ok(invalid(f+".panels", fmt.Sprintf("a layout page has 1 to %d panels", domain.ModuleLayoutPanelsMax))) {
			return false
		}
		panels := map[string]bool{}
		for j, p := range lp.Panels {
			pf := fmt.Sprintf("%s.panels[%d]", f, j)
			if !pagelayout.ValidModuleItemID(p.ID) || panels[p.ID] {
				if !ok(invalid(pf+".id", "panel ids are unique on the page; each is "+layoutIDRule)) {
					return false
				}
				continue
			}
			panels[p.ID] = true
			if !layoutTitle(p.Title) && !ok(invalid(pf+".title", "a panel needs "+layoutTitleRule)) {
				return false
			}
			if p.Tab != "" && !tabs[p.Tab] && !ok(invalid(pf+".tab", "tab names one of this page's tabs")) {
				return false
			}
		}
	}
	return true
}
