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
	if err != nil || edited.ETag == ev.ETag || edited.Updated == ev.Updated || edited.Creator.Email != "riley.placeholder@examplelaw.test" {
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
