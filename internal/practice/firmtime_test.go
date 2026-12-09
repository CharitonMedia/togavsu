package practice

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The activity feed and a contact's edit history show times in the firm's zone.
func TestActivityAndContactHistoryInFirmZone(t *testing.T) {
	ctx := context.Background()
	svc, db := newSvc(t) // the clock is 15:00 UTC on 2026-06-15
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Abe Admin")
	c, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, GivenName: "Zoe", FamilyName: "Zone"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateContact(ctx, admin, c.ID, ContactInput{Kind: KindPerson, GivenName: "Zoe", FamilyName: "Zoned"}); err != nil {
		t.Fatal(err)
	}
	check := func(clock, day string) {
		t.Helper()
		if feed := getHTML(t, svc, admin, "/practice/activity"); !strings.Contains(feed, "<time>"+clock+"</time>") {
			t.Fatalf("activity feed should show %s: %s", clock, feed)
		}
		if page := getHTML(t, svc, admin, "/practice/contacts/"+string(c.ID)); !strings.Contains(page, "<td>"+day+" "+clock+"</td>") {
			t.Fatalf("contact history should show %s %s: %s", day, clock, page)
		}
	}
	check("15:00", "2026-06-15")
	if _, err := svc.settings.Set(ctx, "firm.time_zone", "America/Chicago", admin); err != nil {
		t.Fatal(err)
	}
	check("10:00", "2026-06-15")
}
