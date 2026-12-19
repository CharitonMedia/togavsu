package dashboard

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// Module screens (manifest layout_pages) keep per-user layouts like core screens. The
// module runtime registers an enabled module's pages here under
// pagelayout.ModulePageID(module, page) and drops them when the module is disabled or
// removed, so GET /api/v1/layout-pages lists them and /api/v1/me/layout?page= reads and
// writes them. A module draws its screen in its frame, so it reads and changes the
// viewer's arrangement through the Module* calls below, made with its API token and the
// frame's context token: the principal is then the viewer, with ModuleID the calling
// module, and a module reaches only the pages it declares.

// AddModulePages registers module's layout pages, replacing those it had. Every page id
// must be pagelayout.ModulePageID(module, ...); nothing is registered if one is not.
func (s *Service) AddModulePages(module string, pages []pagelayout.Page) error {
	for _, pg := range pages {
		if mod, _, ok := pagelayout.SplitModulePage(pg.ID); !ok || mod != module {
			return domain.Invalid("page", "module page "+pg.ID+" must be named m."+module+".<page>")
		}
	}
	s.pages.mu.Lock()
	defer s.pages.mu.Unlock()
	s.dropModulePages(module)
	for _, pg := range pages {
		core := pagelayout.Page{ID: pg.ID, Title: pg.Title, Tabs: pg.Tabs}
		for _, p := range pg.Panels {
			p.Module = ""
			core.Panels = append(core.Panels, p)
		}
		s.pages.pages[pg.ID] = pageDef{core}
	}
	return nil
}

// RemoveModulePages stops listing module's layout pages. Saved layouts stay stored, so
// re-enabling the module brings each user's arrangement back.
func (s *Service) RemoveModulePages(module string) {
	s.pages.mu.Lock()
	defer s.pages.mu.Unlock()
	s.dropModulePages(module)
}

// dropModulePages runs under s.pages.mu.
func (s *Service) dropModulePages(module string) {
	for id := range s.pages.pages {
		if mod, _, ok := pagelayout.SplitModulePage(id); ok && mod == module {
			delete(s.pages.pages, id)
		}
	}
}

// ModuleArrangement is the viewer's arrangement of one module page, for the module to
// draw: every panel in display order (main column first, then side, hidden ones
// included), the viewer's saved setups and the Reset choices.
type ModuleArrangement struct {
	Page    string        `json:"page"`
	Title   string        `json:"title"`
	Tabs    []LayoutTab   `json:"tabs"`
	Panels  []ModulePanel `json:"panels"`
	Setups  []ModuleSetup `json:"setups"`
	Options []ModuleSetup `json:"reset_options"`
	// Current is the name of the setup the page shows now, empty for unsaved changes.
	Current    string `json:"current"`
	SetupLimit int    `json:"setup_limit"`
	CanSave    bool   `json:"can_save"`
}

// ModulePanel is one panel as the viewer arranged it. Order is its place in its column.
type ModulePanel struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Tab    string `json:"tab"`
	Column string `json:"column"`
	Side   bool   `json:"side"`
	Hidden bool   `json:"hidden"`
	Order  int    `json:"order"`
}

// ModuleSetup is one saved setup or Reset choice. The standard layout's id is
// RoleOptionID.
type ModuleSetup struct {
	ID      domain.ID `json:"id"`
	Name    string    `json:"name"`
	Default bool      `json:"default"`
	Current bool      `json:"current"`
}

// Panel columns as ModulePanel.Column names them.
const (
	ColumnMain = "main"
	ColumnSide = "side"
)

// modulePage checks that p is module's call for a viewer and returns the page.
func (s *Service) modulePage(p domain.Principal, module, page string) (pageDef, string, error) {
	if p.ModuleID == "" || p.ModuleID != module {
		return pageDef{}, "", domain.Forbidden("a module arranges only the pages it declares")
	}
	if p.UserID.IsZero() {
		return pageDef{}, "", domain.Invalid("context_token", "send the frame's context token so the core knows whose layout to use")
	}
	id := pagelayout.ModulePageID(module, page)
	if !pagelayout.IsModulePage(id) {
		return pageDef{}, "", domain.NotFound("page")
	}
	if err := s.pageOK(p, id); err != nil {
		return pageDef{}, "", err
	}
	def, _ := s.pages.get(id)
	return def, id, nil
}

