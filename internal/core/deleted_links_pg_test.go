package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A reminder about a deleted event or deadline, and an audit row about a deleted record,
// show their text with no link to a page that is gone.
func TestDeletedRecordsAreNotLinkedPG(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Rivera Dissolution", "", nil)
	event := func(title string) string {
		return str(t, d.admin.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": title, "kind": "other",
			"starts_at": "2031-03-10T15:00:00Z", "ends_at": "2031-03-10T16:00:00Z", "attendee_user_ids": []string{d.adminID}}).json, "id")
	}
	deadline := func(title string) string {
		return str(t, d.admin.must(http.StatusCreated, "POST", "/api/v1/deadlines", map[string]any{"title": title, "matter_id": matter, "due_on": "2031-03-10", "responsible_user_id": d.adminID}).json, "id")
	}
	kept, goneEvent := event("Kept hearing"), event("Gone hearing")
	keptDue, goneDue := deadline("Kept answer"), deadline("Gone answer")
	for title, record := range map[string][2]string{
		"Kept hearing soon": {"/calendar/events/", kept}, "Gone hearing soon": {"/calendar/events/", goneEvent},
		"Kept answer due": {"/calendar/deadlines/", keptDue}, "Gone answer due": {"/calendar/deadlines/", goneDue},
	} {
		if err := d.app.Calendar.Notify(context.Background(), domain.ID(d.adminID), title, "Reminder", record[0]+record[1], "", domain.ID(record[1])); err != nil {
			t.Fatal(err)
		}
	}
	d.admin.must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+goneEvent, nil)
	d.admin.must(http.StatusNoContent, "DELETE", "/api/v1/deadlines/"+goneDue, nil)

	page := d.admin.must(http.StatusOK, "GET", "/calendar", nil).body
	for want, n := range map[string]int{
		`<a href="/calendar/events/` + kept + `">Kept hearing soon</a>`: 1, `<a href="/calendar/deadlines/` + keptDue + `">Kept answer due</a>`: 1,
		"Gone hearing soon": 1, "Gone answer due": 1, "Gone hearing soon</a>": 0, "Gone answer due</a>": 0,
	} {
		if strings.Count(page, want) != n {
			t.Errorf("%q shows %d times, want %d:\n%s", want, strings.Count(page, want), n, page)
		}
	}

	for id, linked := range map[string]bool{kept: true, goneEvent: false, keptDue: true, goneDue: false} {
		body := d.admin.must(http.StatusOK, "GET", "/admin?tab=system&audit_record="+id, nil).body
		if !strings.Contains(body, "<td>"+id+"</td>") && !linked || strings.Contains(body, `/`+id+`">`+id+`</a>`) != linked {
			t.Errorf("audit rows of %s: linked should be %v:\n%s", id, linked, body)
		}
	}
	// A file emptied from the trash has no page either.
	file := str(t, d.upload(d.admin, matter, "gone.txt", "text/plain", []byte("synthetic"), nil), "id")
	d.admin.must(http.StatusOK, "POST", "/api/v1/files/"+file+"/trash", nil)
	d.admin.must(http.StatusNoContent, "POST", "/api/v1/files/"+file+"/purge", map[string]any{"confirm_name": "gone.txt"})
	if body := d.admin.must(http.StatusOK, "GET", "/admin?tab=system&audit_record="+file, nil).body; strings.Contains(body, `href="/files/`+file) || !strings.Contains(body, file) {
		t.Errorf("the purged file is linked:\n%s", body)
	}
}
