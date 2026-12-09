package compose

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestUIMySettingsFollowsFirmReminders: saving My settings with the reminder boxes
// left at the firm's days keeps following the firm; other days, blank included,
// are the person's own.
func TestUIMySettingsFollowsFirmReminders(t *testing.T) {
	e := newEnv(t)
	days := func() (string, string) {
		ms := e.staff.must(http.StatusOK, "GET", "/api/v1/me/settings", nil)
		return fmt.Sprint(ms.json["event_reminder_offsets_days"]), fmt.Sprint(ms.json["deadline_reminder_offsets_days"])
	}
	save := func(event, deadline string) {
		t.Helper()
		v := url.Values{"mode": {"firm"}, "text_size": {"firm"}, "event_reminders": {event}, "deadline_reminders": {deadline}}
		if loc := e.staff.form("/me/settings", v).loc; strings.Contains(loc, "error=") {
			t.Fatalf("save refused: %s", loc)
		}
	}
	page := e.staff.must(http.StatusOK, "GET", "/me/settings", nil).body
	if !strings.Contains(page, "Following the firm's setting") || !strings.Contains(page, "They follow the firm's setting.") {
		i := strings.Index(page, "<h2>Reminders")
		t.Fatalf("page doesn't say it follows the firm: %.1500s", page[max(i, 0):])
	}
	// Saved as shown, with the firm's days in the boxes and in another order.
	save("1", "1, 7")
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/calendar.event_reminder_days", map[string]any{"value": 3})
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/calendar.deadline_reminder_days", map[string]any{"value": "10,2"})
	if ev, dl := days(); ev != "[3]" || dl != "[10 2]" {
		t.Fatalf("after saving the firm's days: event %s, deadline %s", ev, dl)
	}
	// Other days are the person's own and survive a firm change.
	save("2", "10, 2")
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/calendar.event_reminder_days", map[string]any{"value": 4})
	if ev, dl := days(); ev != "[2]" || dl != "[10 2]" {
		t.Fatalf("own event days: event %s, deadline %s", ev, dl)
	}
	page = e.staff.must(http.StatusOK, "GET", "/me/settings", nil).body
	if !strings.Contains(page, "Your own setting; the firm's is 4.") || !strings.Contains(page, "They follow the firm's setting.") {
		t.Fatalf("page doesn't show the own setting: %.3000s", page)
	}
	// Blank means no reminders, kept through a firm change.
	save("", "10, 2")
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/calendar.event_reminder_days", map[string]any{"value": 5})
	if ev, _ := days(); ev != "[]" {
		t.Fatalf("blank event days: %s", ev)
	}
	// Entering the firm's days follows the firm again.
	save("5", "10, 2")
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/calendar.event_reminder_days", map[string]any{"value": 6})
	if ev, _ := days(); ev != "[6]" {
		t.Fatalf("back to the firm: %s", ev)
	}
}
