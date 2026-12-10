package googlefake_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/google/googlefake"
)

// The fake answers in Google's published shapes even to a caller that isn't Togavsu's client.
func TestFakeSpeaksGooglesShapesAndStaysLocal(t *testing.T) {
	f := googlefake.New(time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC))
	defer f.Close()
	c := f.Client()

	if _, err := c.Get("https://www.googleapis.com/calendar/v3/users/me/calendarList"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("outside host err = %v", err)
	}

	resp, err := c.Get(f.BaseURL() + "/users/me/calendarList")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Error struct {
			Code   int    `json:"code"`
			Status string `json:"status"`
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || body.Error.Code != 401 || body.Error.Status != "UNAUTHENTICATED" || body.Error.Errors[0].Reason != "authError" {
		t.Fatalf("unauthenticated answer = %d %+v", resp.StatusCode, body)
	}

	resp, err = c.PostForm(f.TokenURL(), map[string][]string{"grant_type": {"client_credentials"}})
	if err != nil {
		t.Fatal(err)
	}
	var tokErr map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&tokErr)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || tokErr["error"] != "unsupported_grant_type" {
		t.Fatalf("token answer = %d %v", resp.StatusCode, tokErr)
	}

	resp, err = c.PostForm(f.TokenURL(), map[string][]string{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {"a.b.c"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&tokErr)
	resp.Body.Close()
	if tokErr["error"] != "invalid_grant" {
		t.Fatalf("bad assertion answer = %v", tokErr)
	}
}

func TestFakeOutsideEditsAndKeyFile(t *testing.T) {
	f := googlefake.New(time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC))
	defer f.Close()
	key, err := f.AddServiceAccount("sync@example-law-test.iam.gserviceaccount.com")
	if err != nil {
		t.Fatal(err)
	}
	var kf map[string]string
	if err := json.Unmarshal(key, &kf); err != nil || kf["type"] != "service_account" || !strings.HasPrefix(kf["private_key"], "-----BEGIN PRIVATE KEY-----") {
		t.Fatalf("key file = %v %v", kf["type"], err)
	}
	f.AddCalendar("firm@group.calendar.google.com", "Example Law LLC", "America/Chicago", "jordan.testwell@examplelaw.test")
	ev, err := f.PutEvent("firm@group.calendar.google.com", googlefake.Event{Summary: "Outside", Start: &googlefake.EventTime{Date: "2026-12-10"}, End: &googlefake.EventTime{Date: "2026-12-11"}}, "jordan.testwell@examplelaw.test")
	if err != nil || ev.ID == "" || ev.Status != "confirmed" || ev.ETag == "" {
		t.Fatalf("put = %+v %v", ev, err)
	}
	if _, err := f.PutEvent("firm@group.calendar.google.com", googlefake.Event{ID: ev.ID}, "x"); err == nil {
		t.Fatal("duplicate id accepted")
	}
	f.Advance(time.Minute)
	edited, err := f.EditEvent("firm@group.calendar.google.com", ev.ID, "riley.placeholder@examplelaw.test", func(e *googlefake.Event) { e.Summary = "Moved" })
	if err != nil || edited.ETag == ev.ETag || edited.Updated == ev.Updated || edited.Creator.Email != "jordan.testwell@examplelaw.test" || edited.Organizer.Email != "jordan.testwell@examplelaw.test" {
		t.Fatalf("edited = %+v %v", edited, err)
	}
	if err := f.RemoveEvent("firm@group.calendar.google.com", ev.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.RemoveEvent("firm@group.calendar.google.com", ev.ID); err == nil {
		t.Fatal("removed twice")
	}
	if got, ok := f.Event("firm@group.calendar.google.com", ev.ID); !ok || got.Status != "cancelled" || len(f.Events("firm@group.calendar.google.com")) != 0 {
		t.Fatalf("removed = %+v", got)
	}
}

// CAL-05: Google's creator and organizer are read-only and never change on an edit, and
// Google names no editor, so an outside edit leaves both as they were, even when the edit
// tries to set them.
func TestCAL05OutsideEditKeepsCreatorAndOrganizer(t *testing.T) {
	const cal, jordan, riley = "firm@group.calendar.google.com", "jordan.testwell@examplelaw.test", "riley.placeholder@examplelaw.test"
	f := googlefake.New(time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC))
	defer f.Close()
	f.AddCalendar(cal, "Example Law LLC", "America/Chicago", jordan)
	ev, err := f.PutEvent(cal, googlefake.Event{Summary: "Hearing", Start: &googlefake.EventTime{Date: "2026-12-10"}, End: &googlefake.EventTime{Date: "2026-12-11"}}, jordan)
	if err != nil {
		t.Fatal(err)
	}
	edited, err := f.EditEvent(cal, ev.ID, riley, func(e *googlefake.Event) {
		e.Summary = "Hearing moved"
		e.Creator, e.Organizer = &googlefake.Person{Email: riley}, &googlefake.Person{Email: riley}
	})
	if err != nil || edited.Summary != "Hearing moved" || edited.Creator.Email != jordan || edited.Organizer.Email != jordan {
		t.Fatalf("edited = %+v %v", edited, err)
	}
	if got, _ := f.Event(cal, ev.ID); got.Creator.Email != jordan || got.Organizer.Email != jordan {
		t.Fatalf("stored = %+v", got)
	}
}

