package calendar

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// readOnlyMatters reads and searches matters but can't list them.
type readOnlyMatters struct{ m PracticeMatters }

func (r readOnlyMatters) Matter(ctx context.Context, p domain.Principal, id domain.ID) (MatterInfo, error) {
	return r.m.Matter(ctx, p, id)
}

func (r readOnlyMatters) Search(ctx context.Context, p domain.Principal, q string) ([]MatterChoice, error) {
	return r.m.Search(ctx, p, q)
}

// The calendar and deadline forms pick a matter by name and post its id. A walled matter
// is left out for anyone off the wall. The new event and new deadline forms leave out a
// closed matter; the "All matters" filters keep it. A typed id is the fallback when
// matters can't be listed.
func TestCalendarFormsPickMatterByName(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	open := f.matter("Open case")
	sealed := f.walled("Sealed case")
	closed := f.matter("Closed case")
	closed.Status = practice.StatusClosed
	if err := f.pm.UpdateMatter(f.ctx, closed); err != nil {
		t.Fatal(err)
	}
	opt := func(m domain.Matter) string {
		return `<option value="` + string(m.ID) + `">` + m.Number + " · " + m.Name + `</option>`
	}
	forms := map[string][2]string{"/calendar": {"event-matter", "event-filter-matter"}, "/calendar/deadlines": {"deadline-matter", "deadline-filter-matter"}}
	for path, ids := range forms {
		status, page := send(t, srv.URL, f.staff, http.MethodGet, path, "", nil)
		if status != http.StatusOK || strings.Count(page, `name="matter_id"`) != 2 || strings.Count(page, opt(open)) != 2 {
			t.Fatalf("%s: staff pickers: %d\n%s", path, status, page)
		}
		form, filter, _ := strings.Cut(page, `id="`+ids[1]+`"`)
		if !strings.Contains(form, `id="`+ids[0]+`"`) || strings.Contains(form, "Closed case") || !strings.Contains(filter, opt(closed)) {
			t.Fatalf("%s: the new form offers a closed matter, or the filter drops it:\n%s", path, page)
		}
		if strings.Contains(page, "Sealed case") || strings.Contains(page, string(sealed.ID)) || strings.Contains(page, "Matter id") {
			t.Fatalf("%s: staff saw the walled matter or a typed id field", path)
		}
		if _, page := send(t, srv.URL, f.attorney, http.MethodGet, path, "", nil); !strings.Contains(page, opt(sealed)) {
			t.Fatalf("%s: the attorney on the wall can't pick the walled matter", path)
		}
		_, page = send(t, srv.URL, f.staff, http.MethodGet, path+"?matter_id="+string(open.ID), "", nil)
		if !strings.Contains(page, `<option value="`+string(open.ID)+`" selected>`) {
			t.Fatalf("%s: the filtered matter isn't selected", path)
		}
	}
	if _, err := f.reg.Set(f.ctx, "api.max_page_size", "1", f.admin); err != nil {
		t.Fatal(err)
	}
	for path := range forms {
		_, page := send(t, srv.URL, f.staff, http.MethodGet, path, "", nil)
		if !strings.Contains(page, "The list stops at the API maximum page size, 1.") || !strings.Contains(page, `<input id="`+forms[path][1]+`" name="matter_id" list=`) {
			t.Fatalf("%s: a full list doesn't say so or take a typed id:\n%s", path, page)
		}
	}
	f.svc.d.Matters = readOnlyMatters{m: PracticeMatters{Svc: f.practice}}
	for path := range forms {
		_, page := send(t, srv.URL, f.staff, http.MethodGet, path, "", nil)
		if strings.Contains(page, `<select name="matter_id"`) || strings.Count(page, `Matter id <input name="matter_id"`) != 2 {
			t.Fatalf("%s: no typed fallback when matters can't be listed:\n%s", path, page)
		}
	}
}
