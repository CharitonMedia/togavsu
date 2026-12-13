package billing

import (
	"context"
	"errors"
	"net/url"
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

// listsLister serves matter picker lists built by the test, to stand for a capped list.
type listsLister struct{ lists practice.MatterLists }

func (l listsLister) PickerMatters(context.Context, domain.Principal) (practice.MatterLists, error) {
	return l.lists, nil
}

// capped is a full picker list holding only m, as when more matters sit past the cap.
func capped(m domain.Matter) practice.MatterLists {
	l := practice.MatterList{Cap: 1, Full: true, Choices: []practice.MatterChoice{{ID: m.ID, Label: practice.MatterLabel(m)}}}
	return practice.MatterLists{Readable: l, Pickable: l}
}

// TestLogTimeKeepsMatterPastPickerCap: a Log time link to a matter past the picker's cap
// keeps the matter and the flat-fee default when the caller may log time on it; a
// closed or walled matter stays unchosen.
func TestLogTimeKeepsMatterPastPickerCap(t *testing.T) {
	f := newFx(t)
	withUsers(f)
	a := newAPI(t, f)
	first, _ := f.matter("First", "hourly", 0, 0)
	flat, _ := f.matter("Flat", "flat", 900_00, 0)
	walled, _ := f.matter("Walled", "hourly", 0, 0)
	closed, _ := f.matter("Closed", "hourly", 0, 0)
	closed.Status = matterClosed
	if err := f.pm.UpdateMatter(f.ctx, closed); err != nil {
		t.Fatal(err)
	}
	if err := f.ps.SetWall(f.ctx, f.admin, walled.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	a.handler.Matters = listsLister{capped(first)}
	for _, path := range []string{"/billing/time/log", "/billing/ui/log-time"} {
		id := "log-matter"
		if path == "/billing/ui/log-time" {
			id = "popout-log-matter"
		}
		_, body := a.page(f.staff, path+"?matter_id="+string(flat.ID))
		if field := picker(t, body, id); !strings.Contains(field, `value="`+string(flat.ID)+`"`) {
			t.Fatalf("%s lost the matter: %s", path, field)
		}
		if !strings.Contains(body, "Flat-fee matters start as non-billable.") || strings.Contains(body, `name="billable" value="1" checked`) {
			t.Fatalf("%s lost the flat-fee default", path)
		}
		for _, m := range []domain.Matter{walled, closed} {
			_, body := a.page(f.staff, path+"?matter_id="+string(m.ID))
			if field := picker(t, body, id); strings.Contains(field, `value="`+string(m.ID)+`"`) {
				t.Fatalf("%s chose %s: %s", path, m.Name, field)
			}
		}
	}
}

// TestTimerCardMatterPicker: a timer with a matter has no blank choice, since the card
// ignores a blank matter; a timer with no matter keeps "No matter yet"; the save review
// keeps its blank "Select matter".
func TestTimerCardMatterPicker(t *testing.T) {
	f := newFx(t)
	withUsers(f)
	a := newAPI(t, f)
	m, _ := f.matter("Alpha", "hourly", 0, 0)
	on, _, err := f.svc.StartTimer(f.ctx, f.staff, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	none, _, err := f.svc.StartTimer(f.ctx, f.staff, "")
	if err != nil {
		t.Fatal(err)
	}
	_, body := a.page(f.staff, "/billing/timers?review="+string(on.ID))
	review := picker(t, body, "review-"+string(on.ID)+"-matter")
	if !strings.Contains(review, `<option value="">Select matter</option>`) {
		t.Fatalf("review: %s", review)
	}
	_, body = a.page(f.staff, "/billing/timers")
	card := picker(t, body, "timer-"+string(on.ID)+"-matter")
	if !strings.HasPrefix(card, "<select") || strings.Contains(card, `<option value="">`) || !strings.Contains(card, `value="`+string(m.ID)+`" selected`) {
		t.Fatalf("timer with a matter: %s", card)
	}
	if card := picker(t, body, "timer-"+string(none.ID)+"-matter"); !strings.Contains(card, `<option value="">No matter yet</option>`) {
		t.Fatalf("timer with no matter: %s", card)
	}
}

// TestTimeFilterLabelPastPickerCap: the time filter names a matter past the picker's cap
// when the caller may read it, and not a walled one.
func TestTimeFilterLabelPastPickerCap(t *testing.T) {
	f := newFx(t)
	withUsers(f)
	a := newAPI(t, f)
	first, _ := f.matter("First", "hourly", 0, 0)
	later, _ := f.matter("Later", "hourly", 0, 0)
	walled, _ := f.matter("Hidden", "hourly", 0, 0)
	if err := f.ps.SetWall(f.ctx, f.admin, walled.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	a.handler.Matters = listsLister{capped(first)}
	_, body := a.page(f.staff, "/billing/time?matter_id="+string(later.ID))
	if want := `<p class="lede">` + practice.MatterLabel(later) + `.`; !strings.Contains(body, want) {
		t.Fatalf("no label %q in:\n%s", want, body)
	}
	_, body = a.page(f.staff, "/billing/time?matter_id="+string(walled.ID))
	if strings.Contains(body, "Hidden") || !strings.Contains(body, `<p class="lede">All matters.`) {
		t.Fatal("walled matter named in the filter label")
	}
}

// The inline form and quick-create fragment coexist in the same document. Both
// the submitted field and the fallback datalist must have distinct IDs.
func TestLogTimeMatterPickerIDsAreDistinct(t *testing.T) {
	f := newFx(t)
	withUsers(f)
	a := newAPI(t, f)
	m, _ := f.matter("Picker fixture", "hourly", 0, 0)
	for _, full := range []bool{false, true} {
		l := practice.MatterList{Cap: 1, Full: full, Lookup: "/api/v1/matters/lookup?pickable=true", Choices: []practice.MatterChoice{{ID: m.ID, Label: practice.MatterLabel(m)}}}
		a.handler.Matters = listsLister{practice.MatterLists{Readable: l, Pickable: l}}
		_, inline := a.page(f.staff, "/billing/time")
		_, pop := a.page(f.staff, "/billing/ui/log-time")
		for _, part := range []struct{ body, id string }{{inline, "log-matter"}, {pop, "popout-log-matter"}} {
			field := picker(t, part.body, part.id)
			if !strings.Contains(field, `name="matter_id"`) {
				t.Fatal("picker lost submitted field")
			}
			if full && !strings.Contains(part.body, `id="`+part.id+`-choices"`) {
				t.Fatal("missing own datalist")
			}
		}
		if strings.Contains(pop, `id="log-matter"`) || strings.Contains(inline, `id="popout-log-matter"`) {
			t.Fatal("duplicate log matter field IDs")
		}
		code, refused, _ := a.hx(f.staff, "/billing/time", url.Values{"matter_id": {string(m.ID)}, "worked_on": {"2026-06-05"}, "hours": {"1.5"}, "activity_type_id": {string(f.activity)}, "description": {""}})
		if code != 200 || !strings.Contains(refused, `role="alert"`) {
			t.Fatal("missing refused popout")
		}
		picker(t, refused, "popout-log-matter")
		if strings.Contains(refused, `id="log-matter"`) {
			t.Fatal("refused post reused inline id")
		}
	}
}
