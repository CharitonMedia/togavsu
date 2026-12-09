package calendar

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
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
// is left out for anyone off the wall, and a typed id is the fallback when matters can't
// be listed.
func TestCalendarFormsPickMatterByName(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	open := f.matter("Open case")
	sealed := f.walled("Sealed case")
	opt := func(m domain.Matter) string {
		return `<option value="` + string(m.ID) + `">` + m.Number + " " + m.Name + `</option>`
	}
	for _, path := range []string{"/calendar", "/calendar/deadlines"} {
		status, page := send(t, srv.URL, f.staff, http.MethodGet, path, "", nil)
		if status != http.StatusOK || strings.Count(page, `<select name="matter_id"`) != 2 || strings.Count(page, opt(open)) != 2 {
			t.Fatalf("%s: staff pickers: %d\n%s", path, status, page)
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
	f.svc.d.Matters = readOnlyMatters{m: PracticeMatters{Svc: f.practice}}
	for _, path := range []string{"/calendar", "/calendar/deadlines"} {
		_, page := send(t, srv.URL, f.staff, http.MethodGet, path, "", nil)
		if strings.Contains(page, `<select name="matter_id"`) || strings.Count(page, `Matter id <input name="matter_id"`) != 2 {
			t.Fatalf("%s: no typed fallback when matters can't be listed:\n%s", path, page)
		}
	}
}
