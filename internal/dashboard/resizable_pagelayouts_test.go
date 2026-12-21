package dashboard

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

func TestResizablePageRoleDefaultsAndViewerIsolation(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	const pageID, boardID, notesID = "arranged-board", "board", "notes"
	page := pagelayout.Page{
		ID: pageID, Title: "Board",
		Roles:  []domain.Role{domain.RoleAdmin, domain.RoleStaff},
		Panels: []pagelayout.Panel{{ID: boardID, Title: "Board"}, {ID: notesID, Title: "Notes", Side: true}},
		ValidatePanel: func(id string, prefs pagelayout.PanelPreferences) error {
			for k, v := range prefs.Filters {
				if id != boardID || k != "status" || (v != "open" && v != "done") {
					return domain.Invalid("filters", "invalid board filter")
				}
			}
			return nil
		},
	}
	if err := svc.RegisterPage(page); err != nil {
		t.Fatal(err)
	}

	other := domain.Principal{UserID: "u-peer", Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	denied := domain.Principal{UserID: staffP.UserID, Roles: []domain.Role{domain.RoleAccountant}, Source: domain.SourceUI}
	moduleViewer := staffP
	moduleViewer.Source, moduleViewer.ModuleID = domain.SourceModule, "sample"
	systemAdmin := adminP
	systemAdmin.Source = domain.SourceSystem
	allowed := func(p domain.Principal) bool {
		return slices.ContainsFunc(svc.PagesFor(p), func(pg pagelayout.Page) bool { return pg.ID == pageID })
	}
	if !allowed(staffP) || !allowed(adminP) || allowed(denied) || allowed(moduleViewer) || allowed(systemAdmin) {
		t.Fatal("role-scoped page visibility")
	}
	roleLayout := []LayoutWidget{{WidgetID: boardID, W: 6, H: 3, Filters: map[string]string{"status": "open"}}}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, string(domain.RoleAccountant), pageID, roleLayout); code(err) != domain.CodeNotFound {
		t.Fatalf("unsupported role can set default: %v", err)
	}
	if _, err := svc.GetRoleLayoutOn(ctx, adminP, string(domain.RoleAccountant), pageID); code(err) != domain.CodeNotFound {
		t.Fatalf("unsupported role can get default: %v", err)
	}
	if _, err := svc.GetRoleLayoutOn(ctx, systemAdmin, string(domain.RoleStaff), pageID); code(err) != domain.CodeNotFound {
		t.Fatalf("job principal was offered a staff default: %v", err)
	}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, string(domain.RoleStaff), pageID, roleLayout); err != nil {
		t.Fatal(err)
	}
	board := func(p domain.Principal, width, height int, side bool, status string) {
		t.Helper()
		panels, err := svc.Arrange(ctx, p, page)
		if err != nil {
			t.Fatal(err)
		}
		for _, panel := range panels {
			if panel.ID == boardID {
				if panel.Width != width || panel.Height != height || panel.Side != side || panel.Filters["status"] != status {
					t.Fatalf("%v panel %+v; expected width=%d height=%d side=%t status=%s", p.UserID, panel, width, height, side, status)
				}
				return
			}
		}
		t.Fatal("missing board")
	}
	board(staffP, 6, 3, false, "open")
	board(other, 6, 3, false, "open")
	prefs := pagelayout.PanelPreferences{Width: 7, Height: 5, Filters: map[string]string{"status": "done"}}
	if err := svc.CustomizePanel(ctx, staffP, pageID, boardID, prefs); err != nil {
		t.Fatal(err)
	}
	prefs.Filters["status"] = "open"
	board(staffP, 7, 5, false, "done")
	board(other, 6, 3, false, "open")

	before, err := svc.WorkingOn(ctx, staffP, pageID)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := svc.SaveLayoutOn(ctx, staffP, pageID, "Larger done board", before)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.MovePanel(ctx, staffP, pageID, boardID, PanelSide); err != nil {
		t.Fatal(err)
	}
	board(staffP, 4, 5, true, "done")
	if _, err := svc.ApplyLayoutOn(ctx, other, pageID, saved.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("peer could apply another viewer's setup: %v", err)
	}
	if err := svc.DeleteLayout(ctx, denied, saved.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("revoked viewer could remove hidden setup: %v", err)
	}
	if err := svc.CustomizePanel(ctx, denied, pageID, boardID, prefs); code(err) != domain.CodeNotFound {
		t.Fatalf("revoked viewer could customize page: %v", err)
	}
	if _, err := svc.ApplyLayoutOn(ctx, staffP, pageID, saved.ID); err != nil {
		t.Fatalf("restore own setup: %v", err)
	}
	board(staffP, 7, 5, false, "done")
	board(other, 6, 3, false, "open")

	// A page presents fewer panels without replacing the registered full page.
	subset := page
	subset.Panels = page.Panels[1:]
	placed, err := svc.Arrange(ctx, staffP, subset)
	if err != nil || len(placed) != 1 || placed[0].ID != notesID {
		t.Fatalf("visible subset: %+v, %v", placed, err)
	}
	board(staffP, 7, 5, false, "done")
	options, err := svc.ResetOptionsOn(ctx, staffP, pageID)
	if err != nil || len(options) != 2 || options[1].ID != RoleOptionID ||
		options[1].Page != pageID || options[1].Name != "Role default (Staff)" {
		t.Fatalf("role default is not offered on the correct page: %+v, %v", options, err)
	}
	if _, err := svc.ApplyLayoutOn(ctx, staffP, pageID, RoleOptionID); err != nil {
		t.Fatalf("reset to role default: %v", err)
	}
	board(staffP, 6, 3, false, "open")
	board(other, 6, 3, false, "open")
}

