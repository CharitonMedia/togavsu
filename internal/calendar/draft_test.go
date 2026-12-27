package calendar

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// newEventForm reads the calendar New event form the way a browser would post it.
func newEventForm(t *testing.T, page string) url.Values {
	t.Helper()
	_, form, ok := strings.Cut(page, `action="/calendar/events"`)
	if !ok {
		t.Fatalf("no new event form:\n%s", page)
	}
	form, _, _ = strings.Cut(form, "</form>")
	out := url.Values{}
	for _, m := range inputTag.FindAllStringSubmatch(form, -1) {
		name := attr(m[1], "name")
		if name == "" {
			continue
		}
		if attr(m[1], "type") == "checkbox" {
			if strings.Contains(m[1], " checked") {
				out.Add(name, "on")
			}
			continue
		}
		out.Add(name, attr(m[1], "value"))
	}
	for _, m := range selectTag.FindAllStringSubmatch(form, -1) {
		name, picked := attr(m[1], "name"), false
		options := optionTag.FindAllStringSubmatch(m[2], -1)
		for _, o := range options {
			if o[2] != "" {
				out.Add(name, html.UnescapeString(o[1]))
				picked = true
			}
		}
		if !picked && !strings.Contains(m[1], " multiple") && len(options) > 0 {
			out.Add(name, html.UnescapeString(options[0][1]))
		}
	}
	for _, m := range textareaTag.FindAllStringSubmatch(form, -1) {
		out.Add(m[1], strings.ReplaceAll(html.UnescapeString(m[2]), "\n", "\r\n"))
	}
	return out
}

func draftValues(matter domain.ID, attendee domain.ID) url.Values {
	return url.Values{
		"title":             {"Consult draft"},
		"kind":              {"client_meeting"},
		"starts_at":         {"2026-11-18T16:00"},
		"ends_at":           {"2026-11-18T15:30"},
		"matter_id":         {string(matter)},
		"location":          {"Room 4"},
		"attend_me":         {"on"},
		"attendee_user_ids": {string(attendee)},
		"notes":             {"Bring the file"},
		"cal_view":          {"week"},
		"cal_date":          {"2026-11-18"},
		"cal_matter_id":     {string(matter)},
	}
}

func countTitled(t *testing.T, f *fixture, title string) int {
	t.Helper()
	events, err := f.svc.ListEvents(f.ctx, f.staff, EventFilter{From: at(t, "2026-11-01 00:00"), To: at(t, "2026-12-01 00:00")})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Title == title {
			n++
		}
	}
	return n
}

func assertDraftKept(t *testing.T, page string, matter domain.ID, attendee domain.ID) {
	t.Helper()
	if strings.Contains(page, "Back to the calendar") && !strings.Contains(page, `action="/calendar/events"`) {
		t.Fatalf("invalid draft left the calendar form:\n%s", page)
	}
	form := newEventForm(t, page)
	for _, c := range []struct{ field, want string }{
		{"title", "Consult draft"},
		{"kind", "client_meeting"},
		{"starts_at", "2026-11-18T16:00"},
		{"ends_at", "2026-11-18T15:30"},
		{"matter_id", string(matter)},
		{"location", "Room 4"},
		{"notes", "Bring the file"},
		{"attend_me", "on"},
		{"attendee_user_ids", string(attendee)},
	} {
		if got := form.Get(c.field); got != c.want {
			t.Errorf("draft lost %s: got %q want %q\nform=%v", c.field, got, c.want, form)
		}
	}
	if !strings.Contains(page, "America/Chicago") {
		t.Error("draft lost the firm time zone")
	}
	if !strings.Contains(page, `name="ends_at"`) || !strings.Contains(page, "autofocus") {
		t.Error("invalid end field is not focused")
	}
	if strings.Contains(page, "ends_at: end is before start") {
		t.Error("technical validation error still shown")
	}
	if !strings.Contains(strings.ToLower(page), "after") {
		t.Errorf("plain guidance missing:\n%s", page)
	}
}

