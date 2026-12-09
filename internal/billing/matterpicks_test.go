package billing

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

var _ MatterLister = (*practice.Service)(nil)

// picker returns the rendered matter picker with element id id, select or id box.
func picker(t *testing.T, body, id string) string {
	t.Helper()
	re := regexp.MustCompile(`<select id="` + regexp.QuoteMeta(id) + `"[^>]*>.*?</select>|<input id="` + regexp.QuoteMeta(id) + `"[^>]*>`)
	got := re.FindString(body)
	if got == "" {
		t.Fatalf("no matter picker %q in:\n%s", id, body)
	}
	return got
}

type failLister struct{}

func (failLister) PickerMatters(context.Context, domain.Principal) (practice.MatterLists, error) {
	return practice.MatterLists{}, errors.New("matters unavailable")
}

// TestBillingMatterPickers: the time and expense screens draw practice's shared pickers.
// The time filter lists every readable matter, closed ones too; the forms that create
// time or expenses list open matters only; walled matters stay out for anyone outside
// the wall; an edit form keeps its record's own closed matter by name.
func TestBillingMatterPickers(t *testing.T) {
	f := newFx(t)
	withUsers(f)
	a := newAPI(t, f)
	open, _ := f.matter("Alpha", "hourly", 0, 0)
	walled, _ := f.matter("Walled", "hourly", 0, 0)
	closed, _ := f.matter("Closed", "hourly", 0, 0)
	cost := f.expense(closed.ID, 12_00, 0)
	closed.Status = matterClosed
	if err := f.pm.UpdateMatter(f.ctx, closed); err != nil {
		t.Fatal(err)
	}
	if err := f.ps.SetWall(f.ctx, f.admin, walled.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	has := func(field string, m domain.Matter) bool { return strings.Contains(field, `value="`+string(m.ID)+`"`) }

	_, body := a.page(f.staff, "/billing/time")
	filter := picker(t, body, "time-filter-matter")
	if !strings.HasPrefix(filter, "<select") || !strings.Contains(filter, `<option value="">All matters</option>`) ||
		!has(filter, open) || !has(filter, closed) || has(filter, walled) {
		t.Fatalf("time filter: %s", filter)
	}
	for _, id := range []string{"log-matter", "time-row-0-matter"} {
		if field := picker(t, body, id); !has(field, open) || has(field, closed) || has(field, walled) {
			t.Fatalf("%s: %s", id, field)
		}
	}
	if _, body := a.page(f.attorney, "/billing/time"); !has(picker(t, body, "log-matter"), walled) {
		t.Fatal("a wall member picks the walled matter")
	}

	_, body = a.page(f.staff, "/billing/expenses")
	for _, id := range []string{"new-expense-matter", "expense-row-0-matter"} {
		if field := picker(t, body, id); !strings.HasPrefix(field, "<select") || !has(field, open) || has(field, closed) || has(field, walled) {
			t.Fatalf("%s: %s", id, field)
		}
	}

	_, body = a.page(f.staff, "/billing/expenses/"+string(cost.ID))
	field := picker(t, body, "expense-matter")
	if !strings.Contains(field, `<option value="`+string(closed.ID)+`" selected>`+closed.Number+` · Closed</option>`) || !has(field, open) {
		t.Fatalf("expense edit keeps its closed matter: %s", field)
	}

	// Lists that can't be read leave a typed matter id box, keeping the chosen id.
	a.handler.Matters = failLister{}
	_, body = a.page(f.staff, "/billing/time?matter_id="+string(open.ID))
	if field := picker(t, body, "time-filter-matter"); !strings.HasPrefix(field, "<input") || !strings.Contains(field, `value="`+string(open.ID)+`"`) {
		t.Fatalf("filter fallback: %s", field)
	}
	if field := picker(t, body, "log-matter"); !strings.HasPrefix(field, "<input") || !strings.Contains(field, " required") {
		t.Fatalf("log fallback: %s", field)
	}
	if !strings.Contains(body, "For a matter that isn't listed, type its id") {
		t.Fatal("fallback hint")
	}
	a.handler.Matters = nil
	if _, body = a.page(f.staff, "/billing/expenses/"+string(cost.ID)); !strings.Contains(picker(t, body, "expense-matter"), `value="`+string(closed.ID)+`"`) {
		t.Fatal("expense edit fallback keeps the matter id")
	}
}
