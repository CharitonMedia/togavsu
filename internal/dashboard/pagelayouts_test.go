package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// testPage is a page shaped like the matter page: two tabs, main and side panels.
func testPage() pagelayout.Page {
	return pagelayout.Page{ID: "matter", Title: "Matter",
		Tabs: []pagelayout.Tab{{ID: "overview", Title: "Overview"}, {ID: "notes", Title: "Notes"}},
		Panels: []pagelayout.Panel{
			{ID: "glance", Title: "At a glance", Tab: "overview"},
			{ID: "details", Title: "Details", Tab: "overview"},
			{ID: "activity", Title: "Recent activity", Tab: "overview"},
			{ID: "trust-balance", Title: "Trust balance", Tab: "overview", Side: true},
			{ID: "markers", Title: "Markers", Tab: "overview", Side: true},
			{ID: "notes", Title: "Notes", Tab: "notes"},
		}}
}

// shown is the arrangement as "id" for shown panels in order, "-id" for hidden ones
// and "|" between the main and side columns.
func shown(t *testing.T, svc *Service, p domain.Principal) string {
	t.Helper()
	placed, err := svc.Arrange(context.Background(), p, testPage())
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	side := false
	for _, pl := range placed {
		if pl.Side && !side {
			b.WriteString("|")
			side = true
		} else if b.Len() > 0 {
			b.WriteString(" ")
		}
		if pl.Hidden {
			b.WriteString("-")
		}
		b.WriteString(pl.ID)
	}
	return b.String()
}

const standardMatter = "glance details activity notes|trust-balance markers"

