package practice

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The matter page shows billing's logged time, and no tile at all to a viewer who may not
// read billing.
func TestMatterPageTimeTile(t *testing.T) {
	ctx := context.Background()
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Ada Admin")
	area := makeArea(t, svc, admin, "Probate")
	matter := makeMatter(t, svc, admin, area, "Time tile matter", admin.UserID)
	path := "/practice/matters/" + string(matter.ID)
	if page := getHTML(t, svc, admin, path); strings.Contains(page, "Time logged") {
		t.Fatal("a tile with no billing connected")
	}
	svc.SetMatterTime(func(_ context.Context, p domain.Principal, id domain.ID) (string, int, error) {
		if p.UserID != admin.UserID || id != matter.ID {
			t.Errorf("read time for %s on %s", p.UserID, id)
		}
		return "1.25", 3, nil
	})
	if page := getHTML(t, svc, admin, path); !strings.Contains(page, `<span class="value">1.25 h</span><span class="sub">3 entries</span>`) {
		t.Fatalf("no logged time:\n%s", page)
	}
	for _, denied := range []error{domain.Forbidden("billing"), domain.NotFound("matter")} {
		svc.SetMatterTime(func(context.Context, domain.Principal, domain.ID) (string, int, error) { return "0.00", 0, denied })
		page := getHTML(t, svc, admin, path)
		if strings.Contains(page, "Time logged") || !strings.Contains(page, "Days open") {
			t.Fatalf("a viewer without billing access sees a time tile:\n%s", page)
		}
	}
	if view, err := svc.GetMatter(ctx, admin, matter.ID); err != nil || view.Glance.HasTime {
		t.Fatalf("GetMatter reads billing: %+v %v", view.Glance, err)
	}
}