// An invalid interval on New event keeps every typed field, writes nothing, then a
// corrected end saves exactly one event at the intended local time.
func TestInvalidCalendarDraftStaysEditable(t *testing.T) {
	f := newFixture(t)
	f.withRoster()
	srv := f.server()
	matter := f.matter("Draft case")

	open := func(t *testing.T, path string) {
		t.Helper()
		status, page := get(t, srv.URL, f.staff, path)
		if status != http.StatusOK || !strings.Contains(page, `action="/calendar/events"`) {
			t.Fatalf("%s: %d", path, status)
		}
	}

	saveCorrected := func(t *testing.T, from string, form url.Values) Event {
		t.Helper()
		form.Set("ends_at", "2026-11-18T16:30")
		status, loc := postForm(t, srv.URL, f.staff, "/calendar/events", form)
		if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/calendar/events/") {
			t.Fatalf("%s corrected save: %d %s", from, status, loc)
		}
		e, err := f.svc.GetEvent(f.ctx, f.staff, domain.ID(strings.TrimPrefix(loc, "/calendar/events/")))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}

	checkSaved := func(t *testing.T, from string, e Event) {
		t.Helper()
		if e.Title != "Consult draft" || e.Kind != KindClientMeeting || e.MatterID != matter.ID || e.Location != "Room 4" || e.Notes != "Bring the file" {
			t.Fatalf("%s saved fields: %+v", from, e)
		}
		if !e.Start().Equal(at(t, "2026-11-18 16:00")) || !e.End().Equal(at(t, "2026-11-18 16:30")) {
			t.Fatalf("%s local time: %s to %s", from, e.Start().In(chicago(t)), e.End().In(chicago(t)))
		}
		if !samePeople(e.Attendees, []domain.ID{f.staff.UserID, f.attorney.UserID}) {
			t.Fatalf("%s attendees: %v", from, e.Attendees)
		}
		if n := countTitled(t, f, "Consult draft"); n != 1 {
			t.Fatalf("%s stored %d events titled Consult draft", from, n)
		}
		status, page := get(t, srv.URL, f.staff, "/calendar/events/"+string(e.ID))
		if status != http.StatusOK || !strings.Contains(page, "Consult draft") || !strings.Contains(page, "4:00 PM") || !strings.Contains(page, "4:30 PM") {
			t.Fatalf("%s reload: %d %s", from, status, page)
		}
		if !strings.Contains(page, "Ada Attorney") || !strings.Contains(page, "Sam Staff") {
			t.Fatalf("%s participants missing on reload:\n%s", from, page)
		}
	}

	for _, from := range []struct{ name, path string }{
		{"calendar", "/calendar"},
		{"matter", "/calendar?matter_id=" + string(matter.ID)},
	} {
		t.Run(from.name, func(t *testing.T) {
			open(t, from.path)
			form := draftValues(matter.ID, f.attorney.UserID)
			status, page := postForm(t, srv.URL, f.staff, "/calendar/events", form)
			if status != http.StatusBadRequest {
				t.Fatalf("invalid interval: %d %s", status, page)
			}
			if n := countTitled(t, f, "Consult draft"); n != 0 {
				t.Fatalf("invalid draft wrote %d events", n)
			}
			assertDraftKept(t, page, matter.ID, f.attorney.UserID)
			kept := newEventForm(t, page)
			kept.Set("cal_view", "week")
			kept.Set("cal_date", "2026-11-18")
			kept.Set("cal_matter_id", string(matter.ID))
			e := saveCorrected(t, from.name, kept)
			checkSaved(t, from.name, e)
			if err := f.svc.DeleteEvent(f.ctx, f.staff, e.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func matterPickerTag(t *testing.T, page string) string {
	t.Helper()
	_, form, ok := strings.Cut(page, `action="/calendar/events"`)
	if !ok {
		t.Fatalf("no new event form:\n%s", page)
	}
	form, _, _ = strings.Cut(form, "</form>")
	for _, m := range selectTag.FindAllStringSubmatch(form, -1) {
		if attr(m[1], "name") == "matter_id" {
			return m[1]
		}
	}
	for _, m := range inputTag.FindAllStringSubmatch(form, -1) {
		if attr(m[1], "name") == "matter_id" {
			return m[1]
		}
	}
	t.Fatalf("no matter picker:\n%s", form)
	return ""
}

// An invalid interval still keeps the draft when the calendar matter filter cannot
// be restored: the page falls back to the unfiltered calendar, not HTTP 404.
func TestInvalidCalendarDraftUnavailableFilterKeepsForm(t *testing.T) {
	f := newFixture(t)
	f.withRoster()
	srv := f.server()
	matter := f.matter("Draft case")
	missing := tid(998)

	form := draftValues(matter.ID, f.attorney.UserID)
	form.Set("cal_matter_id", string(missing))
	status, page := postForm(t, srv.URL, f.staff, "/calendar/events", form)
	if status != http.StatusBadRequest {
		t.Fatalf("unavailable filter: %d %s", status, page)
	}
	if n := countTitled(t, f, "Consult draft"); n != 0 {
		t.Fatalf("invalid draft wrote %d events", n)
	}
	assertDraftKept(t, page, matter.ID, f.attorney.UserID)
	if !strings.Contains(page, "Ends must be after Starts.") {
		t.Errorf("plain guidance missing:\n%s", page)
	}
	if strings.Contains(page, string(missing)) {
		t.Errorf("unavailable filter leaked onto the page:\n%s", page)
	}
	kept := newEventForm(t, page)
	if got := kept.Get("cal_matter_id"); got != "" {
		t.Errorf("unavailable filter stayed on the form: %q", got)
	}
}

// An unavailable selected matter keeps the draft, writes nothing, and tells the
// person how to correct Matter, with the picker marked invalid and focused.
func TestUnavailableMatterDraftGuidesPicker(t *testing.T) {
	f := newFixture(t)
	f.withRoster()
	srv := f.server()
	open := f.matter("Draft case")
	missing := tid(998)

	form := draftValues(missing, f.attorney.UserID)
	form.Set("ends_at", "2026-11-18T16:30")
	form.Set("cal_matter_id", string(open.ID))
	status, page := postForm(t, srv.URL, f.staff, "/calendar/events", form)
	if status != http.StatusBadRequest {
		t.Fatalf("unavailable matter: %d %s", status, page)
	}
	if n := countTitled(t, f, "Consult draft"); n != 0 {
		t.Fatalf("unavailable matter wrote %d events", n)
	}
	if !strings.Contains(page, `action="/calendar/events"`) {
		t.Fatalf("unavailable matter left the form:\n%s", page)
	}
	kept := newEventForm(t, page)
	for _, c := range []struct{ field, want string }{
		{"title", "Consult draft"},
		{"kind", "client_meeting"},
		{"starts_at", "2026-11-18T16:00"},
		{"ends_at", "2026-11-18T16:30"},
		{"matter_id", string(missing)},
		{"location", "Room 4"},
		{"notes", "Bring the file"},
		{"attend_me", "on"},
		{"attendee_user_ids", string(f.attorney.UserID)},
	} {
		if got := kept.Get(c.field); got != c.want {
			t.Errorf("draft lost %s: got %q want %q\nform=%v", c.field, got, c.want, kept)
		}
	}
	if !strings.Contains(page, "Choose an available matter or leave Matter blank.") {
		t.Errorf("plain matter guidance missing:\n%s", page)
	}
	if strings.Contains(page, "matter not found") {
		t.Errorf("generic matter error still shown:\n%s", page)
	}
	tag := matterPickerTag(t, page)
	if !strings.Contains(tag, `aria-invalid="true"`) || !strings.Contains(tag, "autofocus") {
		t.Errorf("matter picker is not marked invalid and focused: %s", tag)
	}
}
