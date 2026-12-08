package dashboard

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The admin pages' declarations match the page: each layout tab is an admin tab with
// the same label, every panel sits on a declared tab, ids are unique, and both pages
// are registered at start and marked admin-only.
func TestAdminPagePanelRegistry(t *testing.T) {
	labels := map[string]string{}
	for _, tab := range adminTabs {
		labels[tab.ID] = tab.Label
	}
	pg := pagelayout.AdminLayout()
	tabs := map[string]bool{}
	for _, tab := range pg.Tabs {
		if labels[tab.ID] != tab.Title {
			t.Errorf("layout tab %s %q, admin tab label %q", tab.ID, tab.Title, labels[tab.ID])
		}
		tabs[tab.ID] = true
	}
	for _, p := range []pagelayout.Page{pg, pagelayout.AdminUserLayout()} {
		if !p.Admin || !pagelayout.ValidPageID(p.ID) {
			t.Errorf("page %s: admin %v, valid id %v", p.ID, p.Admin, pagelayout.ValidPageID(p.ID))
		}
		seen := map[string]bool{}
		for _, panel := range p.Panels {
			if seen[panel.ID] || panel.Title == "" || panel.Side || panel.Hidden {
				t.Errorf("page %s panel %+v: duplicate, untitled or not in the one-column default", p.ID, panel)
			}
			seen[panel.ID] = true
			if p.ID == pagelayout.AdminPageID && !tabs[panel.Tab] {
				t.Errorf("panel %s on undeclared tab %q", panel.ID, panel.Tab)
			}
		}
	}
	for _, tab := range pg.Tabs {
		if len(pg.OfTab(tab.ID)) == 0 {
			t.Errorf("tab %s has no panels", tab.ID)
		}
	}
	svc, _, _ := newTestService(t, nil)
	registered := map[string]bool{}
	for _, p := range svc.Pages() {
		registered[p.ID] = p.Admin
	}
	if !registered[pagelayout.AdminPageID] || !registered[pagelayout.AdminUserPageID] {
		t.Fatalf("admin pages not registered at start: %v", registered)
	}
	for _, p := range svc.PagesFor(attyP) {
		if p.Admin {
			t.Fatalf("attorney is offered admin page %s", p.ID)
		}
	}
	if len(svc.PagesFor(adminP)) != len(svc.Pages()) {
		t.Fatal("admin is not offered every page")
	}
}

// An admin arranges an admin tab and keeps named setups of it; the default opens on
// load. Other staff can neither read nor change layouts of an admin page.
func TestAdminPageSetupsSaveApplyDefault(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	page := pagelayout.AdminLayout()
	users := pagelayout.Page{ID: page.ID, Title: page.Title, Tabs: page.Tabs, Admin: true, Panels: page.OfTab(pagelayout.AdminTabUsers)}
	order := func() string {
		t.Helper()
		placed, err := svc.Arrange(ctx, adminP, users)
		if err != nil {
			t.Fatal(err)
		}
		s := ""
		for _, p := range placed {
			if s != "" {
				s += " "
			}
			if p.Side {
				s += ">"
			}
			if p.Hidden {
				s += "-"
			}
			s += p.ID
		}
		return s
	}
	if got := order(); got != "user-seats users add-user" {
		t.Fatalf("default %q", got)
	}
	for _, step := range [][2]string{{pagelayout.AdminPanelUsers, PanelUp}, {pagelayout.AdminPanelUserSeats, PanelSide}} {
		if err := svc.MovePanel(ctx, adminP, page.ID, step[0], step[1]); err != nil {
			t.Fatal(step, err)
		}
	}
	cur, err := svc.WorkingOn(ctx, adminP, page.ID)
	if err != nil {
		t.Fatal(err)
	}
	review, err := svc.SaveLayoutOn(ctx, adminP, page.ID, "Review", cur)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.MovePanel(ctx, adminP, page.ID, pagelayout.AdminPanelAddUser, PanelHide); err != nil {
		t.Fatal(err)
	}
	if got := order(); got != "users -add-user >user-seats" {
		t.Fatalf("after changes %q", got)
	}
	if _, err := svc.ApplyLayoutOn(ctx, adminP, page.ID, review.ID); err != nil {
		t.Fatal(err)
	}
	if got := order(); got != "users add-user >user-seats" {
		t.Fatalf("after apply %q", got)
	}
	if _, err := svc.SetDefaultLayoutOn(ctx, adminP, page.ID, review.ID); err != nil {
		t.Fatal(err)
	}
	ls, err := svc.LayoutsOn(ctx, adminP, page.ID)
	if err != nil || len(ls) != 1 || !ls[0].Default || ls[0].Page != page.ID {
		t.Fatalf("setups %+v %v", ls, err)
	}
	// The home screen keeps its own layouts.
	if home, err := svc.LayoutsOn(ctx, adminP, HomePage); err != nil || len(home) != 0 {
		t.Fatalf("home layouts %+v %v", home, err)
	}
	for _, p := range []domain.Principal{attyP, staffP} {
		if _, err := svc.LayoutsOn(ctx, p, page.ID); code(err) != domain.CodeNotFound {
			t.Fatalf("%s lists admin setups: %v", p.UserID, err)
		}
		if err := svc.MovePanel(ctx, p, page.ID, pagelayout.AdminPanelUsers, PanelHide); code(err) != domain.CodeNotFound {
			t.Fatalf("%s arranged the admin page: %v", p.UserID, err)
		}
	}
}

