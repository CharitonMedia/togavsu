package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

func reviewPage(module string, extra ...pagelayout.Panel) pagelayout.Page {
	return pagelayout.Page{ID: pagelayout.ModulePageID(module, "review"), Title: "Review",
		Panels: append([]pagelayout.Panel{{ID: "intro", Title: "Intro"}, {ID: "list", Title: "List"}, {ID: "notes", Title: "Notes"},
			{ID: "help", Title: "Help", Side: true}}, extra...)}
}

// asModule is p seen through module's frame: the viewer, called by the module.
func asModule(p domain.Principal, module string) domain.Principal {
	p.Source, p.ModuleID = domain.SourceModule, module
	return p
}

func order(t *testing.T, a ModuleArrangement) string {
	t.Helper()
	var parts []string
	for _, p := range a.Panels {
		s := p.ID
		if p.Side {
			s = "|" + s
		}
		if p.Hidden {
			s = "-" + s
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func listed(svc *Service, p domain.Principal, id string) bool {
	for _, pg := range svc.PagesFor(p) {
		if pg.ID == id {
			return true
		}
	}
	return false
}

// A module's pages are listed while it is registered and gone when it is removed; a
// module can't register a page under another module's name.
func TestModulePagesRegisterAndRemove(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	id := pagelayout.ModulePageID("mod-a", "review")
	if err := svc.AddModulePages("mod-a", []pagelayout.Page{reviewPage("mod-a")}); err != nil {
		t.Fatal(err)
	}
	if !listed(svc, staffP, id) {
		t.Fatal("module page not listed")
	}
	if err := svc.AddModulePages("mod-b", []pagelayout.Page{reviewPage("mod-a")}); code(err) != domain.CodeValidation {
		t.Fatalf("a module registered another module's page: %v", err)
	}
	if err := svc.AddModulePages("mod-a", []pagelayout.Page{{ID: "matter"}}); code(err) != domain.CodeValidation {
		t.Fatalf("a module registered a core page id: %v", err)
	}
	// The agent API reads and writes it like any page.
	ws, err := svc.WorkingOn(ctx, staffP, id)
	if err != nil || len(ws) != 4 {
		t.Fatalf("working layout: %v %v", ws, err)
	}
	// An update with a new panel replaces the page.
	if err := svc.AddModulePages("mod-a", []pagelayout.Page{reviewPage("mod-a", pagelayout.Panel{ID: "extra", Title: "Extra"})}); err != nil {
		t.Fatal(err)
	}
	if ws, _ := svc.WorkingOn(ctx, staffP, id); len(ws) != 5 {
		t.Fatalf("updated page: %v", ws)
	}
	svc.RemoveModulePages("mod-a")
	if listed(svc, staffP, id) {
		t.Fatal("removed module page still listed")
	}
	if _, err := svc.WorkingOn(ctx, staffP, id); code(err) != domain.CodeNotFound {
		t.Fatalf("removed page still readable: %v", err)
	}
}

// A module reads and changes only its own pages, and only for a viewer; each viewer's
// arrangement is theirs alone, staff included.
func TestModuleLayoutCalls(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	for _, m := range []string{"mod-a", "mod-b"} {
		if err := svc.AddModulePages(m, []pagelayout.Page{reviewPage(m)}); err != nil {
			t.Fatal(err)
		}
	}
	staffA, attyA := asModule(staffP, "mod-a"), asModule(attyP, "mod-a")
	a, err := svc.ModuleArrange(ctx, staffA, "mod-a", "review")
	if err != nil || order(t, a) != "intro list notes |help" || a.Current != "Standard layout" || !a.CanSave {
		t.Fatalf("standard: %q %+v %v", order(t, a), a, err)
	}
	// Module b can't read or change module a's page, even for the same viewer.
	if _, err := svc.ModuleArrange(ctx, asModule(staffP, "mod-b"), "mod-a", "review"); code(err) != domain.CodeForbidden {
		t.Fatalf("module b read module a's page: %v", err)
	}
	if err := svc.ModulePanelOp(ctx, asModule(staffP, "mod-b"), "mod-a", "review", "intro", PanelHide, ""); code(err) != domain.CodeForbidden {
		t.Fatalf("module b changed module a's page: %v", err)
	}
	// A plain session and a module's own service call are refused.
	if _, err := svc.ModuleArrange(ctx, staffP, "mod-a", "review"); code(err) != domain.CodeForbidden {
		t.Fatalf("session call: %v", err)
	}
	if _, err := svc.ModuleArrange(ctx, domain.Principal{Source: domain.SourceModule, ModuleID: "mod-a"}, "mod-a", "review"); code(err) != domain.CodeValidation {
		t.Fatalf("no viewer: %v", err)
	}
	if _, err := svc.ModuleArrange(ctx, staffA, "mod-a", "missing"); code(err) != domain.CodeNotFound {
		t.Fatalf("undeclared page: %v", err)
	}

	// Staff hide intro and move notes up past list: theirs only.
	if err := svc.ModulePanelOp(ctx, staffA, "mod-a", "review", "intro", PanelHide, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.ModulePanelOp(ctx, staffA, "mod-a", "review", "notes", PanelUp, "list"); err != nil {
		t.Fatal(err)
	}
	if err := svc.ModulePanelOp(ctx, staffA, "mod-a", "review", "help", PanelMain, ""); err != nil {
		t.Fatal(err)
	}
	a, _ = svc.ModuleArrange(ctx, staffA, "mod-a", "review")
	if order(t, a) != "-intro notes list help" || a.Current != "" {
		t.Fatalf("staff after moves: %q current %q", order(t, a), a.Current)
	}
	if b, _ := svc.ModuleArrange(ctx, attyA, "mod-a", "review"); order(t, b) != "intro list notes |help" {
		t.Fatalf("the attorney sees staff's arrangement: %q", order(t, b))
	}
	if b, _ := svc.ModuleArrange(ctx, asModule(staffP, "mod-b"), "mod-b", "review"); order(t, b) != "intro list notes |help" {
		t.Fatalf("module b's page changed with module a's: %q", order(t, b))
	}
	// The same arrangement is what /api/v1/me/layout?page= reads.
	ws, _ := svc.WorkingOn(ctx, staffP, pagelayout.ModulePageID("mod-a", "review"))
	hidden := false
	for _, w := range ws {
		hidden = hidden || (w.WidgetID == "intro" && w.Hidden)
	}
	if !hidden {
		t.Fatalf("agent read misses the change: %+v", ws)
	}

	// Setups: save as default, reset to standard, apply, delete.
	if _, err := svc.ModuleSaveSetup(ctx, staffA, "mod-a", "review", "Mine", true); err != nil {
		t.Fatal(err)
	}
	a, _ = svc.ModuleArrange(ctx, staffA, "mod-a", "review")
	if a.Current != "Mine" || len(a.Setups) != 1 || !a.Setups[0].Default || !a.Setups[0].Current || a.Options[0].Name != "Mine" {
		t.Fatalf("after save: %+v", a)
	}
	mine := a.Setups[0].ID
	if _, err := svc.ModuleApplySetup(ctx, staffA, "mod-a", "review", RoleOptionID); err != nil {
		t.Fatal(err)
	}
	if a, _ = svc.ModuleArrange(ctx, staffA, "mod-a", "review"); order(t, a) != "intro list notes |help" || a.Current != "Standard layout" {
		t.Fatalf("standard applied: %q %q", order(t, a), a.Current)
	}
	if _, err := svc.ModuleReset(ctx, staffA, "mod-a", "review", ""); err != nil {
		t.Fatal(err)
	}
	if a, _ = svc.ModuleArrange(ctx, staffA, "mod-a", "review"); a.Current != "Mine" {
		t.Fatalf("reset opens the default setup: %q", a.Current)
	}
	if _, err := svc.ModuleDefaultSetup(ctx, staffA, "mod-a", "review", mine); err != nil {
		t.Fatal(err)
	}
	// Another viewer or module can't touch the setup.
	if err := svc.ModuleDeleteSetup(ctx, attyA, "mod-a", "review", mine); code(err) != domain.CodeNotFound {
		t.Fatalf("attorney deleted staff's setup: %v", err)
	}
	if err := svc.ModuleDeleteSetup(ctx, asModule(staffP, "mod-b"), "mod-b", "review", mine); code(err) != domain.CodeNotFound {
		t.Fatalf("module b deleted a setup of module a's page: %v", err)
	}
	if err := svc.ModuleDeleteSetup(ctx, staffA, "mod-a", "review", mine); err != nil {
		t.Fatal(err)
	}
	if a, _ = svc.ModuleArrange(ctx, staffA, "mod-a", "review"); len(a.Setups) != 0 {
		t.Fatalf("setup not deleted: %+v", a.Setups)
	}
}

// Reset with no setup opens the saved default, and the standard layout when none is saved.
func TestModuleResetUsesTheDefaultOrTheStandard(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.AddModulePages("mod-a", []pagelayout.Page{reviewPage("mod-a")}); err != nil {
		t.Fatal(err)
	}
	staffA := asModule(staffP, "mod-a")
	if err := svc.ModulePanelOp(ctx, staffA, "mod-a", "review", "intro", PanelHide, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ModuleSaveSetup(ctx, staffA, "mod-a", "review", "Other", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ModuleReset(ctx, staffA, "mod-a", "review", ""); err != nil {
		t.Fatal(err)
	}
	if a, _ := svc.ModuleArrange(ctx, staffA, "mod-a", "review"); a.Current != "Standard layout" || order(t, a) != "intro list notes |help" {
		t.Fatalf("reset without a default opened %q %q", a.Current, order(t, a))
	}
	if _, err := svc.ModuleSaveSetup(ctx, staffA, "mod-a", "review", "Mine", true); err != nil {
		t.Fatal(err)
	}
	if err := svc.ModulePanelOp(ctx, staffA, "mod-a", "review", "list", PanelHide, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ModuleReset(ctx, staffA, "mod-a", "review", ""); err != nil {
		t.Fatal(err)
	}
	if a, _ := svc.ModuleArrange(ctx, staffA, "mod-a", "review"); a.Current != "Mine" {
		t.Fatalf("reset opened %q, want the saved default", a.Current)
	}
}

// A module principal is held to its own pages at the shared layout methods, including
// a list and an id lookup. Staff keep the access they had.
func TestModulePrincipalUsesOnlyItsPages(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"mod-a", "mod-b"} {
		if err := svc.AddModulePages(m, []pagelayout.Page{reviewPage(m)}); err != nil {
			t.Fatal(err)
		}
	}
	pageA := pagelayout.ModulePageID("mod-a", "review")
	pageB := pagelayout.ModulePageID("mod-b", "review")
	own := asModule(staffP, "mod-a")
	other := asModule(staffP, "mod-b")
	ws, err := svc.WorkingOn(ctx, own, pageA)
	if err != nil || len(ws) == 0 {
		t.Fatalf("own working layout: %v %v", ws, err)
	}
	saved, err := svc.SaveLayoutOn(ctx, own, pageA, "Mine", ws)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyLayoutOn(ctx, own, "", saved.ID); err != nil {
		t.Fatalf("module applied its own setup by id: %v", err)
	}
	if _, err := svc.ApplyLayoutOn(ctx, other, "", saved.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("other module applied the setup: %v", err)
	}
	if _, err := svc.Layout(ctx, own, saved.ID); err != nil {
		t.Fatal(err)
	}
	if ls, err := svc.LayoutsOn(ctx, own, pageA); err != nil || len(ls) != 1 {
		t.Fatalf("own list: %v %v", ls, err)
	}
	if _, err := svc.UpdateLayout(ctx, own, saved.ID, nil, &ws); err != nil {
		t.Fatal(err)
	}
	adminOwn := asModule(adminP, "mod-a")
	if _, err := svc.SetRoleLayoutOn(ctx, adminOwn, "staff", pageA, ws); err != nil {
		t.Fatalf("own role layout: %v", err)
	}
	if _, err := svc.GetRoleLayoutOn(ctx, adminOwn, "staff", pageA); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		name, want string
		err        error
	}{
		{"working", domain.CodeForbidden, func() error { _, err := svc.WorkingOn(ctx, other, pageA); return err }()},
		{"list", domain.CodeForbidden, func() error { _, err := svc.LayoutsOn(ctx, other, pageA); return err }()},
		{"save", domain.CodeForbidden, func() error { _, err := svc.SaveLayoutOn(ctx, other, pageA, "Nope", ws); return err }()},
		{"read", domain.CodeNotFound, func() error { _, err := svc.Layout(ctx, other, saved.ID); return err }()},
		{"update", domain.CodeNotFound, func() error { _, err := svc.UpdateLayout(ctx, other, saved.ID, nil, &ws); return err }()},
		{"delete", domain.CodeNotFound, svc.DeleteLayout(ctx, other, saved.ID)},
		{"core", domain.CodeForbidden, func() error { _, err := svc.WorkingOn(ctx, own, "matter"); return err }()},
		{"home", domain.CodeForbidden, func() error { _, err := svc.LayoutsOn(ctx, own, HomePage); return err }()},
		{"other role", domain.CodeForbidden, func() error { _, err := svc.GetRoleLayoutOn(ctx, adminOwn, "staff", pageB); return err }()},
		{"core role", domain.CodeForbidden, func() error { _, err := svc.SetRoleLayoutOn(ctx, adminOwn, "staff", "matter", ws); return err }()},
	} {
		if code(call.err) != call.want {
			t.Fatalf("%s: got %v, want %s", call.name, call.err, call.want)
		}
	}
	if _, err := svc.WorkingOn(ctx, staffP, "matter"); err != nil {
		t.Fatalf("staff matter: %v", err)
	}
	if _, err := svc.WorkingOn(ctx, staffP, pageA); err != nil {
		t.Fatalf("staff module page: %v", err)
	}
	if err := svc.DeleteLayout(ctx, staffP, saved.ID); err != nil {
		t.Fatalf("staff delete: %v", err)
	}
}

// Applying a module page's setup drops a panel the page no longer declares and
// keeps the place of the panels that remain.
func TestApplyDropsRemovedModulePanel(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.AddModulePages("mod-a", []pagelayout.Page{reviewPage("mod-a")}); err != nil {
		t.Fatal(err)
	}
	page := pagelayout.ModulePageID("mod-a", "review")
	own := asModule(staffP, "mod-a")
	ws, err := svc.WorkingOn(ctx, own, page)
	if err != nil {
		t.Fatal(err)
	}
	for i := range ws {
		ws[i].X, ws[i].Y, ws[i].W, ws[i].H = 0, i, 8, 1
	}
	saved, err := svc.SaveLayoutOn(ctx, own, page, "Mine", ws)
	if err != nil {
		t.Fatal(err)
	}
	shorter := reviewPage("mod-a")
	shorter.Panels = shorter.Panels[:2]
	if err := svc.AddModulePages("mod-a", []pagelayout.Page{shorter}); err != nil {
		t.Fatal(err)
	}
	applied, err := svc.ApplyLayoutOn(ctx, own, page, saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied.Widgets) != 2 || applied.Widgets[0].WidgetID != "intro" || applied.Widgets[0].Y != 0 || applied.Widgets[1].WidgetID != "list" || applied.Widgets[1].Y != 1 {
		t.Fatalf("removed panel apply: %+v", applied.Widgets)
	}
}
