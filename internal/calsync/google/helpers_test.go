package google_test

import (
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/google"
	"github.com/CharitonMedia/togavsu/internal/calsync/google/googlefake"
)

// Synthetic names only.
const (
	saEmail  = "togavsu-sync@example-law-test.iam.gserviceaccount.com"
	firmCal  = "examplelaw-firm@group.calendar.google.com"
	jordan   = "jordan.testwell@examplelaw.test"
	riley    = "riley.placeholder@examplelaw.test"
	zone     = "America/Chicago"
	publicAt = "https://togavsu.examplelaw.test/calendar/google/push"
)

var start = time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

type env struct {
	fake *googlefake.Server
	key  []byte
	c    *google.Client
}

// newEnv starts the fake with the firm calendar shared with the service account (writer)
// and two Workspace users. Every request goes through the fake's host-locked client.
func newEnv(t *testing.T) *env {
	t.Helper()
	f := googlefake.New(start)
	t.Cleanup(f.Close)
	key, err := f.AddServiceAccount(saEmail)
	if err != nil {
		t.Fatal(err)
	}
	f.AddCalendar(firmCal, "Example Law LLC", zone, jordan)
	f.Share(firmCal, saEmail, "writer")
	f.AddUser(jordan, zone)
	f.AddUser(riley, zone)
	c, err := google.New(google.Config{Key: key, HTTP: f.Client(), BaseURL: f.BaseURL(), TokenURL: f.TokenURL(), ReportsURL: f.ReportsURL(), Now: f.Now})
	if err != nil {
		t.Fatal(err)
	}
	return &env{fake: f, key: key, c: c}
}

func timed(summary string, at time.Time, minutes int) google.Event {
	return google.Event{Summary: summary, Start: google.At(at), End: google.At(at.Add(time.Duration(minutes) * time.Minute))}
}

func kindOf(t *testing.T, err error) google.Kind {
	t.Helper()
	e, ok := err.(*google.Error)
	if !ok {
		t.Fatalf("want *google.Error, got %T %v", err, err)
	}
	return e.Kind
}