func TestResizablePageValidatesEverySavedPreference(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	const pageID = "validated-board"
	page := pagelayout.Page{
		ID: pageID, Title: "Board",
		Panels: []pagelayout.Panel{{ID: "board"}},
		ValidatePanel: func(_ string, p pagelayout.PanelPreferences) error {
			for k, v := range p.Filters {
				if k != "lane" || v != "triage" {
					return domain.Invalid("filters", "unexpected filter")
				}
			}
			return nil
		},
	}
	if err := svc.RegisterPage(page); err != nil {
		t.Fatal(err)
	}
	valid := LayoutWidget{WidgetID: "board", W: 6, H: 4, Filters: map[string]string{"lane": "triage"}}
	for _, bad := range []LayoutWidget{
		{WidgetID: "board", W: GridColumns, H: valid.H},
		{WidgetID: "board", X: sideX, W: mainW, H: valid.H},
		{WidgetID: "board", X: fixed.MinWidgetSize, W: valid.W, H: valid.H},
		{WidgetID: "board", W: valid.W, H: fixed.MaxWidgetHeight + 1},
		{WidgetID: "board", W: valid.W, H: valid.H, Filters: map[string]string{"lane": "unknown"}},
	} {
		if _, err := svc.PutWorkingOn(ctx, staffP, pageID, []LayoutWidget{bad}); code(err) != domain.CodeValidation {
			t.Fatalf("invalid working panel accepted: %+v %v", bad, err)
		}
		if _, err := svc.SaveLayoutOn(ctx, staffP, pageID, "bad", []LayoutWidget{bad}); code(err) != domain.CodeValidation {
			t.Fatalf("invalid preset accepted: %+v %v", bad, err)
		}
		if _, err := svc.SetRoleLayoutOn(ctx, adminP, string(domain.RoleStaff), pageID, []LayoutWidget{bad}); code(err) != domain.CodeValidation {
			t.Fatalf("invalid role default accepted: %+v %v", bad, err)
		}
	}
	stored, err := svc.PutWorkingOn(ctx, staffP, pageID, []LayoutWidget{valid})
	if err != nil || len(stored) != 1 || !maps.Equal(stored[0].Filters, valid.Filters) {
		t.Fatalf("valid panel %+v: %v", stored, err)
	}
}

func TestSameArrangementDistinguishesFilterOnlyChanges(t *testing.T) {
	a := []LayoutWidget{{WidgetID: "board", W: 8, H: 4, Filters: map[string]string{"state": "open", "lane": "triage"}}, {WidgetID: "notes", W: 4, H: 1}}
	b := cloneWidgets(a)
	slices.Reverse(b)
	b[0].Filters = map[string]string{}
	if !sameArrangement(a, b) {
		t.Fatal("order and nil/empty filter map are not semantic differences")
	}
	b[1].Filters["state"] = "done"
	if sameArrangement(a, b) {
		t.Fatal("filter-only change must make the setup no longer current")
	}
}
