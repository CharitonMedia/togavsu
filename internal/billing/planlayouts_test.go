package billing

import (
	"html/template"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The payment screens' panel registry: valid page ids distinct from every other billing
// screen's, distinct panels, and a standard setup in the main column with nothing hidden.
func TestPayLayoutRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range screenDecls {
		seen[s.Page.ID] = true
	}
	want := []string{LayoutPlanNew, LayoutPlan, LayoutPlanEdit, LayoutPlanPhone, LayoutPlanTake, LayoutAutopayList, LayoutAutopay, LayoutTakePayment}
	pages := PayLayouts()
	if len(pages) != len(want) {
		t.Fatalf("%d payment screens", len(pages))
	}
	for i, pg := range pages {
		if pg.ID != want[i] || !pagelayout.ValidPageID(pg.ID) || !strings.HasPrefix(pg.ID, "billing-") || seen[pg.ID] {
			t.Fatalf("page id %q", pg.ID)
		}
		seen[pg.ID] = true
		if pg.Title == "" || len(pg.Panels) < 2 {
			t.Fatalf("page %s has no title or too few panels", pg.ID)
		}
		panels := map[string]bool{}
		for _, p := range pg.Panels {
			if panels[p.ID] || p.Title == "" || p.Side || p.Hidden || p.Tab != "" || pagelayout.IsModulePanel(p.ID) {
				t.Fatalf("page %s panel %+v", pg.ID, p)
			}
			panels[p.ID] = true
		}
	}
	// PayLayouts hands out a copy.
	pages[0].ID = "changed"
	if PayLayouts()[0].ID != LayoutPlanNew {
		t.Fatal("PayLayouts shares its slice")
	}
	if _, err := ArrangePay(httptest.NewRequest("GET", "/x", nil), domain.Principal{}, nil, "billing-nope", "", nil); err == nil {
		t.Fatal("an unknown screen arranged")
	}
}

// Without a layout store a payment screen draws its panels in the declared order, a
// panel the screen has nothing for left out, with no setup controls; the layout forms
// return to the page without its Customize flag.
func TestDrawPayStandardArrangement(t *testing.T) {
	r := httptest.NewRequest("GET", "/billing/plans/p-1/take?occurrence_id=o-1&edit=1", nil)
	staff := domain.Principal{UserID: "u-1", Roles: []domain.Role{domain.RoleStaff}}
	bodies := map[string]template.HTML{"plan": "<dl>plan</dl>", "payment": "<form id=\"plan-form\"></form>"}
	lay, err := ArrangePay(r, staff, nil, LayoutPlanTake, "", func(id string) bool { return bodies[id] != "" })
	if err != nil {
		t.Fatal(err)
	}
	if lay.Back != "/billing/plans/p-1/take?occurrence_id=o-1" || lay.Tools != "" || lay.Editing {
		t.Fatalf("arrangement %+v", lay)
	}
	out, err := DrawPay(PayScreen{Layout: lay, CSRF: "tok", Bodies: bodies})
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	plan, pay := strings.Index(got, `data-panel="plan"`), strings.Index(got, `data-panel="payment"`)
	if plan < 0 || pay < plan || strings.Contains(got, `data-panel="authorization"`) || !strings.Contains(got, `<form id="plan-form"></form>`) ||
		!strings.Contains(got, "matter-grid billing-grid one") || strings.Contains(got, "panel-ops") || strings.Contains(got, "hidden-panels") {
		t.Fatalf("drawn %s", got)
	}
	// In Customize each panel has its buttons, and a hidden panel is offered to show.
	lay.Editing, lay.Base = true, "/pages/"+LayoutPlanTake
	lay.Panels[0].Hidden = true
	out, err = DrawPay(PayScreen{Layout: lay, CSRF: "tok", Bodies: bodies})
	if err != nil {
		t.Fatal(err)
	}
	got = string(out)
	for _, want := range []string{`id="customize-hint"`, `action="/pages/billing-plan-take/panels/payment/hide"`, `action="/pages/billing-plan-take/panels/plan/show"`,
		`name="back" value="/billing/plans/p-1/take?occurrence_id=o-1"`, `name="csrf" value="tok"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("Customize lacks %q in %s", want, got)
		}
	}
}
