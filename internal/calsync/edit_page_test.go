package calsync_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// An edit made on the event's page reaches the linked outside calendar.
func TestEditFromThePageReachesTheOutsideCalendar(t *testing.T) {
	f := newFixture(t)
	e := f.hearing("Motion hearing")
	h, err := calendar.NewHandler(f.cal, os.DirFS("../../web/templates/calendar"), func(*http.Request) (domain.Principal, error) { return f.jordan, nil })
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Add(time.Minute)
	form := url.Values{"csrf": {"synthetic"}, "updated_at": {strconv.FormatInt(domain.UnixMicroUTC(e.UpdatedAt), 10)},
		"title": {"Motion hearing, moved"}, "kind": {e.Kind}, "starts_at": {"2026-12-16T10:00"}, "ends_at": {"2026-12-16T11:00"},
		"matter_id": {string(e.MatterID)}, "location": {e.Location}, "notes": {e.Notes}, "attend_me": {"on"}}
	req := httptest.NewRequest(http.MethodPost, "/calendar/events/"+string(e.ID)+"/edit", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: practice.CSRFCookie, Value: "synthetic"})
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, req)
	if res.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", res.Code, res.Body)
	}
	got, err := f.cal.GetEvent(f.ctx, f.jordan, e.ID)
	if err != nil || !got.Start().Equal(time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("saved event: %+v %v", got, err)
	}
	if r := f.remote(firmCal, got); !strings.Contains(r.Title, "moved") || !r.Start.Equal(got.Start()) || !r.End.Equal(got.End()) {
		t.Fatalf("outside copy: %+v", r)
	}
}
