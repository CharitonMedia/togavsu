package practice

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The notes filter picks a matter by name and sends its id as matter. Every matter any
// firm user opened is offered to every firm user.
func TestNotesFilterPicksMatterByName(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, db, attorney, "Ada Attorney")
	putUser(t, db, staff, "Sam Staff")
	area := makeArea(t, svc, admin, "Probate")
	open := makeMatter(t, svc, staff, area, "Visible estate", staff.UserID)
	theirs := makeMatter(t, svc, attorney, area, "Attorney estate", "")
	page := getHTML(t, svc, staff, "/practice/notes")
	want := `<option value="` + string(open.ID) + `">` + open.Number + ` · Visible estate</option>`
	if !strings.Contains(page, `<select name="matter"><option value="">All matters</option>`) || !strings.Contains(page, want) {
		t.Fatalf("no matter picker:\n%s", page)
	}
	if !strings.Contains(page, "Attorney estate</option>") || !strings.Contains(page, string(theirs.ID)) || strings.Contains(page, "Matter id") {
		t.Fatalf("staff missed the attorney's matter or saw a typed id field:\n%s", page)
	}
	if page := getHTML(t, svc, attorney, "/practice/notes"); !strings.Contains(page, "Visible estate</option>") {
		t.Fatal("the attorney can't pick a matter staff opened")
	}
	page = getHTML(t, svc, staff, "/practice/notes?matter="+string(open.ID))
	if !strings.Contains(page, `<option value="`+string(open.ID)+`" selected>`) {
		t.Fatal("the filtered matter isn't selected")
	}
}