// CAL-11: the fake refuses recurrence it can't expand, with a plain error, instead of
// listing a series on the wrong days.
func TestCAL11FakeRefusesRecurrenceItCannotExpand(t *testing.T) {
	const cal, jordan = "firm@group.calendar.google.com", "jordan.testwell@examplelaw.test"
	f := googlefake.New(time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC))
	defer f.Close()
	f.AddCalendar(cal, "Example Law LLC", "America/Chicago", jordan)
	series := func(lines ...string) googlefake.Event {
		return googlefake.Event{Summary: "Staff meeting", Recurrence: lines,
			Start: &googlefake.EventTime{DateTime: "2026-12-14T09:00:00-06:00", TimeZone: "America/Chicago"},
			End:   &googlefake.EventTime{DateTime: "2026-12-14T10:00:00-06:00", TimeZone: "America/Chicago"}}
	}
	for lines, want := range map[[2]string]string{
		{"RRULE:FREQ=WEEKLY;BYDAY=MO,WE"}:                "BYDAY is not supported",
		{"RRULE:FREQ=MONTHLY;BYMONTHDAY=15"}:             "BYMONTHDAY is not supported",
		{"RRULE:FREQ=WEEKLY;WKST=SU;INTERVAL=2"}:         "WKST is not supported",
		{"RRULE:FREQ=YEARLY"}:                            "FREQ=YEARLY is not supported",
		{"RRULE:FREQ=DAILY;INTERVAL=0"}:                  "INTERVAL=0 is not supported",
		{"RRULE:COUNT=3"}:                                "needs FREQ",
		{"RRULE:FREQ=DAILY;COUNT=3;UNTIL=20261231"}:      "both COUNT and UNTIL",
		{"EXDATE;TZID=America/Chicago:20261216T090000"}:  "single RRULE only",
		{"RRULE:FREQ=WEEKLY", "EXDATE:20261221T150000Z"}: "only one recurrence line",
	} {
		var in []string
		for _, l := range lines {
			if l != "" {
				in = append(in, l)
			}
		}
		if _, err := f.PutEvent(cal, series(in...), jordan); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want %q", in, err, want)
		}
	}
	ok, err := f.PutEvent(cal, series("RRULE:FREQ=WEEKLY;INTERVAL=2;COUNT=5"), jordan)
	if err != nil {
		t.Fatal(err)
	}
	// An outside edit that adds a part the fake can't expand is refused and changes nothing.
	if _, err := f.EditEvent(cal, ok.ID, jordan, func(e *googlefake.Event) { e.Recurrence = []string{"RRULE:FREQ=WEEKLY;BYDAY=TU"} }); err == nil || !strings.Contains(err.Error(), "BYDAY") {
		t.Fatalf("edit err = %v", err)
	}
	if got, _ := f.Event(cal, ok.ID); got.Recurrence[0] != "RRULE:FREQ=WEEKLY;INTERVAL=2;COUNT=5" || got.ETag != ok.ETag {
		t.Fatalf("stored = %+v", got)
	}
}
