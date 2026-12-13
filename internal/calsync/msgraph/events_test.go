package msgraph_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph/msgraphfake"
)

func hearing(f *msgraphfake.Server) msgraph.EventInput {
	start := f.Now().Add(24 * time.Hour).Truncate(time.Hour)
	return msgraph.EventInput{
		TogavsuID: "0b6d6a5e-0000-4000-8000-000000000001",
		Subject:   "Hearing: 2026-0001 Sample v. Placeholder",
		Notes:     "Bring exhibit binder.",
		Location:  "Testcounty Courthouse, Room 2",
		Start:     start,
		End:       start.Add(time.Hour),
	}
}

func TestEventCreateGetPatchDelete(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)
	in := hearing(f)

	ev, err := c.CreateEvent(ctx, jordan, cal, in)
	if err != nil {
		t.Fatal(err)
	}
	if ev.ID == "" || ev.TogavsuID != in.TogavsuID || !ev.Start.Equal(in.Start) || !ev.End.Equal(in.End) || ev.Subject != in.Subject || ev.Location != in.Location || ev.ETag == "" || ev.LastModified.IsZero() {
		t.Fatalf("created %+v", ev)
	}
	stored, ok := f.Event(jordan, cal, ev.ID)
	if !ok || stored.Properties[msgraph.TogavsuIDProperty] != in.TogavsuID || stored.Body != in.Notes || stored.ShowAs != "busy" {
		t.Fatalf("stored %+v", stored)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(stored.Raw), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["attendees"]; ok {
		t.Fatal("sync must never send attendees")
	}

	// GET expands the extended property the documented way.
	got, err := c.GetEvent(ctx, jordan, cal, ev.ID)
	if err != nil || got.TogavsuID != in.TogavsuID || got.Body.Content != in.Notes {
		t.Fatalf("get %+v %v", got, err)
	}
	last := f.Requests()[len(f.Requests())-1]
	q, _ := url.ParseQuery(last.RawQuery)
	if last.Method != "GET" || q.Get("$expand") != "singleValueExtendedProperties($filter=id eq '"+msgraph.TogavsuIDProperty+"')" || last.Header.Get("Prefer") != `outlook.timezone="UTC"` {
		t.Fatalf("get request %+v", last)
	}
	if !strings.HasPrefix(last.Path, "/v1.0/users/"+jordan+"/calendars/"+cal+"/events/") {
		t.Fatalf("get path %s", last.Path)
	}

	// A patch at busy_only detail clears notes and location.
	moved := in
	moved.Subject, moved.Notes, moved.Location = "Busy", "", ""
	moved.Start, moved.End = in.Start.Add(2*time.Hour), in.End.Add(2*time.Hour)
	f.Advance(time.Minute)
	patched, err := c.PatchEvent(ctx, jordan, cal, ev.ID, moved)
	if err != nil || !patched.Start.Equal(moved.Start) || patched.TogavsuID != in.TogavsuID || !patched.LastModified.After(ev.LastModified) {
		t.Fatalf("patch %+v %v", patched, err)
	}
	stored, _ = f.Event(jordan, cal, ev.ID)
	if stored.Body != "" || stored.Location != "" || stored.Subject != "Busy" {
		t.Fatalf("patch left detail behind: %+v", stored)
	}

	if err := c.DeleteEvent(ctx, jordan, cal, ev.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Event(jordan, cal, ev.ID); ok {
		t.Fatal("not deleted")
	}
	// CAL-03 for Microsoft: deleting an event that's already gone succeeds.
	if err := c.DeleteEvent(ctx, jordan, cal, ev.ID); err != nil {
		t.Fatalf("404 delete: %v", err)
	}
	f.Fail(msgraphfake.Fault{Method: "DELETE", Status: 410, Code: "ErrorItemNotFound", Message: "Gone.", Times: 1})
	if err := c.DeleteEvent(ctx, jordan, cal, "AAMkADother"); err != nil {
		t.Fatalf("410 delete: %v", err)
	}
	// An unknown user isn't a missing event, so it stays an error.
	if err := c.DeleteEvent(ctx, "nobody@example.test", cal, ev.ID); !errors.Is(err, msgraph.ErrUserNotFound) {
		t.Fatalf("unknown user delete: %v", err)
	}
}

// Rollback-relevant failures (PRD 6.2 write order, CAL-01 and CAL-02 for
// Microsoft): a failed create leaves nothing behind, a created event can be
// deleted again when the database write fails, a failed patch returns
// Microsoft's message and leaves the outside copy unchanged, and a failed
// delete is reported so the local delete doesn't happen.
func TestRollbackRelevantFailures(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)

	f.Fail(msgraphfake.Fault{Method: "POST", PathContains: "/events", Status: 503, Code: "ServiceNotAvailable", Message: "The service is temporarily unavailable.", RetryAfter: "5", Times: 1})
	if _, err := c.CreateEvent(ctx, jordan, cal, hearing(f)); !errors.Is(err, msgraph.ErrThrottled) {
		t.Fatalf("create failure: %v", err)
	}
	if n := len(f.Events(jordan, cal)); n != 0 {
		t.Fatalf("failed create left %d events", n)
	}

	ev, err := c.CreateEvent(ctx, jordan, cal, hearing(f))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteEvent(ctx, jordan, cal, ev.ID); err != nil || len(f.Events(jordan, cal)) != 0 {
		t.Fatalf("compensating delete: %v", err)
	}

	ev, err = c.CreateEvent(ctx, jordan, cal, hearing(f))
	if err != nil {
		t.Fatal(err)
	}
	f.Fail(msgraphfake.Fault{Method: "PATCH", Status: 400, Code: "ErrorInvalidRequest", Message: "Your request can't be completed. The meeting is locked.", Times: 1})
	moved := hearing(f)
	moved.Start = moved.Start.Add(time.Hour)
	moved.End = moved.End.Add(time.Hour)
	_, err = c.PatchEvent(ctx, jordan, cal, ev.ID, moved)
	var e *msgraph.Error
	if !errors.As(err, &e) || e.Kind != msgraph.KindInvalidRequest || e.Message != "Your request can't be completed. The meeting is locked." || !strings.Contains(err.Error(), "Microsoft said: Your request can't be completed") {
		t.Fatalf("patch failure %v", err)
	}
	if stored, _ := f.Event(jordan, cal, ev.ID); !stored.Start.Equal(ev.Start) {
		t.Fatal("failed patch changed the outside copy")
	}

	f.Fail(msgraphfake.Fault{Method: "DELETE", Status: 500, Code: "generalException", Message: "General exception while processing.", Times: 1})
	if err := c.DeleteEvent(ctx, jordan, cal, ev.ID); err == nil {
		t.Fatal("failed delete reported as success")
	}
	if _, ok := f.Event(jordan, cal, ev.ID); !ok {
		t.Fatal("event gone after a failed delete")
	}
}

