package billing

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Expense markup is the firm's option (decision 2026-12-08): off by default, a firm default
// percent and an optional percent per expense type while it is on, and a stored markup that
// an expense keeps when markup is later turned off.

func (f *fx) newExpense(matter, typ domain.ID, amount domain.Cents, markup *int) (Expense, error) {
	date, desc := "2026-06-02", "Courier"
	return f.svc.CreateExpense(f.ctx, f.staff, ExpenseInput{MatterID: &matter, IncurredOn: &date, Description: &desc,
		AmountCents: &amount, ExpenseTypeID: &typ, MarkupPercent: markup})
}

func percent(n int) *int { return &n }

func TestExpenseMarkupOffByDefault(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Markup off", "hourly", 0, 0)
	// A firm default percent does nothing while markup is off.
	defer overrideSettings(f.svc, settingOverride{"billing.expense_markup_percent": "10"})()
	e, err := f.newExpense(m.ID, f.expType, 20_00, nil)
	if err != nil || e.MarkupPercent != 0 {
		t.Fatalf("new expense with markup off: %+v %v", e, err)
	}
	if e, err = f.newExpense(m.ID, f.expType, 20_00, percent(0)); err != nil || e.MarkupPercent != 0 {
		t.Fatalf("markup 0 must be accepted: %+v %v", e, err)
	}
	_, err = f.newExpense(m.ID, f.expType, 20_00, percent(15))
	wantCode(t, err, domain.CodeValidation)
	if !strings.Contains(err.Error(), "turned off in the firm's billing settings") {
		t.Fatalf("refusal must say markup is off: %v", err)
	}
	wantCode(t, mustErr(f.svc.UpdateExpense(f.ctx, f.staff, e.ID, ExpenseInput{MarkupPercent: percent(5)})), domain.CodeValidation)

	a := newAPI(t, f)
	body := map[string]any{"matter_id": m.ID, "incurred_on": "2026-06-02", "description": "Courier", "amount_cents": 20_00,
		"expense_type_id": f.expType, "markup_percent": 10}
	code, raw, _ := a.do(f.staff, "POST", "/api/v1/expenses", body)
	if code == http.StatusCreated || !strings.Contains(string(raw), "turned off in the firm's billing settings") {
		t.Fatalf("API create with markup off: %d %s", code, raw)
	}
	body["markup_percent"] = 0
	if code, raw, _ = a.do(f.staff, "POST", "/api/v1/expenses", body); code != http.StatusCreated {
		t.Fatalf("API create with markup 0: %d %s", code, raw)
	}
	code, raw, _ = a.do(f.staff, "PATCH", "/api/v1/expenses/"+string(e.ID), map[string]any{"markup_percent": 5})
	if code == http.StatusOK || !strings.Contains(string(raw), "turned off") {
		t.Fatalf("API update with markup off: %d %s", code, raw)
	}

	// The expense screens hide the markup field and column while markup is off.
	_, page := a.page(f.staff, "/billing/expenses")
	if strings.Contains(page, `markup_percent`) || strings.Contains(page, ">Markup<") || strings.Contains(page, "Markup by expense type") {
		t.Fatal("expenses page shows markup while markup is off")
	}
	_, page = a.page(f.staff, "/billing/expenses/"+string(e.ID))
	if strings.Contains(page, `markup_percent`) || strings.Contains(page, "% markup") {
		t.Fatal("expense page shows markup while markup is off")
	}
}

