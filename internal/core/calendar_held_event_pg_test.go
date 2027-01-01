package core

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A module's row points at an event, as Intake's booking does, and that link is
// ON DELETE RESTRICT. Staff can still delete the event, in Togavsu or in the outside
// calendar: it leaves every calendar read and the outside calendar, the module keeps its
// row, later reads of the outside calendar go on, and the event can be put back.
func TestDeleteEventAModulePointsAt(t *testing.T) { forEachBackend(t, testDeleteEventAModulePointsAt) }

func testDeleteEventAModulePointsAt(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	super := s.superuser()
	if _, err := super.Exec(`CREATE SCHEMA sample_booking;
CREATE TABLE sample_booking.bookings (calendar_event_id TEXT NOT NULL REFERENCES core.calendar_events (id) ON DELETE RESTRICT)`); err != nil {
		t.Fatal(err)
	}
	matter, _ := s.matter("Sample v. Placeholder", "avery@example.test", nil)
	book := func(title string, day int) string {
		id := s.event(s.staff, map[string]any{"title": title, "kind": "client_meeting", "matter_id": matter,
			"starts_at": s.at(day, 15), "ends_at": s.at(day, 16), "attendee_user_ids": []string{s.attyID}})
		if _, err := super.Exec(`INSERT INTO sample_booking.bookings VALUES ($1)`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	listed := func(id string) bool {
		for _, v := range s.staff.must(http.StatusOK, "GET", "/api/v1/calendar-events?matter_id="+matter, nil).json["data"].([]any) {
			if v.(map[string]any)["id"] == id {
				return true
			}
		}
		return false
	}
	gone := func(id, how string) {
		t.Helper()
		s.staff.must(http.StatusNotFound, "GET", "/api/v1/calendar-events/"+id, nil)
		if listed(id) {
			t.Fatalf("%s: the calendar still lists the event", how)
		}
		if _, ok := s.b.find(s.firmCal, id); ok {
			t.Fatalf("%s: %s still has the event", how, b.label())
		}
		if n := s.count(`SELECT COUNT(*) FROM calendar_events WHERE id = '` + id + `' AND deleted_at > 0`); n != 1 {
			t.Fatalf("%s: %d rows kept for the module", how, n)
		}
		if got, err := s.app.deletedPages(t.Context(), []string{"/calendar/events/" + id}); err != nil || !got["/calendar/events/"+id] {
			t.Fatalf("%s: the audit log still links the event: %v %v", how, got, err)
		}
		if res := s.staff.do("PATCH", "/api/v1/calendar-events/"+id, map[string]any{"title": "Back again"}); res.code != http.StatusNotFound {
			t.Fatalf("%s: an edit answered %d", how, res.code)
		}
		if res := s.staff.do("DELETE", "/api/v1/calendar-events/"+id, nil); res.code != http.StatusNotFound {
			t.Fatalf("%s: a second delete answered %d", how, res.code)
		}
	}

	here := book("Consultation with Avery Sample", 5)
	s.staff.must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+here, nil)
	gone(here, "deleted in Togavsu")

	outside := book("Consultation with Jamie Sample", 6)
	s.b.outsideDelete(s.firmCal, s.remote(s.firmCal, outside).ID, "riley@firm.example")
	if pull := s.sync(s.admin, s.firm); pull["removed"] != float64(1) {
		t.Fatalf("the pull answered %v", pull)
	}
	gone(outside, "deleted outside")
	// The next read goes on past it.
	later := s.event(s.staff, map[string]any{"title": "Later call", "kind": "client_meeting", "starts_at": s.at(7, 15), "ends_at": s.at(7, 16)})
	s.b.outsideDelete(s.firmCal, s.remote(s.firmCal, later).ID, "riley@firm.example")
	if pull := s.sync(s.admin, s.firm); pull["removed"] != float64(1) {
		t.Fatalf("the next pull answered %v", pull)
	}

	back := s.staff.must(http.StatusOK, "POST", "/api/v1/calendar/deleted-events/"+outside+"/restore", map[string]any{}).json
	if back["id"] != outside || back["matter_id"] != matter || !listed(outside) {
		t.Fatalf("restored %v", back)
	}
	s.remote(s.firmCal, outside)
	if row, err := s.app.Calendar.StoredEvent(t.Context(), domain.ID(outside)); err != nil || len(row.Attendees) != 1 {
		t.Fatalf("restored attendees %v %v", row.Attendees, err)
	}
}