func TestEventInputChecks(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)
	in := hearing(f)
	in.End = in.Start.Add(-time.Minute)
	if _, err := c.CreateEvent(ctx, jordan, cal, in); kindOf(err) != msgraph.KindConfig {
		t.Fatal(err)
	}
	if _, err := c.GetEvent(ctx, jordan, cal, ""); kindOf(err) != msgraph.KindConfig {
		t.Fatal(err)
	}
	if _, err := c.CreateEvent(ctx, "", cal, hearing(f)); kindOf(err) != msgraph.KindConfig {
		t.Fatal(err)
	}
	if _, err := c.CreateEvent(ctx, jordan, " ", hearing(f)); kindOf(err) != msgraph.KindConfig {
		t.Fatal(err)
	}
	if len(f.Requests()) != 0 {
		t.Fatal("bad input reached Graph")
	}

	// An all-day event goes with the firm's zone and comes back at that date.
	day := msgraph.EventInput{Subject: "Filing deadline", IsAllDay: true, TimeZone: "America/Chicago", ShowAs: "free", Private: true,
		Start: time.Date(2026, 12, 14, 0, 0, 0, 0, mustZone(t, "America/Chicago")), End: time.Date(2026, 12, 15, 0, 0, 0, 0, mustZone(t, "America/Chicago"))}
	ev, err := c.CreateEvent(ctx, jordan, cal, day)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := f.Event(jordan, cal, ev.ID)
	if !stored.IsAllDay || stored.ShowAs != "free" || stored.Sensitivity != "private" || !strings.Contains(stored.Raw, `"timeZone":"America/Chicago"`) || !strings.Contains(stored.Raw, `"dateTime":"2026-12-14T00:00:00"`) {
		t.Fatalf("all-day %+v", stored)
	}
	// It reads back at midnight UTC on the same dates, and patching it back
	// with the firm's zone keeps those dates.
	got, err := c.GetEvent(ctx, jordan, cal, ev.ID)
	if err != nil || !got.IsAllDay || !got.Start.Equal(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)) || !got.End.Equal(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("all-day read %+v %v", got, err)
	}
	back := day
	back.Start, back.End = got.Start, got.End
	if _, err := c.PatchEvent(ctx, jordan, cal, ev.ID, back); err != nil {
		t.Fatal(err)
	}
	stored, _ = f.Event(jordan, cal, ev.ID)
	if !strings.Contains(stored.Raw, `"dateTime":"2026-12-14T00:00:00","timeZone":"America/Chicago"`) || !stored.Start.Equal(got.Start) {
		t.Fatalf("all-day patch %s", stored.Raw)
	}
	day.TimeZone = "Mars/Olympus"
	if _, err := c.CreateEvent(ctx, jordan, cal, day); kindOf(err) != msgraph.KindConfig {
		t.Fatal(err)
	}
}

func mustZone(t *testing.T, name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Skip("no zoneinfo")
	}
	return l
}

func TestPropertyIDIsTheDocumentedNamedForm(t *testing.T) {
	want := "String {" + msgraph.PropertyGUID + "} Name TogavsuEventId"
	if msgraph.TogavsuIDProperty != want || len(msgraph.PropertyGUID) != 36 {
		t.Fatal(msgraph.TogavsuIDProperty)
	}
}
