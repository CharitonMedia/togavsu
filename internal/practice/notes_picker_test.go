package practice

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The notes filter picks a matter by name and sends its id as matter. A walled matter is
// left out for anyone off the wall.
func TestNotesFilterPicksMatterByName(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, db, attorney, "Ada Attorney")
	putUser(t, db, staff, "Sam Staff")
	area := makeArea(t, svc, admin, "Probate")
	open := makeMatter(t, svc, staff, area, "Visible estate", staff.UserID)
	secret := makeMatter(t, svc, staff, area, "Walled estate", staff.UserID)
	if err := svc.SetWall(ctx, admin, secret.ID, []domain.ID{attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	page := getHTML(t, svc, staff, "/practice/notes")
	want := `<option value="` + string(open.ID) + `">` + open.Number + ` · Visible estate</option>`
	if !strings.Contains(page, `<select name="matter"><option value="">All matters</option>`) || !strings.Contains(page, want) {
		t.Fatalf("no matter picker:\n%s", page)
	}
	if strings.Contains(page, "Walled estate") || strings.Contains(page, string(secret.ID)) || strings.Contains(page, "Matter id") {
		t.Fatalf("staff saw the walled matter or a typed id field:\n%s", page)
	}
	if page := getHTML(t, svc, attorney, "/practice/notes"); !strings.Contains(page, "Walled estate</option>") {
		t.Fatal("the attorney on the wall can't pick the walled matter")
	}
	page = getHTML(t, svc, staff, "/practice/notes?matter="+string(open.ID))
	if !strings.Contains(page, `<option value="`+string(open.ID)+`" selected>`) {
		t.Fatal("the filtered matter isn't selected")
	}
}