// ModuleArrange is the viewer's arrangement of module's page.
func (s *Service) ModuleArrange(ctx context.Context, p domain.Principal, module, page string) (ModuleArrangement, error) {
	def, id, err := s.modulePage(p, module, page)
	if err != nil {
		return ModuleArrangement{}, err
	}
	placed, err := s.Arrange(ctx, p, def.Page)
	if err != nil {
		return ModuleArrangement{}, err
	}
	ls, err := s.LayoutsOn(ctx, p, id)
	if err != nil {
		return ModuleArrangement{}, err
	}
	opts, err := s.ResetOptionsOn(ctx, p, id)
	if err != nil {
		return ModuleArrangement{}, err
	}
	cur, err := s.WorkingOn(ctx, p, id)
	if err != nil {
		return ModuleArrangement{}, err
	}
	limit := s.LayoutLimit(ctx)
	a := ModuleArrangement{Page: id, Title: def.Title, Tabs: []LayoutTab{}, Panels: []ModulePanel{}, Setups: []ModuleSetup{}, Options: []ModuleSetup{},
		SetupLimit: limit, CanSave: len(ls) < limit}
	for _, t := range def.Tabs {
		a.Tabs = append(a.Tabs, LayoutTab{ID: t.ID, Title: t.Title})
	}
	for _, pl := range placed {
		col := ColumnMain
		if pl.Side {
			col = ColumnSide
		}
		a.Panels = append(a.Panels, ModulePanel{ID: pl.ID, Title: pl.Title, Tab: pl.Tab, Column: col, Side: pl.Side, Hidden: pl.Hidden, Order: pl.Order})
	}
	found := false
	for _, o := range opts {
		match := !found && sameArrangement(o.Widgets, cur)
		if match {
			found, a.Current = true, o.Name
		}
		a.Options = append(a.Options, ModuleSetup{ID: o.ID, Name: o.Name, Default: o.Default, Current: match})
	}
	for _, l := range ls {
		a.Setups = append(a.Setups, ModuleSetup{ID: l.ID, Name: l.Name, Default: l.Default, Current: found && l.Name == a.Current})
	}
	return a, nil
}

// ModulePanelOp is one Customize change on module's page: PanelHide, PanelShow, PanelUp,
// PanelDown, PanelSide or PanelMain. past names the visible neighbor up or down passes,
// as MovePanelPast takes it.
func (s *Service) ModulePanelOp(ctx context.Context, p domain.Principal, module, page, panel, op, past string) error {
	_, id, err := s.modulePage(p, module, page)
	if err != nil {
		return err
	}
	return s.MovePanelPast(ctx, p, id, panel, op, past)
}

// ModuleSaveSetup saves the viewer's current arrangement of module's page under name,
// and makes it their default when makeDefault is set.
func (s *Service) ModuleSaveSetup(ctx context.Context, p domain.Principal, module, page, name string, makeDefault bool) (Layout, error) {
	_, id, err := s.modulePage(p, module, page)
	if err != nil {
		return Layout{}, err
	}
	ws, err := s.WorkingOn(ctx, p, id)
	if err != nil {
		return Layout{}, err
	}
	l, err := s.SaveLayoutOn(ctx, p, id, name, ws)
	if err != nil || !makeDefault {
		return l, err
	}
	return s.SetDefaultLayoutOn(ctx, p, id, l.ID)
}

// ModuleApplySetup opens one of the viewer's saved setups of module's page, or the
// standard layout for RoleOptionID.
func (s *Service) ModuleApplySetup(ctx context.Context, p domain.Principal, module, page string, setup domain.ID) (Layout, error) {
	_, id, err := s.modulePage(p, module, page)
	if err != nil {
		return Layout{}, err
	}
	return s.ApplyLayoutOn(ctx, p, id, setup)
}

// ModuleDefaultSetup makes a saved setup the viewer's default for module's page and
// opens it, as the core screens' Make default does.
func (s *Service) ModuleDefaultSetup(ctx context.Context, p domain.Principal, module, page string, setup domain.ID) (Layout, error) {
	_, id, err := s.modulePage(p, module, page)
	if err != nil {
		return Layout{}, err
	}
	l, err := s.SetDefaultLayoutOn(ctx, p, id, setup)
	if err != nil {
		return Layout{}, err
	}
	if _, err := s.ApplyLayoutOn(ctx, p, id, l.ID); err != nil {
		return Layout{}, err
	}
	return l, nil
}

// ModuleDeleteSetup deletes one of the viewer's saved setups of module's page. A setup
// of another page is not_found.
func (s *Service) ModuleDeleteSetup(ctx context.Context, p domain.Principal, module, page string, setup domain.ID) error {
	_, id, err := s.modulePage(p, module, page)
	if err != nil {
		return err
	}
	l, err := s.Layout(ctx, p, setup)
	if err != nil {
		return err
	}
	if l.Page != id {
		return domain.NotFound("layout")
	}
	return s.DeleteLayout(ctx, p, setup)
}

// ModuleReset applies a Reset choice to module's page: setup, or with none the first
// choice (the viewer's default setup, else the standard layout).
func (s *Service) ModuleReset(ctx context.Context, p domain.Principal, module, page string, setup domain.ID) (Layout, error) {
	_, id, err := s.modulePage(p, module, page)
	if err != nil {
		return Layout{}, err
	}
	if strings.TrimSpace(string(setup)) == "" {
		opts, err := s.ResetOptionsOn(ctx, p, id)
		if err != nil {
			return Layout{}, err
		}
		setup = opts[0].ID
	}
	return s.ApplyLayoutOn(ctx, p, id, setup)
}