// Each user's arrangement of a page is their own: it is kept across loads, another
// user never sees it, and Reset brings back the page's standard arrangement.
func TestPageLayoutPerUserSaveLoadReset(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	if got := shown(t, svc, attyP); got != standardMatter {
		t.Fatalf("standard arrangement %q", got)
	}
	for _, step := range [][2]string{{"markers", PanelHide}, {"activity", PanelUp}, {"trust-balance", PanelMain}} {
		if err := svc.MovePanel(ctx, attyP, "matter", step[0], step[1]); err != nil {
			t.Fatal(step, err)
		}
	}
	// A reload reads the stored arrangement: the hidden panel stays hidden.
	want := "glance activity details notes trust-balance|-markers"
	if got := shown(t, svc, attyP); got != want {
		t.Fatalf("after changes %q, want %q", got, want)
	}
	if got := shown(t, svc, staffP); got != standardMatter {
		t.Fatalf("staff sees the attorney's arrangement: %q", got)
	}
	if _, err := svc.SaveLayoutOn(ctx, attyP, "matter", "Mine", nil); err != nil {
		t.Fatal(err)
	}
	if ls, err := svc.LayoutsOn(ctx, staffP, "matter"); err != nil || len(ls) != 0 {
		t.Fatalf("staff sees the attorney's setups: %v %v", ls, err)
	}
	if _, err := svc.ApplyLayoutOn(ctx, attyP, "matter", RoleOptionID); err != nil {
		t.Fatal(err)
	}
	if got := shown(t, svc, attyP); got != standardMatter {
		t.Fatalf("reset gave %q", got)
	}
	// Moving the first panel up, or the last down, changes nothing.
	if err := svc.MovePanel(ctx, attyP, "matter", "glance", PanelUp); err != nil {
		t.Fatal(err)
	}
	if got := shown(t, svc, attyP); got != standardMatter {
		t.Fatalf("moving the top panel up gave %q", got)
	}
	for _, bad := range []struct{ panel, op string }{{"nope", PanelHide}, {"glance", "sideways"}} {
		if err := svc.MovePanel(ctx, attyP, "matter", bad.panel, bad.op); code(err) != domain.CodeValidation {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if err := svc.MovePanel(ctx, clntP, "matter", "glance", PanelHide); code(err) != domain.CodeNotFound && code(err) != domain.CodeForbidden {
		t.Fatalf("a client changed a staff page: %v", err)
	}
	if err := svc.MovePanel(ctx, attyP, HomePage, "glance", PanelHide); code(err) != domain.CodeValidation {
		t.Fatalf("home took a panel change: %v", err)
	}
}

// The firm owner's ask: save page setups on each page. Two named setups of the matter
// page, opened in turn, renamed and deleted, and the default one opens on load.
func TestPageSetupsSwitchRenameDeleteAndDefault(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	if err := svc.MovePanel(ctx, attyP, "matter", "activity", PanelHide); err != nil {
		t.Fatal(err)
	}
	current := func() []LayoutWidget {
		ws, err := svc.WorkingOn(ctx, attyP, "matter")
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	hearing, err := svc.SaveLayoutOn(ctx, attyP, "matter", "Hearing prep", current())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyLayoutOn(ctx, attyP, "matter", RoleOptionID); err != nil {
		t.Fatal(err)
	}
	if err := svc.MovePanel(ctx, attyP, "matter", "markers", PanelMain); err != nil {
		t.Fatal(err)
	}
	billing, err := svc.SaveLayoutOn(ctx, attyP, "matter", "Billing review", current())
	if err != nil {
		t.Fatal(err)
	}
	hearingView := "glance details -activity notes|trust-balance markers"
	billingView := "glance details activity notes markers|trust-balance"
	if _, err := svc.ApplyLayoutOn(ctx, attyP, "matter", hearing.ID); err != nil {
		t.Fatal(err)
	}
	if got := shown(t, svc, attyP); got != hearingView {
		t.Fatalf("Hearing prep opened as %q", got)
	}
	if _, err := svc.ApplyLayoutOn(ctx, attyP, "matter", billing.ID); err != nil {
		t.Fatal(err)
	}
	if got := shown(t, svc, attyP); got != billingView {
		t.Fatalf("Billing review opened as %q", got)
	}
	name := "Court day"
	if l, err := svc.UpdateLayout(ctx, attyP, hearing.ID, &name, nil); err != nil || l.Name != name || l.Page != "matter" {
		t.Fatalf("rename: %+v %v", l, err)
	}
	if _, err := svc.UpdateLayout(ctx, staffP, hearing.ID, &name, nil); code(err) != domain.CodeNotFound {
		t.Fatalf("staff renamed the attorney's setup: %v", err)
	}
	if _, err := svc.SetDefaultLayout(ctx, attyP, hearing.ID); err != nil {
		t.Fatal(err)
	}
	opts, err := svc.ResetOptionsOn(ctx, attyP, "matter")
	if err != nil || len(opts) != 3 || opts[0].Name != "Court day" || !opts[0].Default || opts[2].ID != RoleOptionID || opts[2].Name != "Standard layout" {
		t.Fatalf("setup choices %+v %v", opts, err)
	}
	// The default setup opens when the page has no arrangement of its own in use: a
	// user's first visit after saving setups through the API, here.
	memStore := svc.d.Store.(*Memory)
	memStore.mu.Lock()
	delete(memStore.working, workKey{user: attyP.UserID, page: "matter"})
	memStore.mu.Unlock()
	if got := shown(t, svc, attyP); got != hearingView {
		t.Fatalf("the default setup did not open on load: %q", got)
	}
	if err := svc.DeleteLayout(ctx, attyP, billing.ID); err != nil {
		t.Fatal(err)
	}
	ls, err := svc.LayoutsOn(ctx, attyP, "matter")
	if err != nil || len(ls) != 1 || ls[0].Name != "Court day" {
		t.Fatalf("after delete %+v %v", ls, err)
	}
	// Each page keeps its own setups, and its own cap of saved layouts.
	if home, err := svc.Layouts(ctx, attyP); err != nil || len(home) != 0 {
		t.Fatalf("home lists the matter page's setups: %+v %v", home, err)
	}
}

// Home keeps its grid, its own saved layouts and its role default; a page setup never
// reaches it, and a home default does not replace the working layout on load.
func TestHomeLayoutsUnchangedByPageSetups(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	roleWs := []LayoutWidget{{WidgetID: "upcoming-deadlines", X: 0, Y: 0, W: 6, H: 4}}
	if _, err := svc.SetRoleLayout(ctx, adminP, "attorney", roleWs); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveLayoutOn(ctx, attyP, "matter", "Matter one", nil); err != nil {
		t.Fatal(err)
	}
	homeWs := []LayoutWidget{{WidgetID: "my-time", X: 0, Y: 0, W: 4, H: 3}}
	saved, err := svc.SaveLayout(ctx, attyP, "Home one", homeWs)
	if err != nil || saved.Page != HomePage || saved.Slot != 0 {
		t.Fatalf("home slot %+v %v", saved, err)
	}
	if _, err := svc.SetDefaultLayout(ctx, attyP, saved.ID); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Working(ctx, attyP)
	if err != nil || len(got) != 1 || got[0].WidgetID != "upcoming-deadlines" {
		t.Fatalf("home working layout changed: %+v %v", got, err)
	}
	opts, err := svc.ResetOptions(ctx, attyP)
	if err != nil || len(opts) != 2 || opts[0].Name != "Home one" || opts[1].ID != RoleOptionID {
		t.Fatalf("home reset options %+v %v", opts, err)
	}
	if err := svc.RegisterPage(pagelayout.Page{ID: HomePage}); code(err) != domain.CodeValidation {
		t.Fatalf("a page took home's id: %v", err)
	}
	if _, err := svc.SaveLayoutOn(ctx, attyP, "matter", "Bad", []LayoutWidget{{WidgetID: "my-time", X: 0, Y: 0, W: 8, H: 1}}); code(err) != domain.CodeValidation {
		t.Fatalf("a home widget saved on the matter page: %v", err)
	}
	if _, err := svc.SaveLayoutOn(ctx, attyP, "matter", "Modules", []LayoutWidget{{WidgetID: pagelayout.ModulePanelID("matter-clock", "items"), X: 0, Y: 0, W: 8, H: 1}}); err != nil {
		t.Fatalf("a module panel was refused: %v", err)
	}
	if err := svc.RegisterPage(pagelayout.Page{ID: "notes", Title: "Notes", Panels: []pagelayout.Panel{{ID: "list", Title: "List"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveLayoutOn(ctx, attyP, "notes", "Extra", []LayoutWidget{{WidgetID: pagelayout.ModulePanelID("matter-clock", "items"), X: 0, Y: 0, W: 8, H: 1}}); code(err) != domain.CodeValidation {
		t.Fatalf("a page without module panels accepted one: %v", err)
	}
	if err := svc.MovePanelPast(ctx, attyP, "notes", pagelayout.ModulePanelID("matter-clock", "items"), PanelHide, ""); code(err) != domain.CodeValidation {
		t.Fatalf("moving an undeclared module panel: %v", err)
	}
}

// The cap of saved layouts counts each page on its own: a user can save the full cap on
// home and the full cap on the matter page.
func TestLayoutCapCountsEachPage(t *testing.T) {
	ctx := context.Background()
	svc, reg, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(ctx, "home.max_saved_layouts", "2", adminP); err != nil {
		t.Fatal(err)
	}
	home := []LayoutWidget{{WidgetID: "my-time", X: 0, Y: 0, W: 4, H: 3}}
	matter, err := svc.WorkingOn(ctx, attyP, "matter")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		if _, err := svc.SaveLayout(ctx, attyP, n, home); err != nil {
			t.Fatalf("home %s: %v", n, err)
		}
		if _, err := svc.SaveLayoutOn(ctx, attyP, "matter", n, matter); err != nil {
			t.Fatalf("matter %s: %v", n, err)
		}
	}
	if _, err := svc.SaveLayout(ctx, attyP, "c", home); code(err) != CodeLayoutLimit {
		t.Fatalf("home past the cap: %v", err)
	}
	_, err = svc.SaveLayoutOn(ctx, attyP, "matter", "c", matter)
	if code(err) != CodeLayoutLimit {
		t.Fatalf("matter past the cap: %v", err)
	}
	// The message names the per-page cap.
	if !strings.Contains(err.Error(), "up to 2 layouts on each page") {
		t.Fatalf("limit message: %v", err)
	}
}

// Set default with a page checks the layout is of that page.
func TestSetDefaultLayoutOnChecksThePage(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	ws, err := svc.WorkingOn(ctx, attyP, "matter")
	if err != nil {
		t.Fatal(err)
	}
	l, err := svc.SaveLayoutOn(ctx, attyP, "matter", "Court day", ws)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetDefaultLayoutOn(ctx, attyP, HomePage, l.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("home default took a matter setup: %v", err)
	}
	if got, err := svc.SetDefaultLayoutOn(ctx, attyP, "matter", l.ID); err != nil || !got.Default {
		t.Fatalf("matter default: %+v %v", got, err)
	}
}

// Home shows a widget or leaves it out; it refuses a hidden widget rather than storing it.
func TestHomeLayoutRefusesHiddenWidgets(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	hidden := []LayoutWidget{{WidgetID: "my-time", X: 0, Y: 0, W: 4, H: 3, Hidden: true}}
	if _, err := svc.SaveLayout(ctx, attyP, "Hidden time", hidden); code(err) != domain.CodeValidation {
		t.Fatalf("home saved a hidden widget: %v", err)
	}
	if _, err := svc.PutWorking(ctx, attyP, hidden); code(err) != domain.CodeValidation {
		t.Fatalf("home working layout took a hidden widget: %v", err)
	}
	if _, err := svc.SetRoleLayout(ctx, adminP, "attorney", hidden); code(err) != domain.CodeValidation {
		t.Fatalf("role layout took a hidden widget: %v", err)
	}
}

// Apply with page= keeps to that page: a matter setup applied as home is not_found and
// leaves both working layouts alone. Without page= the setup applies to its own page.
func TestApplyLayoutOnChecksThePage(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	ws, err := svc.WorkingOn(ctx, attyP, "matter")
	if err != nil {
		t.Fatal(err)
	}
	l, err := svc.SaveLayoutOn(ctx, attyP, "matter", "Court day", ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.MovePanel(ctx, attyP, "matter", "details", PanelHide); err != nil {
		t.Fatal(err)
	}
	before := shown(t, svc, attyP)
	if _, err := svc.ApplyLayoutOn(ctx, attyP, HomePage, l.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("home apply took a matter setup: %v", err)
	}
	if got := shown(t, svc, attyP); got != before {
		t.Fatalf("home apply changed the matter page: %q, was %q", got, before)
	}
	if _, err := svc.ApplyLayoutOn(ctx, attyP, "matter", l.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.MovePanel(ctx, attyP, "matter", "details", PanelHide); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.ApplyLayoutOn(ctx, attyP, "", l.ID); err != nil || got.Page != "matter" {
		t.Fatalf("apply by id alone: %+v %v", got, err)
	}
	if got := shown(t, svc, attyP); got == before {
		t.Fatalf("apply by id alone left Details hidden: %q", got)
	}
}

// Move up and down pass over hidden panels, and over panels this viewer is not shown
// when the page names the shown neighbor, so a move always shows.
func TestMovePanelSkipsHiddenAndUnseenNeighbors(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(testPage()); err != nil {
		t.Fatal(err)
	}
	if err := svc.MovePanel(ctx, attyP, "matter", "details", PanelHide); err != nil {
		t.Fatal(err)
	}
	if err := svc.MovePanel(ctx, attyP, "matter", "activity", PanelUp); err != nil {
		t.Fatal(err)
	}
	if got, want := shown(t, svc, attyP), "activity -details glance notes|trust-balance markers"; got != want {
		t.Fatalf("past a hidden panel %q, want %q", got, want)
	}
	// When the viewer is not shown Details (one they may not read), the page names
	// glance as the shown neighbor, and the move passes Details.
	if err := svc.MovePanelPast(ctx, staffP, "matter", "activity", PanelUp, "glance"); err != nil {
		t.Fatal(err)
	}
	if got, want := shown(t, svc, staffP), "activity details glance notes|trust-balance markers"; got != want {
		t.Fatalf("past an unseen panel %q, want %q", got, want)
	}
}
