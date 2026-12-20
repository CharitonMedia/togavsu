package google_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/google"
	"github.com/CharitonMedia/togavsu/internal/calsync/google/googlefake"
)

func TestListCalendarsNeedsSharedCalendarAddedAndPages(t *testing.T) {
	e := newEnv(t)
	cals, err := e.c.ListCalendars(ctx)
	if err != nil || len(cals) != 0 {
		t.Fatalf("shared calendar listed before calendarList.insert: %+v %v", cals, err)
	}
	if _, err := e.c.AddCalendar(ctx, riley); !errors.Is(err, google.ErrNotFound) {
		t.Fatalf("calendar not shared: err = %v", err)
	}
	added, err := e.c.AddCalendar(ctx, firmCal)
	if err != nil || added.ID != firmCal || !added.Writable() || added.Name() != "Example Law LLC" {
		t.Fatalf("added = %+v %v", added, err)
	}
	for _, id := range []string{"a-docket@group.calendar.google.com", "b-reader@group.calendar.google.com"} {
		e.fake.AddCalendar(id, id, zone, jordan)
		e.fake.Share(id, saEmail, "reader")
		if _, err := e.c.AddCalendar(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	e.fake.SetPageSize(1)
	cals, err = e.c.ListCalendars(ctx)
	if err != nil || len(cals) != 3 {
		t.Fatalf("paged list = %+v %v", cals, err)
	}
	pages := 0
	for _, r := range e.fake.Requests() {
		if r.Op == "calendarList.list" && r.Query.Get("pageToken") != "" {
			pages++
		}
	}
	if pages != 2 {
		t.Fatalf("follow-up pages = %d", pages)
	}
	got, err := e.c.GetCalendar(ctx, "b-reader@group.calendar.google.com")
	if err != nil || got.Writable() || got.AccessRole != "reader" {
		t.Fatalf("reader calendar = %+v %v", got, err)
	}
}

// CAL-01, CAL-03 and PRD 6.4: insert carries the private Togavsu id; delete treats 404 and 410 as success.
func TestInsertGetPatchDeleteWithTogavsuID(t *testing.T) {
	e := newEnv(t)
	ev := timed("Hearing: Sample v. Placeholder", start, 60)
	ev.Description = "Matter 2026-0001"
	ev.Location = "Testcounty Courthouse"
	ev.ID = google.EventIDFor("evt-0001")
	ev.SetTogavsuID("evt-0001")
	ev.Attendees = []google.Attendee{{Email: "avery.sample@example.test"}}
	made, err := e.c.InsertEvent(ctx, firmCal, ev)
	if err != nil {
		t.Fatal(err)
	}
	if made.ID != ev.ID || made.TogavsuID() != "evt-0001" || made.ETag == "" || made.Updated == "" {
		t.Fatalf("made = %+v", made)
	}
	ins := lastRequest(t, e.fake, "events.insert")
	if ins.Query.Get("sendUpdates") != "none" || strings.Contains(string(ins.Body), "attendees") || strings.Contains(string(ins.Body), "avery") {
		t.Fatalf("insert could invite someone: %s %v", ins.Body, ins.Query)
	}
	var body map[string]any
	_ = json.Unmarshal(ins.Body, &body)
	if body["extendedProperties"].(map[string]any)["private"].(map[string]any)[google.TogavsuIDProperty] != "evt-0001" {
		t.Fatalf("private property missing: %s", ins.Body)
	}

	// Sending the same insert again is caught by the id.
	if _, err := e.c.InsertEvent(ctx, firmCal, ev); !errors.Is(err, google.ErrConflict) {
		t.Fatalf("second insert err = %v", err)
	}

	got, err := e.c.GetEvent(ctx, firmCal, made.ID)
	if err != nil || got.TogavsuID() != "evt-0001" || got.Location != "Testcounty Courthouse" {
		t.Fatalf("got = %+v %v", got, err)
	}
	when, err := got.Start.Time()
	if err != nil || !when.Equal(start) {
		t.Fatalf("start = %v %v", when, err)
	}

	// A patch that lowers the detail level clears notes and location in Google.
	moved := start.Add(2 * time.Hour)
	e.fake.Advance(time.Minute)
	patched, err := e.c.PatchEvent(ctx, firmCal, made.ID, google.Event{Summary: "Busy", Start: google.At(moved), End: google.At(moved.Add(time.Hour))}, made.ETag)
	if err != nil {
		t.Fatal(err)
	}
	if patched.Summary != "Busy" || patched.Description != "" || patched.Location != "" || patched.TogavsuID() != "evt-0001" {
		t.Fatalf("patched = %+v", patched)
	}
	if patched.Start.DateTime != moved.Format(time.RFC3339) || lastRequest(t, e.fake, "events.patch").Query.Get("sendUpdates") != "none" {
		t.Fatalf("patch start = %v", patched.Start)
	}
	pu, _ := patched.UpdatedTime()
	mu, _ := made.UpdatedTime()
	if !pu.After(mu) {
		t.Fatalf("updated did not move: %v -> %v", mu, pu)
	}
	// A patch based on an old etag is refused.
	if _, err := e.c.PatchEvent(ctx, firmCal, made.ID, google.Event{Summary: "Stale"}, made.ETag); !errors.Is(err, google.ErrPrecondition) {
		t.Fatalf("stale patch err = %v", err)
	}

	if err := e.c.DeleteEvent(ctx, firmCal, made.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.c.DeleteEvent(ctx, firmCal, made.ID); err != nil {
		t.Fatalf("410 on second delete not success: %v", err)
	}
	if err := e.c.DeleteEvent(ctx, firmCal, "unknownevent1"); err != nil {
		t.Fatalf("404 on delete not success: %v", err)
	}
	if n := e.fake.Count("events.delete"); n != 3 {
		t.Fatalf("deletes = %d", n)
	}
	gone, err := e.c.GetEvent(ctx, firmCal, made.ID)
	if err != nil || !gone.Cancelled() {
		t.Fatalf("deleted event = %+v %v", gone, err)
	}
	if _, err := e.c.GetEvent(ctx, firmCal, "unknownevent1"); !errors.Is(err, google.ErrNotFound) {
		t.Fatalf("get unknown err = %v", err)
	}

	// CAL-07: a protected event deleted in Google is written back out under the same id,
	// with the content Togavsu sends and the Togavsu id it carried before the delete.
	back := timed("Hearing: Sample v. Placeholder", start, 60)
	back.Description = "Matter 2026-0001"
	back.Location = "Testcounty Courthouse"
	restored, err := e.c.RestoreEvent(ctx, firmCal, made.ID, back)
	if err != nil || restored.Cancelled() || restored.Status != "confirmed" || restored.ID != made.ID {
		t.Fatalf("restored = %+v %v", restored, err)
	}
	if restored.TogavsuID() != "evt-0001" || restored.Summary != back.Summary || restored.Description != back.Description || restored.Location != back.Location {
		t.Fatalf("restored content = %+v", restored)
	}
	if restored.Start.DateTime != start.Format(time.RFC3339) || restored.End.DateTime != start.Add(time.Hour).Format(time.RFC3339) {
		t.Fatalf("restored times = %+v %+v", restored.Start, restored.End)
	}
	if stored, ok := e.fake.Event(firmCal, made.ID); !ok || stored.Status != "confirmed" || stored.Summary != back.Summary || stored.ExtendedProperties.Private[google.TogavsuIDProperty] != "evt-0001" {
		t.Fatalf("stored after restore = %+v", stored)
	}
	if found, err := e.c.FindByTogavsuID(ctx, firmCal, "evt-0001"); err != nil || len(found) != 1 || found[0].ID != made.ID {
		t.Fatalf("restored event not found by its Togavsu id: %+v %v", found, err)
	}
}

// CAL-07: when Google refuses the restore, the caller gets the refusal and the event stays
// deleted; an id Google no longer has is ErrNotFound and nothing is made in its place.
func TestRestoreEventFailures(t *testing.T) {
	e := newEnv(t)
	ev := timed("Hearing: Sample v. Placeholder", start, 60)
	ev.ID = google.EventIDFor("evt-0004")
	ev.SetTogavsuID("evt-0004")
	made, err := e.c.InsertEvent(ctx, firmCal, ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.fake.RemoveEvent(firmCal, made.ID); err != nil {
		t.Fatal(err)
	}

	// Google turns the patch down for access.
	e.fake.Fail("events.patch", 403, "requiredAccessLevel", "You need to have writer access to this calendar.")
	_, err = e.c.RestoreEvent(ctx, firmCal, made.ID, ev)
	var ge *google.Error
	if kindOf(t, err) != google.KindForbidden || !errors.As(err, &ge) || ge.Op != "events.patch" || ge.HTTPStatus != 403 || ge.Reason != "requiredAccessLevel" {
		t.Fatalf("restore 403 err = %+v", err)
	}
	if !strings.Contains(err.Error(), saEmail) || !strings.Contains(err.Error(), "Google said: You need to have writer access") {
		t.Fatalf("restore 403 message = %q", err)
	}
	if got, _ := e.fake.Event(firmCal, made.ID); got.Status != "cancelled" {
		t.Fatalf("refused restore brought the event back: %+v", got)
	}

	// The same refusal from Google's own access check, on a calendar shared read-only.
	const docket = "readonly@group.calendar.google.com"
	e.fake.AddCalendar(docket, "Docket", zone, jordan)
	e.fake.Share(docket, saEmail, "reader")
	gone, err := e.fake.PutEvent(docket, fakeTimed("Docket call", start, 30), jordan)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.fake.RemoveEvent(docket, gone.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.c.RestoreEvent(ctx, docket, gone.ID, timed("Docket call", start, 30))
	if kindOf(t, err) != google.KindForbidden || !errors.As(err, &ge) || ge.Reason != "requiredAccessLevel" {
		t.Fatalf("reader restore err = %+v", err)
	}
	if got, _ := e.fake.Event(docket, gone.ID); got.Status != "cancelled" {
		t.Fatalf("reader restore brought the event back: %+v", got)
	}

	// An id Google no longer has.
	_, err = e.c.RestoreEvent(ctx, firmCal, "unknownevent1", ev)
	if !errors.Is(err, google.ErrNotFound) || !errors.As(err, &ge) || ge.HTTPStatus != 404 || ge.Reason != "notFound" {
		t.Fatalf("restore unknown err = %+v", err)
	}
	if _, ok := e.fake.Event(firmCal, "unknownevent1"); ok {
		t.Fatal("restore of an unknown id made an event")
	}
	if n := e.fake.Count("events.insert"); n != 1 {
		t.Fatalf("restore fell back to insert: %d inserts", n)
	}
}

// GetCalendar answers ErrNotFound for a calendar shared with the account but not yet in its
// list, one never shared with it, and one that doesn't exist.
func TestGetCalendarMissingOrNotSharedIsNotFound(t *testing.T) {
	e := newEnv(t)
	for name, id := range map[string]string{
		"shared, not added": firmCal,
		"not shared":        riley,
		"no such calendar":  "nosuch@group.calendar.google.com",
	} {
		got, err := e.c.GetCalendar(ctx, id)
		var ge *google.Error
		if !errors.Is(err, google.ErrNotFound) || !errors.As(err, &ge) || ge.Op != "calendarList.get" || ge.HTTPStatus != 404 || ge.Reason != "notFound" || got.ID != "" {
			t.Fatalf("%s: got %+v err %+v", name, got, err)
		}
		if !strings.Contains(err.Error(), "shared with the service account") {
			t.Fatalf("%s: message = %q", name, err)
		}
	}
	// Once added, the shared calendar answers.
	if _, err := e.c.AddCalendar(ctx, firmCal); err != nil {
		t.Fatal(err)
	}
	if got, err := e.c.GetCalendar(ctx, firmCal); err != nil || got.ID != firmCal || !got.Writable() {
		t.Fatalf("added calendar = %+v %v", got, err)
	}
	// A Google failure reaches the caller as its kind.
	e.fake.Fail("calendarList.get", 500, "backendError", "Backend Error")
	if _, err := e.c.GetCalendar(ctx, firmCal); kindOf(t, err) != google.KindServer {
		t.Fatalf("get 500 err = %v", err)
	}
}

// FindByTogavsuID returns the list failure and no events; across pages it gathers every
// copy, including one that only the second page holds.
func TestFindByTogavsuIDFailuresAndPages(t *testing.T) {
	e := newEnv(t)
	e.fake.Fail("events.list", 500, "backendError", "Backend Error")
	if found, err := e.c.FindByTogavsuID(ctx, firmCal, "evt-0003"); kindOf(t, err) != google.KindServer || found != nil {
		t.Fatalf("list 500 = %+v %v", found, err)
	}
	e.fake.FailNetwork("events.list")
	if found, err := e.c.FindByTogavsuID(ctx, firmCal, "evt-0003"); kindOf(t, err) != google.KindNetwork || found != nil {
		t.Fatalf("list network = %+v %v", found, err)
	}
	if found, err := e.c.FindByTogavsuID(ctx, riley, "evt-0003"); !errors.Is(err, google.ErrNotFound) || found != nil {
		t.Fatalf("unshared calendar = %+v %v", found, err)
	}

	// A copy that carries the same Togavsu id comes first, then an outside event, then
	// Togavsu's own insert. One event a page puts Togavsu's copy on the second page.
	copyEv := fakeTimed("Client meeting (copy)", start, 30)
	copyEv.ExtendedProperties = &googlefake.ExtendedProperties{Private: map[string]string{google.TogavsuIDProperty: "evt-0003"}}
	dup, err := e.fake.PutEvent(firmCal, copyEv, jordan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.fake.PutEvent(firmCal, fakeTimed("Lunch", start, 60), jordan); err != nil {
		t.Fatal(err)
	}
	ours := timed("Client meeting", start, 30)
	ours.ID = google.EventIDFor("evt-0003")
	ours.SetTogavsuID("evt-0003")
	if _, err := e.c.InsertEvent(ctx, firmCal, ours); err != nil {
		t.Fatal(err)
	}
	e.fake.SetPageSize(1)
	before := len(e.fake.Requests())
	found, err := e.c.FindByTogavsuID(ctx, firmCal, "evt-0003")
	if err != nil || len(found) != 2 || found[0].ID != dup.ID || found[1].ID != ours.ID {
		t.Fatalf("found = %+v %v", found, err)
	}
	for _, ev := range found {
		if ev.TogavsuID() != "evt-0003" {
			t.Fatalf("found an event without the id: %+v", ev)
		}
	}
	var lists, paged int
	for _, r := range e.fake.Requests()[before:] {
		if r.Op != "events.list" {
			continue
		}
		lists++
		if r.Query.Get("pageToken") != "" {
			paged++
		}
	}
	if lists != 2 || paged != 1 {
		t.Fatalf("lists=%d paged=%d", lists, paged)
	}
}

// CAL-01, CAL-02, CAL-03: the failures the write order and rollback depend on.
func TestRollbackRelevantFailures(t *testing.T) {
	e := newEnv(t)
	ev := timed("Client meeting", start, 30)
	ev.ID = google.EventIDFor("evt-0002")
	ev.SetTogavsuID("evt-0002")

	// Create: Google's answer is lost after it stored the event. The copy can be found by its
	// Togavsu id and deleted, which is the rollback when the database write then fails.
	e.fake.LoseAnswer("events.insert")
	if _, err := e.c.InsertEvent(ctx, firmCal, ev); kindOf(t, err) != google.KindNetwork {
		t.Fatalf("lost insert err = %v", err)
	}
	found, err := e.c.FindByTogavsuID(ctx, firmCal, "evt-0002")
	if err != nil || len(found) != 1 || found[0].ID != ev.ID {
		t.Fatalf("found = %+v %v", found, err)
	}
	if got := lastRequest(t, e.fake, "events.list").Query.Get("privateExtendedProperty"); got != google.TogavsuIDProperty+"=evt-0002" {
		t.Fatalf("filter = %q", got)
	}
	if err := e.c.DeleteEvent(ctx, firmCal, found[0].ID); err != nil {
		t.Fatal(err)
	}
	if left := e.fake.Events(firmCal); len(left) != 0 {
		t.Fatalf("rollback left %+v", left)
	}
	if found, _ := e.c.FindByTogavsuID(ctx, firmCal, "evt-0002"); len(found) != 0 {
		t.Fatalf("deleted copy still found: %+v", found)
	}

	// Update: Google refuses the patch, and the person sees Google's own message.
	other := timed("Call with Avery Sample", start, 30)
	made, err := e.c.InsertEvent(ctx, firmCal, other)
	if err != nil {
		t.Fatal(err)
	}
	e.fake.Fail("events.patch", 400, "invalid", "The specified time range is empty.")
	_, err = e.c.PatchEvent(ctx, firmCal, made.ID, other, "")
	if kindOf(t, err) != google.KindInvalid || !strings.Contains(err.Error(), "Google said: The specified time range is empty.") {
		t.Fatalf("patch err = %q", err)
	}
	e.fake.Fail("events.patch", 403, "requiredAccessLevel", "You need to have writer access to this calendar.")
	_, err = e.c.PatchEvent(ctx, firmCal, made.ID, other, "")
	if kindOf(t, err) != google.KindForbidden || !strings.Contains(err.Error(), saEmail) || !strings.Contains(err.Error(), "Make changes to events") {
		t.Fatalf("forbidden err = %q", err)
	}
	e.fake.FailNetwork("events.patch")
	if _, err = e.c.PatchEvent(ctx, firmCal, made.ID, other, ""); kindOf(t, err) != google.KindNetwork {
		t.Fatalf("network patch err = %v", err)
	}
	if got, _ := e.fake.Event(firmCal, made.ID); got.Sequence != 0 {
		t.Fatalf("failed patches changed the event: %+v", got)
	}

	// Delete: a server error is not success, so the caller keeps the local event.
	e.fake.Fail("events.delete", 500, "backendError", "Backend Error")
	if err := e.c.DeleteEvent(ctx, firmCal, made.ID); kindOf(t, err) != google.KindServer {
		t.Fatalf("delete 500 err = %v", err)
	}
	e.fake.Fail("events.delete", 403, "requiredAccessLevel", "You need to have writer access to this calendar.")
	if err := e.c.DeleteEvent(ctx, firmCal, made.ID); kindOf(t, err) != google.KindForbidden {
		t.Fatalf("delete 403 err = %v", err)
	}
	if len(e.fake.Events(firmCal)) != 1 {
		t.Fatal("failed delete removed the event")
	}

	// Writing to a calendar the account can only read.
	e.fake.AddCalendar("readonly@group.calendar.google.com", "Docket", zone, jordan)
	e.fake.Share("readonly@group.calendar.google.com", saEmail, "reader")
	if _, err := e.c.InsertEvent(ctx, "readonly@group.calendar.google.com", other); kindOf(t, err) != google.KindForbidden {
		t.Fatalf("reader insert err = %v", err)
	}
	if _, err := e.c.InsertEvent(ctx, riley, other); !errors.Is(err, google.ErrNotFound) {
		t.Fatalf("unshared insert err = %v", err)
	}
}

func TestEventTimesAllDayAndIDs(t *testing.T) {
	day := google.OnDate("2026-12-10")
	day.TimeZone = zone
	got, err := day.Time()
	if err != nil || got.Format(time.RFC3339) != "2026-12-10T00:00:00-06:00" {
		t.Fatalf("all-day = %v %v", got, err)
	}
	var missing *google.EventTime
	if _, err := missing.Time(); err == nil {
		t.Fatal("nil time parsed")
	}
	id := google.EventIDFor("0b6f1d2c-3e4f-4a5b-8c9d-aaaaaaaaaaaa")
	if len(id) < 5 || strings.Trim(id, "0123456789abcdefghijklmnopqrstuv") != "" {
		t.Fatalf("id %q is outside Google's alphabet", id)
	}
	if google.EventIDFor("a") == google.EventIDFor("b") {
		t.Fatal("ids collide")
	}
}

func TestListEventsRefusesSyncTokenWithWindow(t *testing.T) {
	e := newEnv(t)
	_, err := e.c.ListEvents(ctx, firmCal, google.ListOptions{SyncToken: "x", TimeMin: start})
	if kindOf(t, err) != google.KindInvalid || e.fake.Count("events.list") != 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestSyncPagesAndIncrementalChanges(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		if _, err := e.fake.PutEvent(firmCal, fakeTimed("Outside "+string(rune('A'+i)), start.Add(time.Duration(i)*time.Hour), 30), jordan); err != nil {
			t.Fatal(err)
		}
	}
	e.fake.SetPageSize(2)
	window := google.SyncRequest{TimeMin: start.AddDate(0, 0, -30), TimeMax: start.AddDate(0, 0, 365)}
	full, err := e.c.Sync(ctx, firmCal, window)
	if err != nil {
		t.Fatal(err)
	}
	if !full.Full || len(full.Events) != 5 || full.NextSyncToken == "" {
		t.Fatalf("full = %+v", full)
	}
	var withPage, withWindow int
	for _, r := range e.fake.Requests() {
		if r.Op != "events.list" {
			continue
		}
		if r.Query.Get("pageToken") != "" {
			withPage++
		}
		if r.Query.Get("timeMin") != "" && r.Query.Get("singleEvents") == "true" && r.Query.Get("pageToken") == "" {
			withWindow++
		}
	}
	if withPage != 2 || withWindow != 1 {
		t.Fatalf("pages=%d window=%d", withPage, withWindow)
	}

	// One page by hand shows Google's tokens.
	page, err := e.c.ListEvents(ctx, firmCal, google.ListOptions{MaxResults: 3, SingleEvents: true})
	if err != nil || len(page.Events) != 3 || page.NextPageToken == "" || page.NextSyncToken != "" {
		t.Fatalf("page = %+v %v", page, err)
	}

	// CAL-05: a time change made in Google comes back with its new time and when. Google
	// names no editor: the creator stays Jordan though Riley moved it, and ChangedBy is empty.
	e.fake.Advance(5 * time.Minute)
	target := full.Events[1]
	if _, err := e.fake.EditEvent(firmCal, target.ID, riley, func(ev *googlefake.Event) {
		ev.Start.DateTime = start.Add(4 * time.Hour).Format(time.RFC3339)
		ev.End.DateTime = start.Add(5 * time.Hour).Format(time.RFC3339)
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.fake.RemoveEvent(firmCal, full.Events[2].ID); err != nil {
		t.Fatal(err)
	}
	inc, err := e.c.Sync(ctx, firmCal, google.SyncRequest{SyncToken: full.NextSyncToken, TimeMin: window.TimeMin, TimeMax: window.TimeMax})
	if err != nil {
		t.Fatal(err)
	}
	if inc.Full || len(inc.Events) != 2 || inc.NextSyncToken == "" || inc.NextSyncToken == full.NextSyncToken {
		t.Fatalf("incremental = %+v", inc)
	}
	changed, deleted := inc.Events[0], inc.Events[1]
	if changed.ID != target.ID || changed.Creator.Email != jordan || changed.ChangedBy() != "" || changed.Start.DateTime != start.Add(4*time.Hour).Format(time.RFC3339) {
		t.Fatalf("changed = %+v", changed)
	}
	if u, _ := changed.UpdatedTime(); !u.Equal(start.Add(5 * time.Minute)) {
		t.Fatalf("updated = %v", changed.Updated)
	}
	if !deleted.Cancelled() || deleted.ID != full.Events[2].ID {
		t.Fatalf("deleted = %+v", deleted)
	}
	for _, r := range e.fake.Requests() {
		if r.Op == "events.list" && r.Query.Get("syncToken") != "" && (r.Query.Has("timeMin") || r.Query.Has("timeMax")) {
			t.Fatal("window sent with a sync token")
		}
	}
	again, err := e.c.Sync(ctx, firmCal, google.SyncRequest{SyncToken: inc.NextSyncToken})
	if err != nil || len(again.Events) != 0 {
		t.Fatalf("nothing changed, got %+v %v", again, err)
	}
}

func TestExpiredSyncTokenIsFullSyncRequired(t *testing.T) {
	e := newEnv(t)
	if _, err := e.fake.PutEvent(firmCal, fakeTimed("Outside", start, 30), jordan); err != nil {
		t.Fatal(err)
	}
	full, err := e.c.Sync(ctx, firmCal, google.SyncRequest{TimeMin: start.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	e.fake.ExpireSyncTokens(firmCal)
	_, err = e.c.Sync(ctx, firmCal, google.SyncRequest{SyncToken: full.NextSyncToken})
	if !errors.Is(err, google.ErrFullSyncRequired) || kindOf(t, err) != google.KindFullSync {
		t.Fatalf("err = %v", err)
	}
	if errors.Is(err, google.ErrGone) || errors.Is(err, google.ErrNotFound) {
		t.Fatal("full sync error matches the wrong sentinel")
	}
	var ge *google.Error
	if !errors.As(err, &ge) || ge.HTTPStatus != 410 || ge.Reason != "fullSyncRequired" || !strings.Contains(ge.Plain(), "from the start") {
		t.Fatalf("error = %+v", ge)
	}
	again, err := e.c.Sync(ctx, firmCal, google.SyncRequest{TimeMin: start.Add(-time.Hour)})
	if err != nil || len(again.Events) != 1 || again.NextSyncToken == "" {
		t.Fatalf("resync = %+v %v", again, err)
	}
	// The token from the full re-read works at once, with nothing changed in between.
	none, err := e.c.Sync(ctx, firmCal, google.SyncRequest{SyncToken: again.NextSyncToken})
	if err != nil || len(none.Events) != 0 || none.NextSyncToken == "" {
		t.Fatalf("incremental after resync = %+v %v", none, err)
	}
	// A 410 on a later page is the same signal.
	e.fake.SetPageSize(1)
	if _, err := e.fake.PutEvent(firmCal, fakeTimed("Second", start, 30), jordan); err != nil {
		t.Fatal(err)
	}
	e.fake.Fail("events.list", 410, "fullSyncRequired", "Sync token is no longer valid, a full sync is required.")
	if _, err := e.c.Sync(ctx, firmCal, google.SyncRequest{SyncToken: again.NextSyncToken}); !errors.Is(err, google.ErrFullSyncRequired) {
		t.Fatalf("err = %v", err)
	}
}

// CAL-11: a recurring series made outside comes in as its single events inside the window only.
func TestRecurringSeriesExpandsInsideWindowOnly(t *testing.T) {
	e := newEnv(t)
	series := fakeTimed("Weekly staff meeting", start.AddDate(0, 0, -70), 60)
	series.Recurrence = []string{"RRULE:FREQ=WEEKLY;COUNT=80"}
	master, err := e.fake.PutEvent(riley, series, riley)
	if err != nil {
		t.Fatal(err)
	}
	e.fake.AllowDelegation(saEmail)
	c := e.c.As(riley)
	tmin, tmax := start.AddDate(0, 0, -30), start.AddDate(0, 0, 365)
	full, err := c.Sync(ctx, riley, google.SyncRequest{TimeMin: tmin, TimeMax: tmax})
	if err != nil {
		t.Fatal(err)
	}
	// Starts at -70+7k days for k = 0..79; inside [-30, 365) are k = 6..62, 57 instances.
	if len(full.Events) != 57 {
		t.Fatalf("instances = %d", len(full.Events))
	}
	for _, ev := range full.Events {
		at, _ := ev.Start.Time()
		if ev.RecurringEventID != master.ID || len(ev.Recurrence) != 0 || at.Before(tmin.Add(-time.Hour)) || !at.Before(tmax) {
			t.Fatalf("instance = %+v", ev)
		}
		if ev.OriginalStartTime == nil || ev.OriginalStartTime.DateTime != ev.Start.DateTime {
			t.Fatalf("original start = %+v", ev.OriginalStartTime)
		}
	}
	// The series changes outside: the incremental sync returns instances inside the window only.
	if _, err := e.fake.EditEvent(riley, master.ID, riley, func(ev *googlefake.Event) { ev.Summary = "Staff meeting" }); err != nil {
		t.Fatal(err)
	}
	inc, err := c.Sync(ctx, riley, google.SyncRequest{SyncToken: full.NextSyncToken, TimeMin: tmin, TimeMax: tmax})
	if err != nil {
		t.Fatal(err)
	}
	if len(inc.Events) != 57 || inc.Events[0].Summary != "Staff meeting" {
		t.Fatalf("incremental instances = %d", len(inc.Events))
	}
	for _, r := range e.fake.Requests() {
		if r.Op == "events.list" && r.Query.Get("singleEvents") != "true" {
			t.Fatalf("sync without singleEvents: %v", r.Query)
		}
	}
}

func fakeTimed(summary string, at time.Time, minutes int) googlefake.Event {
	return googlefake.Event{Summary: summary, Start: &googlefake.EventTime{DateTime: at.Format(time.RFC3339)}, End: &googlefake.EventTime{DateTime: at.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339)}}
}

func lastRequest(t *testing.T, f *googlefake.Server, op string) googlefake.Request {
	t.Helper()
	reqs := f.Requests()
	for i := len(reqs) - 1; i >= 0; i-- {
		if reqs[i].Op == op {
			return reqs[i]
		}
	}
	t.Fatalf("no %s request", op)
	return googlefake.Request{}
}

// A patch that turns an all-day deadline into a timed event clears the date, and back.
func TestPatchSwitchesBetweenAllDayAndTimed(t *testing.T) {
	e := newEnv(t)
	made, err := e.c.InsertEvent(ctx, firmCal, google.Event{Summary: "Deadline", Start: google.OnDate("2026-12-10"), End: google.OnDate("2026-12-11")})
	if err != nil {
		t.Fatal(err)
	}
	timedEv, err := e.c.PatchEvent(ctx, firmCal, made.ID, timed("Deadline", start, 30), "")
	if err != nil || timedEv.Start.Date != "" || timedEv.Start.DateTime == "" || timedEv.End.Date != "" {
		t.Fatalf("timed = %+v %+v %v", timedEv.Start, timedEv.End, err)
	}
	if body := string(lastRequest(t, e.fake, "events.patch").Body); !strings.Contains(body, `"date":null`) {
		t.Fatalf("patch body does not clear the date: %s", body)
	}
	back, err := e.c.PatchEvent(ctx, firmCal, made.ID, google.Event{Summary: "Deadline", Start: google.OnDate("2026-12-11"), End: google.OnDate("2026-12-12")}, "")
	if err != nil || back.Start.DateTime != "" || back.Start.Date != "2026-12-11" {
		t.Fatalf("all-day again = %+v %v", back.Start, err)
	}
}

// PRD 6.5: a Togavsu event moved far outside the window in Google still comes back; an
// outside-only event beyond the window is set apart, not lost.
func TestIncrementalSyncKeepsMovesOutsideTheWindow(t *testing.T) {
	e := newEnv(t)
	ours := timed("Hearing", start, 60)
	ours.ID = google.EventIDFor("evt-0009")
	ours.SetTogavsuID("evt-0009")
	if _, err := e.c.InsertEvent(ctx, firmCal, ours); err != nil {
		t.Fatal(err)
	}
	tmin, tmax := start.AddDate(0, 0, -30), start.AddDate(0, 0, 365)
	full, err := e.c.Sync(ctx, firmCal, google.SyncRequest{TimeMin: tmin, TimeMax: tmax})
	if err != nil || len(full.Events) != 1 {
		t.Fatalf("full = %+v %v", full, err)
	}
	far := start.AddDate(0, 0, 400)
	if _, err := e.fake.EditEvent(firmCal, ours.ID, riley, func(ev *googlefake.Event) {
		ev.Start.DateTime, ev.End.DateTime = far.Format(time.RFC3339), far.Add(time.Hour).Format(time.RFC3339)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.fake.PutEvent(firmCal, fakeTimed("Retreat", far, 60), jordan); err != nil {
		t.Fatal(err)
	}
	inc, err := e.c.Sync(ctx, firmCal, google.SyncRequest{SyncToken: full.NextSyncToken, TimeMin: tmin, TimeMax: tmax})
	if err != nil {
		t.Fatal(err)
	}
	if len(inc.Events) != 1 || inc.Events[0].TogavsuID() != "evt-0009" || len(inc.Outside) != 1 || inc.Outside[0].Summary != "Retreat" {
		t.Fatalf("events=%+v outside=%+v", inc.Events, inc.Outside)
	}
}

func TestAny410OnListMeansFullSync(t *testing.T) {
	e := newEnv(t)
	e.fake.Fail("events.list", 410, "", "Gone")
	if _, err := e.c.Sync(ctx, firmCal, google.SyncRequest{SyncToken: "old"}); !errors.Is(err, google.ErrFullSyncRequired) {
		t.Fatalf("err = %v", err)
	}
}

func TestAllDayWindowUsesCalendarZone(t *testing.T) {
	d := google.OnDate("2026-12-10")
	got, err := d.TimeIn(zone)
	if err != nil || got.Format(time.RFC3339) != "2026-12-10T00:00:00-06:00" {
		t.Fatalf("got %v %v", got, err)
	}
}

// CAL-11: an insert or patch through the API with a rule part the fake can't expand gets
// a 400 that says which part, so a test can't pass on a wrong expansion. Togavsu's client
// never writes recurrence, so these requests are sent by hand with the client's token.
func TestCAL11FakeRefusesUnsupportedRuleOverTheAPI(t *testing.T) {
	e := newEnv(t)
	seen := &tokenSeen{next: e.fake.Client().Transport}
	c, err := google.New(google.Config{Key: e.key, HTTP: &http.Client{Transport: seen}, BaseURL: e.fake.BaseURL(), TokenURL: e.fake.TokenURL(), Now: e.fake.Now})
	if err != nil {
		t.Fatal(err)
	}
	made, err := c.InsertEvent(ctx, firmCal, timed("Staff meeting", start, 60))
	if err != nil || seen.auth == "" {
		t.Fatalf("insert = %+v %v", made, err)
	}
	send := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, e.fake.BaseURL()+"/calendars/"+url.PathEscape(firmCal)+"/events"+path, strings.NewReader(body))
		req.Header.Set("Authorization", seen.auth)
		resp, err := e.fake.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	when := `"start":{"dateTime":"2026-12-14T09:00:00-06:00","timeZone":"America/Chicago"},"end":{"dateTime":"2026-12-14T10:00:00-06:00","timeZone":"America/Chicago"}`
	if code, body := send(http.MethodPost, "", `{"summary":"Staff meeting",`+when+`,"recurrence":["RRULE:FREQ=WEEKLY;BYDAY=MO,WE"]}`); code != http.StatusBadRequest || !strings.Contains(body, "BYDAY is not supported") {
		t.Fatalf("insert = %d %s", code, body)
	}
	if code, body := send(http.MethodPatch, "/"+made.ID, `{"recurrence":["RRULE:FREQ=WEEKLY;BYDAY=FR"]}`); code != http.StatusBadRequest || !strings.Contains(body, "BYDAY is not supported") {
		t.Fatalf("patch = %d %s", code, body)
	}
	if code, body := send(http.MethodPost, "", `{"summary":"Staff meeting",`+when+`,"recurrence":["RRULE:FREQ=WEEKLY;COUNT=4"]}`); code != http.StatusOK {
		t.Fatalf("supported rule = %d %s", code, body)
	}
}

// tokenSeen keeps the bearer token the client sends, for hand-made requests to the fake.
type tokenSeen struct {
	next http.RoundTripper
	auth string
}

func (s *tokenSeen) RoundTrip(r *http.Request) (*http.Response, error) {
	if a := r.Header.Get("Authorization"); a != "" {
		s.auth = a
	}
	return s.next.RoundTrip(r)
}

// CAL-11: a weekly series keeps its local clock time across a daylight saving change, as
// Google expands it in the event's time zone.
func TestCAL11SeriesKeepsLocalTimeAcrossDaylightSaving(t *testing.T) {
	e := newEnv(t)
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2027, 3, 1, 9, 0, 0, 0, loc) // two Mondays before DST starts on 2027-03-14
	series := fakeTimed("Weekly staff meeting", first, 60)
	series.Start.TimeZone, series.End.TimeZone = zone, zone
	series.Recurrence = []string{"RRULE:FREQ=WEEKLY;COUNT=4"}
	master, err := e.fake.PutEvent(firmCal, series, jordan)
	if err != nil {
		t.Fatal(err)
	}
	page, err := e.c.ListEvents(ctx, firmCal, google.ListOptions{SingleEvents: true, TimeMin: first.AddDate(0, 0, -1), TimeMax: first.AddDate(0, 1, 0)})
	if err != nil || len(page.Events) != 4 {
		t.Fatalf("page = %+v %v", page, err)
	}
	for i, ev := range page.Events {
		at, err := ev.Start.Time()
		if err != nil || ev.RecurringEventID != master.ID {
			t.Fatalf("instance %d = %+v %v", i, ev, err)
		}
		if local := at.In(loc); local.Hour() != 9 || local.Weekday() != time.Monday || !local.Equal(time.Date(2027, 3, 1+7*i, 9, 0, 0, 0, loc)) {
			t.Fatalf("instance %d starts %v, want 9:00 Monday local", i, local)
		}
	}
}

// listSeries lists a recurring series made in Google, as its single instances in local time.
func listSeries(t *testing.T, e *env, first time.Time, rrule string, tmin, tmax time.Time) []time.Time {
	t.Helper()
	ev := fakeTimed("Series", first, 30)
	ev.Start.TimeZone, ev.End.TimeZone = zone, zone
	ev.Recurrence = []string{rrule}
	if _, err := e.fake.PutEvent(firmCal, ev, jordan); err != nil {
		t.Fatal(err)
	}
	page, err := e.c.ListEvents(ctx, firmCal, google.ListOptions{SingleEvents: true, TimeMin: tmin, TimeMax: tmax})
	if err != nil {
		t.Fatal(err)
	}
	var out []time.Time
	for _, inst := range page.Events {
		at, err := inst.Start.Time()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, at.In(first.Location()))
	}
	return out
}

func sameTimes(t *testing.T, got []time.Time, want ...time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("instance %d = %v, want %v (all %v)", i, got[i], want[i], got)
		}
	}
}

// CAL-11: a monthly series on the 31st skips the months without one, as RFC 5545 and
// Google do, instead of moving to the start of the next month. COUNT counts only the
// instances that happen, UNTIL still bounds the series, and a window that starts later
// lists the same dates.
func TestCAL11MonthlySeriesSkipsMonthsWithoutTheDay(t *testing.T) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	day := func(m time.Month, d int) time.Time { return time.Date(2027, m, d, 9, 0, 0, 0, loc) }
	first := day(time.January, 31)
	tmin, tmax := first.AddDate(0, 0, -1), first.AddDate(1, 0, 0)

	sameTimes(t, listSeries(t, newEnv(t), first, "RRULE:FREQ=MONTHLY;COUNT=4", tmin, tmax),
		day(time.January, 31), day(time.March, 31), day(time.May, 31), day(time.July, 31))
	sameTimes(t, listSeries(t, newEnv(t), first, "RRULE:FREQ=MONTHLY;UNTIL=20270601T000000Z", tmin, tmax),
		day(time.January, 31), day(time.March, 31), day(time.May, 31))
	sameTimes(t, listSeries(t, newEnv(t), first, "RRULE:FREQ=MONTHLY", day(time.April, 1), day(time.September, 1)),
		day(time.May, 31), day(time.July, 31), day(time.August, 31))
}

// CAL-11: a monthly series on the 30th skips February and nothing else.
func TestCAL11MonthlySeriesOnThe30thSkipsFebruary(t *testing.T) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	day := func(m time.Month, d int) time.Time { return time.Date(2027, m, d, 9, 0, 0, 0, loc) }
	first := day(time.January, 30)
	sameTimes(t, listSeries(t, newEnv(t), first, "RRULE:FREQ=MONTHLY;COUNT=4", first.AddDate(0, 0, -1), first.AddDate(1, 0, 0)),
		day(time.January, 30), day(time.March, 30), day(time.April, 30), day(time.May, 30))
}

// CAL-11: a daily 02:30 series keeps 02:30 local after clocks spring forward. On the day
// itself 02:30 doesn't exist; the fake lists Go's normalization of it (see the fake's
// rule.nth), and the day after is 02:30 again rather than carrying a shift forward.
func TestCAL11DailySeriesKeeps0230AfterSpringForward(t *testing.T) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2027, 3, 12, 2, 30, 0, 0, loc) // DST starts 2027-03-14 at 02:00
	got := listSeries(t, newEnv(t), first, "RRULE:FREQ=DAILY;COUNT=5", first.AddDate(0, 0, -1), first.AddDate(0, 1, 0))
	sameTimes(t, got,
		time.Date(2027, 3, 12, 2, 30, 0, 0, loc),
		time.Date(2027, 3, 13, 2, 30, 0, 0, loc),
		time.Date(2027, 3, 14, 2, 30, 0, 0, loc), // Go's normalization of a time in the gap
		time.Date(2027, 3, 15, 2, 30, 0, 0, loc),
		time.Date(2027, 3, 16, 2, 30, 0, 0, loc))
	for i, at := range got {
		if i == 2 {
			if at.Day() != 14 || at.Hour() == 2 {
				t.Fatalf("spring-forward instance at %v", at)
			}
			continue
		}
		if at.Hour() != 2 || at.Minute() != 30 {
			t.Fatalf("instance %d at %v, want 02:30 local", i, at)
		}
	}
}
