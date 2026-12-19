package calendar

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A court date marked superseded stays on the calendar as the record of what was set,
// but it sends no reminder and holds no time on anyone's available dates.
func TestSupersededCourtDateSendsNoReminder(t *testing.T) {
	f := newFixture(t)
	old := f.event(f.staff, EventInput{Title: "Hearing", Kind: KindCourtDate, StartsAt: at(t, "2026-11-11 09:00"), EndsAt: at(t, "2026-11-11 10:00"),
		Notes: "Proposed from a court document.\n" + SupersededPrefix + "this hearing is now set for 2026-12-01.", Attendees: []domain.ID{f.staff.UserID}})
	live := f.event(f.staff, EventInput{Title: "Mediation", Kind: KindOther, StartsAt: at(t, "2026-11-11 13:00"), EndsAt: at(t, "2026-11-11 14:00"), Attendees: []domain.ID{f.staff.UserID}})
	if !old.Superseded() || live.Superseded() {
		t.Fatalf("superseded marks: old %v live %v", old.Superseded(), live.Superseded())
	}
	if _, err := f.svc.RunReminders(f.ctx); err != nil {
		t.Fatal(err)
	}
	ns := mustNotices(t, f, f.staff)
	if countKind(ns, old.ID) != 0 || countKind(ns, live.ID) != 1 {
		t.Fatalf("notices %+v", ns)
	}
}
