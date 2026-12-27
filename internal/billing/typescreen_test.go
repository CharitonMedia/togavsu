package billing

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func typeNamesOf(t *testing.T, s *Service, p domain.Principal, expense bool) []string {
	t.Helper()
	rows, err := s.Types(context.Background(), p, expense, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out
}

// A new install gets the starter lists once; a later start leaves the firm's changes alone.
func TestSeedStarterTypes(t *testing.T) {
	f := newFx(t)
	aud, err := audit.New(audit.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := New(Deps{Store: NewMemory(), Practice: f.pm, Matters: f.ps.Policy.Matters, Audit: aud})
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.SeedStarterTypes(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := sortedNames(t, fresh, f.admin, false); got != "Call,Court appearance,Drafting,Meeting,Research,Travel" {
		t.Fatalf("starter activity types: %s", got)
	}
	if got := sortedNames(t, fresh, f.admin, true); got != "Copies,Filing fee,Mileage,Postage,Service of process" {
		t.Fatalf("starter expense types: %s", got)
	}
	acts, _ := fresh.Types(f.ctx, f.admin, false, nil)
	off := false
	var edits []TypeEdit
	for _, a := range acts {
		edits = append(edits, TypeEdit{ID: a.ID, In: TypeInput{Active: &off}})
	}
	if _, err := fresh.UpdateTypes(f.ctx, f.admin, false, edits); err != nil {
		t.Fatal(err)
	}
	if err := fresh.SeedStarterTypes(f.ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(typeNamesOf(t, fresh, f.admin, false)); n != 6 {
		t.Fatalf("a second start added types: %d", n)
	}
	// An install that already has its own lists keeps them as they are.
	if err := f.svc.SeedStarterTypes(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(typeNamesOf(t, f.svc, f.admin, false), ","); got != "Drafting" {
		t.Fatalf("seed touched a firm's own list: %s", got)
	}
}

func TestTypesScreen(t *testing.T) {
	f := newFx(t)
	defer markupOn(f.svc)()
	a := newAPI(t, f)
	if code, _ := a.page(f.staff, "/billing/types"); code != http.StatusForbidden {
		t.Fatalf("staff opened the types screen: %d", code)
	}
	code, page := a.page(f.admin, "/billing/types")
	if code != 200 || !strings.Contains(page, "Activity types") || !strings.Contains(page, `value="Drafting"`) || !strings.Contains(page, `name="markup.`+string(f.expType)+`"`) {
		t.Fatalf("types screen %d", code)
	}
	if _, page = a.page(f.admin, "/billing/expenses"); !strings.Contains(page, `href="/billing/types"`) {
		t.Fatal("expenses page must link admins to the types screen")
	}
	if _, page = a.page(f.staff, "/billing/expenses"); strings.Contains(page, `href="/billing/types"`) {
		t.Fatal("staff must not get the types link")
	}

	// Add a type.
	code, loc := a.form(f.admin, "/billing/types/activity/add", url.Values{"name": {"Phone call"}}, true)
	if code != http.StatusSeeOther || errOf(loc) != "" || !strings.Contains(typesJoined(t, f, false), "Phone call") {
		t.Fatalf("add type: %d %s", code, loc)
	}
	if _, loc = a.form(f.staff, "/billing/types/activity/add", url.Values{"name": {"Sneaky"}}, true); errOf(loc) == "" || strings.Contains(typesJoined(t, f, false), "Sneaky") {
		t.Fatalf("staff added a type: %s", loc)
	}

	// Rename one, untick another, and set an expense type's markup.
	acts, _ := f.svc.Types(f.ctx, f.admin, false, nil)
	form := url.Values{}
	for _, r := range acts {
		form.Set("name."+string(r.ID), r.Name)
		form.Set("active."+string(r.ID), "1")
	}
	form.Set("name."+string(f.activity), "Drafting and review")
	code, loc = a.form(f.admin, "/billing/types/activity", form, true)
	if code != http.StatusSeeOther || errOf(loc) != "" || !strings.Contains(typesJoined(t, f, false), "Drafting and review") {
		t.Fatalf("rename: %d %s", code, loc)
	}
	code, loc = a.form(f.admin, "/billing/types/expense", url.Values{"name." + string(f.expType): {"Filing fee"}, "markup." + string(f.expType): {"12"}}, true)
	if code != http.StatusSeeOther || errOf(loc) != "" {
		t.Fatalf("remove expense type: %d %s", code, loc)
	}
	got, _ := f.svc.namedType(f.ctx, true, f.expType)
	if got.Active || got.MarkupPercent == nil || *got.MarkupPercent != 12 {
		t.Fatalf("expense type after save: %+v", got)
	}
	if _, page = a.page(f.staff, "/billing/expenses"); strings.Contains(page, `>Filing fee</option>`) {
		t.Fatal("a removed type is still offered on the expense form")
	}
	if _, loc = a.form(f.admin, "/billing/types/activity", url.Values{"name." + string(f.activity): {" "}, "active." + string(f.activity): {"1"}}, true); errOf(loc) == "" {
		t.Fatal("a blank name must be refused")
	}
	if _, loc = a.form(f.admin, "/billing/types/other/add", url.Values{"name": {"Stray"}}, true); errOf(loc) == "" {
		t.Fatal("an unknown list must be refused")
	}
	// The admin screen lists each type in name order.
	if _, page = a.page(f.admin, "/billing/types"); strings.Index(page, `value="Drafting and review"`) > strings.Index(page, `value="Phone call"`) {
		t.Fatal("types must list in name order")
	}
}

func sortedNames(t *testing.T, s *Service, p domain.Principal, expense bool) string {
	t.Helper()
	names := typeNamesOf(t, s, p, expense)
	sort.Strings(names)
	return strings.Join(names, ",")
}

func typesJoined(t *testing.T, f *fx, expense bool) string {
	return strings.Join(typeNamesOf(t, f.svc, f.admin, expense), ",")
}

// An entry keeps a type the firm has since removed when it's edited, and its form still
// shows that type rather than switching to another one.
func TestEditKeepsRemovedType(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Removed type", "hourly", 0, 0)
	e := f.expense(m.ID, 5_00, 0)
	off := false
	if _, err := f.svc.UpdateType(f.ctx, f.admin, true, f.expType, TypeInput{Active: &off}); err != nil {
		t.Fatal(err)
	}
	desc, typ := "Courier, two trips", f.expType
	if _, err := f.svc.UpdateExpense(f.ctx, f.staff, e.ID, ExpenseInput{Description: &desc, ExpenseTypeID: &typ}); err != nil {
		t.Fatalf("editing an expense that keeps its removed type: %v", err)
	}
	_, page := a.page(f.staff, "/billing/expenses/"+string(e.ID))
	if !strings.Contains(page, `selected>Filing fee (inactive)</option>`) {
		t.Fatal("the expense form must keep the removed type selected")
	}
	name := "Copies"
	other, err := f.svc.CreateType(f.ctx, f.admin, true, TypeInput{Name: &name, Active: &off})
	if err != nil {
		t.Fatal(err)
	}
	otherID := other.ID
	wantCode(t, mustErr(f.svc.UpdateExpense(f.ctx, f.staff, e.ID, ExpenseInput{ExpenseTypeID: &otherID})), domain.CodeValidation)
}

// accountsTrust gives the fake trust seam a list of trust accounts.
type accountsTrust struct {
	*fakeTrust
	list []TrustAccount
}

func (a accountsTrust) Accounts(context.Context, domain.Principal) ([]TrustAccount, error) {
	return a.list, nil
}

func (a accountsTrust) AllAccounts(context.Context, domain.Principal) ([]TrustAccount, error) {
	return a.list, nil
}

func TestApplyFlatFeeAccountPicker(t *testing.T) {
	f := newFx(t)
	spare := f.id()
	f.link = accountsTrust{fakeTrust: f.trust, list: []TrustAccount{{ID: spare, Name: "Second trust", LastFour: "2222"}, {ID: f.account, Name: "Main trust", LastFour: "1111"}}}
	f.newService(nil)
	a := newAPI(t, f)
	m, client := f.matter("Picker will", "flat", 800_00, 0)
	f.deposit(m.ID, client, 800_00)
	_, page := a.page(f.attorney, "/billing")
	if !strings.Contains(page, `name="trust_account_id"`) || !strings.Contains(page, `selected>Main trust ****1111</option>`) || !strings.Contains(page, "Second trust ****2222") {
		t.Fatal("Apply flat fee must offer the firm's trust accounts, starting on the funded one")
	}
	if _, page = a.page(f.staff, "/billing"); !strings.Contains(page, "Second trust") {
		t.Fatal("staff apply flat fees, so they get the picker")
	}
	apply := func(account domain.ID) string {
		_, loc := a.form(f.attorney, "/billing/flat-fees/"+string(m.ID)+"/apply", url.Values{"client_id": {string(client)}, "trust_account_id": {string(account)}, "amount": {"800.00"}}, true)
		return loc
	}
	if loc := apply(spare); !strings.Contains(errOf(loc), "in that trust account") {
		t.Fatalf("an account without the funds must be refused: %s", loc)
	}
	if loc := apply(f.account); !strings.Contains(loc, "Collected") {
		t.Fatalf("apply from the picked account: %s", loc)
	}
}

// A row that needs its fee amount links to the matter's Flat fee field.
func TestNeedsFeeLinksToMatterField(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("No fee yet", "flat", 0, 0)
	_, page := a.page(f.staff, "/billing")
	if !strings.Contains(page, `/practice/matters/`+string(m.ID)+`?tab=overview&amp;field=flat_fee#details`) {
		t.Fatal("Needs fee amount row must link to the matter's Flat fee field")
	}
}

// A type nothing uses can be deleted, on the screen or the API. A type an entry, open timer or
// expense uses is refused and points the admin to Active.
func TestDeleteUnusedType(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Delete types", "hourly", 0, 0)
	f.logTime(f.staff, m.ID, "2026-06-01", 2, nil)
	f.expense(m.ID, 5_00, 0)

	code, loc := a.form(f.admin, "/billing/types/activity/"+string(f.activity)+"/delete", url.Values{}, true)
	if code != http.StatusSeeOther || !strings.Contains(errOf(loc), "is on 1 time entry, so it can't be deleted. Untick Active") {
		t.Fatalf("a used activity type must be refused: %d %s", code, loc)
	}
	if code, body, _ := a.do(f.admin, "DELETE", "/api/v1/expense-types/"+string(f.expType), nil); code != http.StatusConflict || !strings.Contains(string(body), "is on 1 expense") {
		t.Fatalf("a used expense type must be refused: %d %s", code, body)
	}

	name := "Spare"
	spare, err := f.svc.CreateType(f.ctx, f.admin, false, TypeInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	if _, loc = a.form(f.staff, "/billing/types/activity/"+string(spare.ID)+"/delete", url.Values{}, true); errOf(loc) == "" || !strings.Contains(typesJoined(t, f, false), "Spare") {
		t.Fatalf("staff deleted a type: %s", loc)
	}
	_, page := a.page(f.admin, "/billing/types")
	if !strings.Contains(page, `action="/billing/types/activity/`+string(spare.ID)+`/delete"`) {
		t.Fatal("the types screen must offer Delete")
	}
	code, loc = a.form(f.admin, "/billing/types/activity/"+string(spare.ID)+"/delete", url.Values{}, true)
	if code != http.StatusSeeOther || errOf(loc) != "" || strings.Contains(typesJoined(t, f, false), "Spare") {
		t.Fatalf("delete an unused type: %d %s", code, loc)
	}

	other := "Courier"
	courier, err := f.svc.CreateType(f.ctx, f.admin, true, TypeInput{Name: &other})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := a.do(f.admin, "DELETE", "/api/v1/expense-types/"+string(courier.ID), nil); code != http.StatusNoContent {
		t.Fatalf("API delete of an unused expense type: %d", code)
	}
	if code, _, _ := a.do(f.admin, "GET", "/api/v1/expense-types/"+string(courier.ID), nil); code != http.StatusNotFound {
		t.Fatalf("a deleted type must be gone: %d", code)
	}
}

// An open timer holds its activity type; a stopped one doesn't, once its entry is gone.
func TestDeleteTypeOpenTimer(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Timer types", "hourly", 0, 0)
	name := "Spare"
	spare, err := f.svc.CreateType(f.ctx, f.admin, false, TypeInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	tm, _, err := f.svc.StartTimer(f.ctx, f.staff, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdateTimer(f.ctx, f.staff, tm.ID, TimerInput{ActivityTypeID: &spare.ID}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteType(f.ctx, f.admin, false, spare.ID); err == nil || !strings.Contains(err.Error(), "is on 1 timer") {
		t.Fatalf("an open timer must block the delete: %v", err)
	}
	stopped, entry, err := f.svc.StopTimer(f.ctx, f.staff, tm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.ActivityType != string(spare.ID) {
		t.Fatalf("the stopped timer must keep its type: %q", stopped.ActivityType)
	}
	if err := f.svc.DeleteTime(f.ctx, f.admin, entry.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteType(f.ctx, f.admin, false, spare.ID); err != nil {
		t.Fatalf("a stopped timer must not block the delete: %v", err)
	}
}

// deleteOnRead runs hook once, right after the first read of one type, to delete it
// between a write's first type check and its lock.
type deleteOnRead struct {
	Store
	id   string
	hook func()
}

func (s *deleteOnRead) Get(ctx context.Context, kind, id string, dst any) error {
	err := s.Store.Get(ctx, kind, id, dst)
	if err == nil && id == s.id && s.hook != nil {
		hook := s.hook
		s.hook = nil
		hook()
	}
	return err
}

// A type deleted after a new entry's first check is checked again under billing's lock,
// so the entry or expense isn't saved with a type that's gone.
func TestTypeDeletedBeforeWrite(t *testing.T) {
	st := &deleteOnRead{Store: NewMemory()}
	f := newFxStore(t, st)
	m, _ := f.matter("Race", "hourly", 0, 0)
	for _, expense := range []bool{false, true} {
		name := "Gone"
		gone, err := f.svc.CreateType(f.ctx, f.admin, expense, TypeInput{Name: &name})
		if err != nil {
			t.Fatal(err)
		}
		st.id = string(gone.ID)
		st.hook = func() {
			if err := f.svc.DeleteType(f.ctx, f.admin, expense, gone.ID); err != nil {
				t.Errorf("delete: %v", err)
			}
		}
		date, desc, n := "2026-06-01", "Work", 1
		if expense {
			amount, markup := domain.Cents(5_00), 0
			_, err = f.svc.CreateExpense(f.ctx, f.staff, ExpenseInput{MatterID: &m.ID, IncurredOn: &date, Description: &desc,
				AmountCents: &amount, ExpenseTypeID: &gone.ID, MarkupPercent: &markup})
		} else {
			_, err = f.svc.CreateTime(f.ctx, f.staff, TimeInput{MatterID: &m.ID, WorkedOn: &date, Increments: &n,
				Description: &desc, ActivityTypeID: &gone.ID})
		}
		if st.hook != nil {
			t.Fatal("the type was never read")
		}
		if err == nil || !strings.Contains(err.Error(), "That type doesn't exist") {
			t.Fatalf("expense=%v: a write must refuse a type deleted before its lock: %v", expense, err)
		}
	}
}

// An admin adds, edits and turns off fee items on the types screen. One bad row saves
// nothing, and an invoice line made from an item stays as it was.
func TestFeeItemsScreen(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	area := domain.PracticeArea{Meta: domain.Meta{ID: f.id()}, Name: "Synthetic Probate", Active: true}
	if err := f.pm.InsertArea(f.ctx, area); err != nil {
		t.Fatal(err)
	}
	code, page := a.page(f.admin, "/billing/types")
	if code != http.StatusOK || !strings.Contains(page, "Activity, expense, and fee types") || !strings.Contains(page, "No fee items yet.") ||
		!strings.Contains(page, `action="/billing/types/fee/add"`) || !strings.Contains(page, "Synthetic Probate") {
		t.Fatalf("types screen %d:\n%s", code, page)
	}
	add := func(who domain.Principal, name, amount string, area domain.ID) string {
		_, loc := a.form(who, "/billing/types/fee/add", url.Values{"name": {name}, "description": {"Two wills"}, "amount": {amount}, "practice_area_id": {string(area)}}, true)
		return errOf(loc)
	}
	if e := add(f.admin, "Will package", "1,450.00", area.ID); e != "" {
		t.Fatal(e)
	}
	if e := add(f.admin, "Deed", "200", ""); e != "" {
		t.Fatal(e)
	}
	if add(f.staff, "Sneaky", "1", "") == "" || add(f.admin, "Bad", "lots", "") == "" || add(f.admin, "Stray", "1", f.id()) == "" {
		t.Fatal("staff, a bad amount and an unknown practice area must be refused")
	}
	items, err := f.svc.FeeItems(f.ctx, f.admin, nil)
	if err != nil || len(items) != 2 {
		t.Fatalf("items %+v %v", items, err)
	}
	will, deed := items[0], items[1]
	if will.Name != "Will package" {
		will, deed = deed, will
	}
	if will.DefaultAmountCents != 1450_00 || will.PracticeAreaID != area.ID || !will.Active || will.Description != "Two wills" {
		t.Fatalf("added item %+v", will)
	}

	// A draft invoice line takes the item's description and amount.
	m, _ := f.matter("Fee item matter", "flat", 300_00, 0)
	invs, err := f.svc.DraftInvoices(f.ctx, f.staff, DraftRequest{MatterID: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := f.svc.EditDraft(f.ctx, f.staff, invs[0].ID, DraftEdit{Lines: []LineInput{{Kind: LineFlatFee, FeeItemID: will.ID}}})
	if err != nil {
		t.Fatal(err)
	}
	line := inv.Lines[0]

	form := func() url.Values {
		v := url.Values{}
		for _, it := range []FeeItem{will, deed} {
			id := string(it.ID)
			v.Set("name."+id, it.Name)
			v.Set("description."+id, it.Description)
			v.Set("amount."+id, it.DefaultAmountCents.String())
			v.Set("practice_area_id."+id, string(it.PracticeAreaID))
			v.Set("active."+id, "1")
		}
		return v
	}
	get := func(id domain.ID) FeeItem {
		t.Helper()
		it, err := f.svc.FeeItem(f.ctx, f.admin, id)
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	// One bad amount changes no row, whichever row holds it.
	for _, bad := range []FeeItem{will, deed} {
		v := form()
		v.Set("name."+string(will.ID), "Renamed will")
		v.Set("name."+string(deed.ID), "Renamed deed")
		v.Set("amount."+string(bad.ID), "-5.00")
		if _, loc := a.form(f.admin, "/billing/types/fee", v, true); !strings.Contains(errOf(loc), bad.Name) {
			t.Fatalf("bad amount: %s", loc)
		}
		if get(will.ID) != will || get(deed.ID) != deed {
			t.Fatal("a bad row still changed an item")
		}
	}
	// The service holds the same rule for a caller that skips the screen's checks.
	name, minus := "Renamed deed", domain.Cents(-1)
	if _, err := f.svc.UpdateFeeItems(f.ctx, f.admin, []FeeItemEdit{{ID: deed.ID, In: FeeItemInput{Name: &name}}, {ID: will.ID, In: FeeItemInput{DefaultAmountCents: &minus}}}); err == nil || get(deed.ID) != deed {
		t.Fatalf("a failed batch must change nothing: %v", err)
	}
	if _, loc := a.form(f.staff, "/billing/types/fee", form(), true); errOf(loc) == "" {
		t.Fatal("staff saved fee items")
	}

	// Edit one and turn it off, and clear its practice area.
	v := form()
	id := string(will.ID)
	v.Set("name."+id, "Estate package")
	v.Set("amount."+id, "1500.00")
	v.Set("practice_area_id."+id, "")
	v.Del("active." + id)
	if code, loc := a.form(f.admin, "/billing/types/fee", v, true); code != http.StatusSeeOther || errOf(loc) != "" {
		t.Fatalf("save: %d %s", code, loc)
	}
	if got := get(will.ID); got.Name != "Estate package" || got.DefaultAmountCents != 1500_00 || got.Active || !got.PracticeAreaID.IsZero() {
		t.Fatalf("saved item %+v", got)
	}
	if get(deed.ID) != deed {
		t.Fatal("an unchanged row was rewritten")
	}
	after, err := f.svc.Invoice(f.ctx, f.admin, inv.ID)
	if err != nil || after.Lines[0].Description != line.Description || after.Lines[0].AmountCents != line.AmountCents || after.Lines[0].FeeItemID != will.ID {
		t.Fatalf("the invoice line changed: %+v %v", after.Lines, err)
	}
}
