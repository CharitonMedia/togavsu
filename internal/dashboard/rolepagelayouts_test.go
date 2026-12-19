package dashboard

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// An admin sets the arrangement staff start from on a page other than home. Staff who
// have not arranged the page see it, Reset offers it as the standard layout, another
// role keeps the page's declared order, and home's role layouts are untouched.
func TestRoleStartingLayoutOnAPage(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	homeRole := []LayoutWidget{{WidgetID: "upcoming-deadlines", X: 0, Y: 0, W: 6, H: 4}}
	if _, err := svc.SetRoleLayout(ctx, adminP, "staff", homeRole); err != nil {
		t.Fatal(err)
	}
	// Nothing set for the page: the declared order.
	rl, err := svc.GetRoleLayoutOn(ctx, adminP, "staff", "matter")
	if err != nil || rl.Page != "matter" || !sameArrangement(rl.Widgets, pageDef{testPage()}.standard()) {
		t.Fatalf("unset role layout %+v %v", rl, err)
	}
	staffStart := []LayoutWidget{place("notes", false, false, 0), place("glance", false, false, 1),
		place("details", true, false, 0), place("activity", false, true, 2)}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, "staff", "matter", staffStart); err != nil {
		t.Fatal(err)
	}
	want := "notes glance -activity|details trust-balance markers"
	if got := shown(t, svc, staffP); got != want {
		t.Fatalf("staff start %q, want %q", got, want)
	}
	if got := shown(t, svc, attyP); got != standardMatter {
		t.Fatalf("attorney took the staff start: %q", got)
	}
	opts, err := svc.ResetOptionsOn(ctx, staffP, "matter")
	if err != nil || len(opts) != 1 || opts[0].Name != "Standard layout" || opts[0].ID != RoleOptionID {
		t.Fatalf("reset options %+v %v", opts, err)
	}
	// A staff user's own change starts from it and stays theirs; Reset brings it back.
	if err := svc.MovePanel(ctx, staffP, "matter", "activity", PanelShow); err != nil {
		t.Fatal(err)
	}
	if got := shown(t, svc, staffP); got != "notes glance activity|details trust-balance markers" {
		t.Fatalf("after a move %q", got)
	}
	if _, err := svc.ApplyLayoutOn(ctx, staffP, "matter", RoleOptionID); err != nil {
		t.Fatal(err)
	}
	if got := shown(t, svc, staffP); got != want {
		t.Fatalf("reset gave %q", got)
	}
	// Home's role layout is its own.
	if h, err := svc.GetRoleLayout(ctx, adminP, "staff"); err != nil || h.Page != HomePage || !sameArrangement(h.Widgets, homeRole) {
		t.Fatalf("home role layout %+v %v", h, err)
	}
	if w, err := svc.Working(ctx, staffP); err != nil || !sameArrangement(w, homeRole) {
		t.Fatalf("staff home %+v %v", w, err)
	}
	// Only an admin sets one, only with the page's panels, and an admin page only for admins.
	if _, err := svc.SetRoleLayoutOn(ctx, staffP, "staff", "matter", staffStart); code(err) != domain.CodeForbidden {
		t.Fatalf("staff set a role layout: %v", err)
	}
	if _, err := svc.GetRoleLayoutOn(ctx, staffP, "staff", "matter"); code(err) != domain.CodeForbidden {
		t.Fatalf("staff read a role layout: %v", err)
	}
	bad := []LayoutWidget{place("nope", false, false, 0)}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, "staff", "matter", bad); code(err) != domain.CodeValidation {
		t.Fatalf("unknown panel: %v", err)
	}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, "staff", "no-such-page", nil); code(err) != domain.CodeValidation {
		t.Fatalf("unknown page: %v", err)
	}
	adminPage := pagelayout.Page{ID: "admin-only", Title: "Admin only", Admin: true, Panels: []pagelayout.Panel{{ID: "a"}, {ID: "b"}}}
	if err := svc.RegisterPage(adminPage); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, "staff", "admin-only", nil); code(err) != domain.CodeValidation {
		t.Fatalf("staff start on an admin page: %v", err)
	}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, "admin", "admin-only", []LayoutWidget{place("b", false, false, 0), place("a", false, false, 1)}); err != nil {
		t.Fatal(err)
	}
}

// A role layout that names a panel the page no longer has is read without that
// panel, and the panels that remain keep their places. Saving that answer succeeds.
func TestRoleLayoutDropsARemovedPanel(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	page := pagelayout.Page{ID: "role-drop", Title: "Drop", Panels: []pagelayout.Panel{{ID: "keep"}, {ID: "gone"}}}
	if err := svc.RegisterPage(page); err != nil {
		t.Fatal(err)
	}
	stored := []LayoutWidget{place("keep", false, false, 0), place("gone", true, false, 3)}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, "staff", "role-drop", stored); err != nil {
		t.Fatal(err)
	}
	page.Panels = []pagelayout.Panel{{ID: "keep"}}
	if err := svc.RegisterPage(page); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetRoleLayoutOn(ctx, adminP, "staff", "role-drop")
	if err != nil || len(got.Widgets) != 1 || got.Widgets[0].WidgetID != "keep" || got.Widgets[0].Y != 0 || got.Widgets[0].X != 0 {
		t.Fatalf("role layout after removal %+v %v", got.Widgets, err)
	}
	if _, err := svc.SetRoleLayoutOn(ctx, adminP, "staff", "role-drop", got.Widgets); err != nil {
		t.Fatalf("round trip: %v", err)
	}
}