func TestExpenseMarkupTypePercentBeatsFirmDefault(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Markup on", "hourly", 0, 0)
	defer overrideSettings(f.svc, settingOverride{"billing.expense_markup_enabled": "true", "billing.expense_markup_percent": "10"})()
	a := newAPI(t, f)

	// An admin gives one type its own percent through the API.
	name := "Copies"
	copies, err := f.svc.CreateType(f.ctx, f.admin, true, TypeInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	code, raw, _ := a.do(f.admin, "PATCH", "/api/v1/expense-types/"+string(copies.ID), map[string]any{"markup_percent": 25})
	var view map[string]any
	if code != http.StatusOK || json.Unmarshal(raw, &view) != nil || view["markup_percent"] != float64(25) {
		t.Fatalf("set type markup: %d %s", code, raw)
	}
	code, raw, _ = a.do(f.staff, "PATCH", "/api/v1/expense-types/"+string(copies.ID), map[string]any{"markup_percent": 30})
	if code != http.StatusForbidden {
		t.Fatalf("staff must not set a type's markup: %d %s", code, raw)
	}
	code, raw, _ = a.do(f.admin, "PATCH", "/api/v1/activity-types/"+string(f.activity), map[string]any{"markup_percent": 5})
	if code != http.StatusBadRequest && code != http.StatusUnprocessableEntity {
		t.Fatalf("an activity type takes no markup: %d %s", code, raw)
	}

	withType, err := f.newExpense(m.ID, copies.ID, 10_00, nil)
	if err != nil || withType.MarkupPercent != 25 {
		t.Fatalf("type percent must beat the firm default: %+v %v", withType, err)
	}
	firm, err := f.newExpense(m.ID, f.expType, 10_00, nil)
	if err != nil || firm.MarkupPercent != 10 {
		t.Fatalf("a type without its own percent uses the firm default: %+v %v", firm, err)
	}
	asked, err := f.newExpense(m.ID, copies.ID, 10_00, percent(5))
	if err != nil || asked.MarkupPercent != 5 {
		t.Fatalf("a percent on the expense itself wins: %+v %v", asked, err)
	}

	// null clears the type's percent, so it falls back to the firm default.
	code, raw, _ = a.do(f.admin, "PATCH", "/api/v1/expense-types/"+string(copies.ID), map[string]any{"markup_percent": nil})
	if code != http.StatusOK || !strings.Contains(string(raw), `"markup_percent":null`) {
		t.Fatalf("clear type markup: %d %s", code, raw)
	}
	if e, err := f.newExpense(m.ID, copies.ID, 10_00, nil); err != nil || e.MarkupPercent != 10 {
		t.Fatalf("cleared type uses the firm default: %+v %v", e, err)
	}

	// The expenses screen: an admin sets a type's percent; a blank box clears it.
	_, page := a.page(f.admin, "/billing/expenses")
	if !strings.Contains(page, "Markup by expense type") || !strings.Contains(page, `name="markup_percent"`) {
		t.Fatal("expenses page must offer markup while it is on")
	}
	if _, page = a.page(f.staff, "/billing/expenses"); strings.Contains(page, "Markup by expense type") {
		t.Fatal("only an admin sets type markups")
	}
	code, loc := a.form(f.admin, "/billing/expense-types/markup", url.Values{"markup." + string(copies.ID): {"40"}, "markup." + string(f.expType): {""}}, true)
	if code != http.StatusSeeOther || errOf(loc) != "" {
		t.Fatalf("type markup form: %d %s", code, loc)
	}
	if got, _ := f.svc.namedType(f.ctx, true, copies.ID); got.MarkupPercent == nil || *got.MarkupPercent != 40 {
		t.Fatalf("type markup not saved: %+v", got)
	}
	if got, _ := f.svc.namedType(f.ctx, true, f.expType); got.MarkupPercent != nil {
		t.Fatalf("blank box must leave the type on the firm default: %+v", got)
	}
	if _, loc = a.form(f.admin, "/billing/expense-types/markup", url.Values{"markup." + string(copies.ID): {"5000"}}, true); errOf(loc) == "" {
		t.Fatal("a percent above the firm setting's range must be refused")
	}
}

func TestExpenseMarkupInvoiceLineText(t *testing.T) {
	for _, tc := range []struct {
		show string
		want string
	}{
		{"false", "2026-06-02 Courier"},
		{"true", "2026-06-02 Courier ($20.00 plus 10%)"},
	} {
		f := newFx(t)
		m, _ := f.matter("Invoice text "+tc.show, "hourly", 0, 0)
		restore := overrideSettings(f.svc, settingOverride{"billing.expense_markup_enabled": "true", "billing.expense_markup_show_on_invoice": tc.show})
		if _, err := f.newExpense(m.ID, f.expType, 20_00, percent(10)); err != nil {
			t.Fatal(err)
		}
		invs, err := f.svc.DraftInvoices(f.ctx, f.staff, DraftRequest{MatterID: m.ID})
		restore()
		if err != nil {
			t.Fatal(err)
		}
		line := invs[0].Lines[0]
		if line.Kind != LineExpense || line.Description != tc.want || line.AmountCents != 22_00 {
			t.Fatalf("show %s: line %+v, want %q at 22.00", tc.show, line, tc.want)
		}
	}
}

func TestExpenseKeepsStoredMarkupAfterMarkupTurnsOff(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Kept markup", "hourly", 0, 0)
	restore := markupOn(f.svc)
	e, err := f.newExpense(m.ID, f.expType, 50_00, percent(10))
	restore()
	if err != nil {
		t.Fatal(err)
	}
	// Markup is off now. Editing the expense without a markup keeps the stored one.
	desc := "Courier, two trips"
	if e, err = f.svc.UpdateExpense(f.ctx, f.staff, e.ID, ExpenseInput{Description: &desc}); err != nil || e.MarkupPercent != 10 {
		t.Fatalf("edit with markup off: %+v %v", e, err)
	}
	// A client that sends the whole record back, markup included, keeps it too.
	desc2 := "Courier, three trips"
	if e, err = f.svc.UpdateExpense(f.ctx, f.staff, e.ID, ExpenseInput{Description: &desc2, MarkupPercent: percent(10)}); err != nil || e.MarkupPercent != 10 {
		t.Fatalf("edit sending back the stored markup with markup off: %+v %v", e, err)
	}
	// A different nonzero markup is still refused while markup is off.
	wantCode(t, mustErr(f.svc.UpdateExpense(f.ctx, f.staff, e.ID, ExpenseInput{MarkupPercent: percent(12)})), domain.CodeValidation)
	a := newAPI(t, f)
	_, page := a.page(f.staff, "/billing/expenses/"+string(e.ID))
	if !strings.Contains(page, "plus 10% markup") || !strings.Contains(page, "keeps the 10% markup") || strings.Contains(page, `name="markup_percent"`) {
		t.Fatal("expense page must show the kept markup without a markup field")
	}
	invs, err := f.svc.DraftInvoices(f.ctx, f.staff, DraftRequest{MatterID: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := invs[0].Lines[0]; got.AmountCents != 55_00 || got.Description != "2026-06-02 Courier, three trips" {
		t.Fatalf("stored markup must still bill: %+v", got)
	}
}

// The expenses screen's markup form saves every changed type in one write: when one type
// cannot be saved, no type changes.
func TestExpenseTypeMarkupsSaveTogether(t *testing.T) {
	f := newFx(t)
	defer overrideSettings(f.svc, settingOverride{"billing.expense_markup_enabled": "true"})()
	a := newAPI(t, f)
	name := "Postage"
	postage, err := f.svc.CreateType(f.ctx, f.admin, true, TypeInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}

	missing, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.UpdateTypes(f.ctx, f.admin, true, []TypeEdit{
		{ID: postage.ID, In: TypeInput{SetMarkup: true, MarkupPercent: percent(12)}},
		{ID: missing, In: TypeInput{SetMarkup: true, MarkupPercent: percent(8)}},
	})
	wantCode(t, err, domain.CodeNotFound)
	if got, _ := f.svc.namedType(f.ctx, true, postage.ID); got.MarkupPercent != nil {
		t.Fatalf("a failed batch must change no type: %+v", got)
	}

	code, loc := a.form(f.admin, "/billing/expense-types/markup", url.Values{
		"markup." + string(postage.ID): {"12"}, "markup." + string(f.expType): {"7"},
	}, true)
	if code != http.StatusSeeOther || errOf(loc) != "" {
		t.Fatalf("type markup form: %d %s", code, loc)
	}
	for id, want := range map[domain.ID]int{postage.ID: 12, f.expType: 7} {
		if got, _ := f.svc.namedType(f.ctx, true, id); got.MarkupPercent == nil || *got.MarkupPercent != want {
			t.Fatalf("type %s markup = %+v, want %d", id, got.MarkupPercent, want)
		}
	}

	// One bad box refuses the whole form before any type changes.
	if _, loc = a.form(f.admin, "/billing/expense-types/markup", url.Values{
		"markup." + string(postage.ID): {"20"}, "markup." + string(f.expType): {"lots"},
	}, true); errOf(loc) == "" {
		t.Fatal("a box that is not a whole percent must be refused")
	}
	if got, _ := f.svc.namedType(f.ctx, true, postage.ID); got.MarkupPercent == nil || *got.MarkupPercent != 12 {
		t.Fatalf("a refused form must change no type: %+v", got.MarkupPercent)
	}
}
