package practice

import (
	"context"
	"strings"
	"testing"
	"time"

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

// A matter's number, dates and day counts, and the notes date filter, use the firm's
// calendar day. At 9 PM on New Year's Eve in Chicago it is already next year in UTC.
func TestMatterAndNoteDatesUseTheFirmDay(t *testing.T) {
	ctx := context.Background()
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Abe Admin")
	area := makeArea(t, svc, admin, "Probate")
	if _, err := svc.settings.Set(ctx, "firm.time_zone", "America/Chicago", admin); err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC) }
	const day = "2026-12-31"
	matter := makeMatter(t, svc, admin, area, "Estate of Eve", "")
	if matter.OpenedOn != day || !strings.HasPrefix(matter.Number, "2026-") {
		t.Fatalf("opened %s with number %s, want %s and a 2026 number", matter.OpenedOn, matter.Number, day)
	}
	older, err := svc.CreateMatter(ctx, admin, MatterInput{Name: "Estate of Yesterday", PracticeAreaID: area, BillingType: BillingHourly, OpenedOn: "2026-12-30"})
	if err != nil {
		t.Fatal(err)
	}
	if view, err := svc.GetMatter(ctx, admin, older.ID); err != nil || view.Glance.DaysOpen != 1 {
		t.Fatalf("days open = %d, %v; want 1", view.Glance.DaysOpen, err)
	}
	if _, err := svc.CreateNote(ctx, admin, NoteInput{MatterID: matter.ID, Title: "Evening call", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		filter NoteFilter
		want   int
	}{{NoteFilter{From: day, To: day}, 1}, {NoteFilter{From: "2027-01-01"}, 0}} {
		if notes, _, err := svc.ListNotes(ctx, admin, f.filter); err != nil || len(notes) != f.want {
			t.Fatalf("notes %+v: %d, %v; want %d", f.filter, len(notes), err, f.want)
		}
	}
	closed, _, err := svc.CloseMatter(ctx, admin, matter.ID, CloseInput{Reason: "Done"})
	if err != nil || closed.ClosedOn != day {
		t.Fatalf("closed on %s, %v; want %s", closed.ClosedOn, err, day)
	}
}