// The storage admin page is admin-only: other staff are not offered it and can
// neither read nor keep layouts of it, and an admin can.
func TestFileStoragePageIsAdminOnly(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	page := pagelayout.FileStorageLayout()
	if err := svc.RegisterPage(page); err != nil {
		t.Fatal(err)
	}
	for _, p := range []domain.Principal{attyP, staffP} {
		for _, offered := range svc.PagesFor(p) {
			if offered.ID == page.ID {
				t.Fatalf("%s is offered the storage page", p.UserID)
			}
		}
		if _, err := svc.LayoutsOn(ctx, p, page.ID); code(err) != domain.CodeNotFound {
			t.Fatalf("%s lists storage setups: %v", p.UserID, err)
		}
		if err := svc.MovePanel(ctx, p, page.ID, pagelayout.PanelStorageMoves, PanelHide); code(err) != domain.CodeNotFound {
			t.Fatalf("%s arranged the storage page: %v", p.UserID, err)
		}
	}
	if err := svc.MovePanel(ctx, adminP, page.ID, pagelayout.PanelStorageMoves, PanelUp); err != nil {
		t.Fatalf("admin arranging the storage page: %v", err)
	}
}

// A user who saved setups of an admin page and then loses the admin role can no
// longer read, rename, overwrite or make default those setups by id; they can still
// delete them.
func TestAdminSetupsClosedAfterAdminRoleGoes(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	page := pagelayout.AdminLayout()
	cur, err := svc.WorkingOn(ctx, adminP, page.ID)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := svc.SaveLayoutOn(ctx, adminP, page.ID, "Review", cur)
	if err != nil {
		t.Fatal(err)
	}
	demoted := domain.Principal{UserID: adminP.UserID, Roles: []domain.Role{domain.RoleAttorney}, Source: adminP.Source}
	if _, err := svc.Layout(ctx, demoted, saved.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("read after demotion: %v", err)
	}
	name := "Mine now"
	if _, err := svc.UpdateLayout(ctx, demoted, saved.ID, &name, nil); code(err) != domain.CodeNotFound {
		t.Fatalf("rename after demotion: %v", err)
	}
	if _, err := svc.UpdateLayout(ctx, demoted, saved.ID, nil, &cur); code(err) != domain.CodeNotFound {
		t.Fatalf("overwrite after demotion: %v", err)
	}
	if _, err := svc.SetDefaultLayoutOn(ctx, demoted, "", saved.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("default after demotion: %v", err)
	}
	if _, err := svc.ApplyLayoutOn(ctx, demoted, "", saved.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("apply after demotion: %v", err)
	}
	if _, err := svc.Layout(ctx, adminP, saved.ID); err != nil {
		t.Fatalf("admin read: %v", err)
	}
	if err := svc.DeleteLayout(ctx, demoted, saved.ID); err != nil {
		t.Fatalf("delete after demotion: %v", err)
	}
}
