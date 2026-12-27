package core

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func calendarForm(csrf string, matter, attendee string) url.Values {
	return url.Values{
		"csrf":              {csrf},
		"title":             {"Consult draft"},
		"kind":              {"client_meeting"},
		"starts_at":         {"2026-11-18T16:00"},
		"ends_at":           {"2026-11-18T15:30"},
		"matter_id":         {matter},
		"location":          {"Room 4"},
		"attend_me":         {"on"},
		"attendee_user_ids": {attendee},
		"notes":             {"Bring the file"},
		"cal_view":          {"week"},
		"cal_date":          {"2026-11-18"},
		"cal_matter_id":     {matter},
	}
}

func draftField(page, name string) string {
	_, form, ok := strings.Cut(page, `action="/calendar/events"`)
	if !ok {
		return ""
	}
	form, _, _ = strings.Cut(form, "</form>")
	needle := `name="` + name + `"`
	i := strings.Index(form, needle)
	if i < 0 {
		return ""
	}
	tagStart := strings.LastIndex(form[:i], "<")
	tagEnd := strings.Index(form[i:], ">")
	if tagStart < 0 || tagEnd < 0 {
		return ""
	}
	tag := form[tagStart : i+tagEnd]
	if strings.HasPrefix(tag, "<select") {
		rest := form[i+tagEnd:]
		rest, _, _ = strings.Cut(rest, "</select>")
		for _, part := range strings.Split(rest, "<option ") {
			if !strings.Contains(part, " selected") {
				continue
			}
			_, v, ok := strings.Cut(part, `value="`)
			if !ok {
				continue
			}
			v, _, _ = strings.Cut(v, `"`)
			return v
		}
		return ""
	}
	if strings.Contains(tag, `type="checkbox"`) {
		if strings.Contains(tag, " checked") {
			return "on"
		}
		return ""
	}
	_, rest, ok := strings.Cut(tag, `value="`)
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, `"`)
	return v
}

// Invalid New event drafts stay on the calendar form, write nothing, and a corrected
// end persists exactly one Postgres row with the intended local time and participants.
func TestInvalidCalendarDraftStaysEditablePostgres(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Draft case", "", nil)
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	wantStart := time.Date(2026, 11, 18, 16, 0, 0, 0, chicago).UTC()
	wantEnd := time.Date(2026, 11, 18, 16, 30, 0, 0, chicago).UTC()

	run := func(from, openPath string) {
		t.Helper()
		page := d.staff.must(http.StatusOK, "GET", openPath, nil).body
		if !strings.Contains(page, `action="/calendar/events"`) {
			t.Fatalf("%s: new event form missing", from)
		}
		if from == "matter" && !strings.Contains(page, `value="`+matter+`" selected`) {
			t.Fatalf("%s: matter was not preselected", from)
		}

		before := d.count(`SELECT COUNT(*) FROM calendar_events`)
		bad := d.staff.do("POST", "/calendar/events", calendarForm(d.staff.csrf, matter, d.attyID))
		if bad.code != http.StatusBadRequest {
			t.Fatalf("%s invalid interval: %d %s", from, bad.code, bad.body)
		}
		if d.count(`SELECT COUNT(*) FROM calendar_events`) != before {
			t.Fatalf("%s invalid draft wrote a calendar_events row", from)
		}
		if !strings.Contains(bad.body, `action="/calendar/events"`) {
			t.Fatalf("%s invalid draft left the form:\n%s", from, bad.body)
		}
		for _, c := range []struct{ field, want string }{
			{"title", "Consult draft"},
			{"starts_at", "2026-11-18T16:00"},
			{"ends_at", "2026-11-18T15:30"},
			{"matter_id", matter},
			{"location", "Room 4"},
			{"attend_me", "on"},
		} {
			if got := draftField(bad.body, c.field); got != c.want {
				t.Fatalf("%s draft lost %s: got %q want %q\n%s", from, c.field, got, c.want, bad.body)
			}
		}
		if draftField(bad.body, "kind") != "client_meeting" {
			t.Errorf("%s draft lost kind", from)
		}
		if !strings.Contains(bad.body, `value="`+d.attyID+`" selected`) {
			t.Errorf("%s draft lost the other attendee", from)
		}
		if !strings.Contains(bad.body, "Bring the file") || !strings.Contains(bad.body, "America/Chicago") {
			t.Errorf("%s draft lost notes or time zone", from)
		}
		if !strings.Contains(bad.body, `id="new-event-ends"`) || !strings.Contains(bad.body, "autofocus") {
			t.Errorf("%s invalid end field is not focused", from)
		}
		if !strings.Contains(bad.body, "Ends must be after Starts.") {
			t.Errorf("%s plain guidance missing: %s", from, bad.body)
		}
		if strings.Contains(bad.body, "ends_at: end is before start") {
			t.Errorf("%s technical error still shown", from)
		}

		fixed := calendarForm(d.staff.csrf, matter, d.attyID)
		fixed.Set("ends_at", "2026-11-18T16:30")
		saved := d.staff.do("POST", "/calendar/events", fixed)
		if saved.code != http.StatusSeeOther || !strings.HasPrefix(saved.loc, "/calendar/events/") {
			t.Fatalf("%s corrected save: %d %s %s", from, saved.code, saved.loc, saved.body)
		}
		id := strings.TrimPrefix(saved.loc, "/calendar/events/")
		if d.count(`SELECT COUNT(*) FROM calendar_events WHERE title = $1`, "Consult draft") != 1 {
			t.Fatalf("%s postgres has %d Consult draft rows", from, d.count(`SELECT COUNT(*) FROM calendar_events WHERE title = $1`, "Consult draft"))
		}
		var title, kind, location, notes, matterID string
		var starts, ends int64
		if err := d.app.Pool.QueryRow(`SELECT title, kind, starts_at, ends_at, location, notes, matter_id FROM calendar_events WHERE id = $1`, id).
			Scan(&title, &kind, &starts, &ends, &location, &notes, &matterID); err != nil {
			t.Fatal(err)
		}
		if title != "Consult draft" || kind != "client_meeting" || location != "Room 4" || notes != "Bring the file" || matterID != matter {
			t.Fatalf("%s persisted fields: %s %s %s %s %s", from, title, kind, location, notes, matterID)
		}
		if starts != domain.UnixMicroUTC(wantStart) || ends != domain.UnixMicroUTC(wantEnd) {
			t.Fatalf("%s persisted times %d %d, want %d %d", from, starts, ends, domain.UnixMicroUTC(wantStart), domain.UnixMicroUTC(wantEnd))
		}
		if n := d.count(`SELECT COUNT(*) FROM calendar_event_attendees WHERE event_id = $1`, id); n != 2 {
			t.Fatalf("%s persisted %d attendees, want 2", from, n)
		}
		reload := d.staff.must(http.StatusOK, "GET", saved.loc, nil).body
		if !strings.Contains(reload, "Consult draft") || !strings.Contains(reload, "4:00 PM") || !strings.Contains(reload, "4:30 PM") {
			t.Fatalf("%s reload missing local time:\n%s", from, reload)
		}
		if !strings.Contains(reload, "Ada Attorney") || !strings.Contains(reload, "Sam Staff") {
			t.Fatalf("%s reload missing participants:\n%s", from, reload)
		}
		d.staff.must(http.StatusSeeOther, "POST", saved.loc+"/delete", url.Values{"csrf": {d.staff.csrf}})
	}

	run("calendar", "/calendar")
	run("matter", "/calendar?matter_id="+matter)
}

// An invalid interval with an unavailable calendar matter filter still keeps the
// draft, writes nothing to Postgres, and does not 404.
func TestInvalidCalendarDraftUnavailableFilterPostgres(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Draft case", "", nil)
	missing := string(mustID(t))
	form := calendarForm(d.staff.csrf, matter, d.attyID)
	form.Set("cal_matter_id", missing)

	before := d.count(`SELECT COUNT(*) FROM calendar_events`)
	bad := d.staff.do("POST", "/calendar/events", form)
	if bad.code != http.StatusBadRequest {
		t.Fatalf("unavailable filter: %d %s", bad.code, bad.body)
	}
	if d.count(`SELECT COUNT(*) FROM calendar_events`) != before {
		t.Fatal("unavailable filter wrote a calendar_events row")
	}
	if !strings.Contains(bad.body, `action="/calendar/events"`) {
		t.Fatalf("unavailable filter left the form:\n%s", bad.body)
	}
	for _, c := range []struct{ field, want string }{
		{"title", "Consult draft"},
		{"starts_at", "2026-11-18T16:00"},
		{"ends_at", "2026-11-18T15:30"},
		{"matter_id", matter},
		{"location", "Room 4"},
		{"attend_me", "on"},
	} {
		if got := draftField(bad.body, c.field); got != c.want {
			t.Fatalf("draft lost %s: got %q want %q\n%s", c.field, got, c.want, bad.body)
		}
	}
	if draftField(bad.body, "kind") != "client_meeting" {
		t.Error("draft lost kind")
	}
	if !strings.Contains(bad.body, `value="`+d.attyID+`" selected`) {
		t.Error("draft lost the other attendee")
	}
	if !strings.Contains(bad.body, "Bring the file") || !strings.Contains(bad.body, "America/Chicago") {
		t.Error("draft lost notes or time zone")
	}
	if !strings.Contains(bad.body, "Ends must be after Starts.") {
		t.Errorf("plain guidance missing: %s", bad.body)
	}
	if !strings.Contains(bad.body, `id="new-event-ends"`) || !strings.Contains(bad.body, "autofocus") {
		t.Error("invalid end field is not focused")
	}
	if strings.Contains(bad.body, missing) {
		t.Errorf("unavailable filter leaked onto the page:\n%s", bad.body)
	}
}

// An unavailable selected matter keeps the draft, writes nothing to Postgres, and
// focuses the Matter picker with plain guidance.
func TestInvalidCalendarDraftUnavailableMatterPostgres(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Draft case", "", nil)
	missing := string(mustID(t))
	form := calendarForm(d.staff.csrf, missing, d.attyID)
	form.Set("ends_at", "2026-11-18T16:30")
	form.Set("cal_matter_id", matter)

	before := d.count(`SELECT COUNT(*) FROM calendar_events`)
	bad := d.staff.do("POST", "/calendar/events", form)
	if bad.code != http.StatusBadRequest {
		t.Fatalf("unavailable matter: %d %s", bad.code, bad.body)
	}
	if d.count(`SELECT COUNT(*) FROM calendar_events`) != before {
		t.Fatal("unavailable matter wrote a calendar_events row")
	}
	if !strings.Contains(bad.body, `action="/calendar/events"`) {
		t.Fatalf("unavailable matter left the form:\n%s", bad.body)
	}
	for _, c := range []struct{ field, want string }{
		{"title", "Consult draft"},
		{"starts_at", "2026-11-18T16:00"},
		{"ends_at", "2026-11-18T16:30"},
		{"matter_id", missing},
		{"location", "Room 4"},
		{"attend_me", "on"},
	} {
		if got := draftField(bad.body, c.field); got != c.want {
			t.Fatalf("draft lost %s: got %q want %q\n%s", c.field, got, c.want, bad.body)
		}
	}
	if !strings.Contains(bad.body, "Choose an available matter or leave Matter blank.") {
		t.Errorf("plain matter guidance missing: %s", bad.body)
	}
	if !strings.Contains(bad.body, `id="event-matter"`) || !strings.Contains(bad.body, `aria-invalid="true"`) || !strings.Contains(bad.body, "autofocus") {
		t.Errorf("matter picker is not marked invalid and focused:\n%s", bad.body)
	}
}

// The same invalid-then-correct path in headless Chrome, with persisted Postgres rows.
func TestInvalidCalendarDraftBrowser(t *testing.T) {
	out := os.Getenv("TOGAVSU_QC_DIR")
	mods := os.Getenv("PUPPETEER_CORE")
	if out == "" || mods == "" || os.Getenv("CHROME") == "" {
		t.Skip("TOGAVSU_QC_DIR, CHROME and PUPPETEER_CORE are required")
	}
	d := newDocs(t)
	matter, _ := d.matter("Draft case", "", nil)
	u, err := url.Parse(d.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var cookies []map[string]string
	for _, ck := range d.staff.http.Jar.Cookies(u) {
		cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
	}
	raw, err := json.Marshal(map[string]any{
		"base": d.srv.URL, "cookies": cookies, "out": out, "matter": matter, "attendee": d.attyID,
		"title": "Browser consult draft", "starts": "2026-11-18T16:00", "badEnds": "2026-11-18T15:30",
		"goodEnds": "2026-11-18T16:30", "location": "Room 4", "notes": "Bring the file",
		"opens": []map[string]string{{"name": "calendar", "path": "/calendar"}, {"name": "matter", "path": "/calendar?matter_id=" + matter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(plan, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "testdata/calendar-draft-browser.mjs", plan)
	cmd.Env = append(os.Environ(), "PUPPETEER_CORE="+mods, "CHROME="+os.Getenv("CHROME"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("calendar draft browser: %v\n%s", err, output)
	}
	if n := d.count(`SELECT COUNT(*) FROM calendar_events WHERE title = $1`, "Browser consult draft"); n != 2 {
		t.Fatalf("browser saved %d events, want 2", n)
	}
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	wantStart := domain.UnixMicroUTC(time.Date(2026, 11, 18, 16, 0, 0, 0, chicago).UTC())
	wantEnd := domain.UnixMicroUTC(time.Date(2026, 11, 18, 16, 30, 0, 0, chicago).UTC())
	rows, err := d.app.Pool.Query(`SELECT id, starts_at, ends_at, matter_id, location, notes FROM calendar_events WHERE title = $1`, "Browser consult draft")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, matterID, location, notes string
		var starts, ends int64
		if err := rows.Scan(&id, &starts, &ends, &matterID, &location, &notes); err != nil {
			t.Fatal(err)
		}
		if starts != wantStart || ends != wantEnd || matterID != matter || location != "Room 4" || notes != "Bring the file" {
			t.Fatalf("persisted browser event %s: %d %d %s %s %s", id, starts, ends, matterID, location, notes)
		}
		if n := d.count(`SELECT COUNT(*) FROM calendar_event_attendees WHERE event_id = $1`, id); n != 2 {
			t.Fatalf("browser event %s attendees %d", id, n)
		}
	}
}

// An empty matter list draws a matter id box. After a refused unavailable matter_id,
// Headless Chrome's matter-pick.js must keep the draft, the plain guidance, focus and
// aria-invalid on the live Matter select, and write nothing to Postgres.
func TestInvalidCalendarDraftEmptyMatterListBrowser(t *testing.T) {
	out := os.Getenv("TOGAVSU_QC_DIR")
	mods := os.Getenv("PUPPETEER_CORE")
	if out == "" || mods == "" || os.Getenv("CHROME") == "" {
		t.Skip("TOGAVSU_QC_DIR, CHROME and PUPPETEER_CORE are required")
	}
	d := newDocs(t)
	missing := string(mustID(t))
	page := d.staff.must(http.StatusOK, "GET", "/calendar", nil).body
	if !strings.Contains(page, `id="event-matter"`) || !strings.Contains(page, `list="event-matter-choices"`) {
		t.Fatalf("empty matter list did not draw the matter id box:\n%s", page)
	}
	u, err := url.Parse(d.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var cookies []map[string]string
	for _, ck := range d.staff.http.Jar.Cookies(u) {
		cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
	}
	raw, err := json.Marshal(map[string]any{
		"base": d.srv.URL, "cookies": cookies, "matter": missing,
		"title": "Empty list draft", "starts": "2026-11-18T16:00", "ends": "2026-11-18T16:30",
		"location": "Room 4", "notes": "Bring the file",
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(plan, raw, 0600); err != nil {
		t.Fatal(err)
	}
	before := d.count(`SELECT COUNT(*) FROM calendar_events`)
	cmd := exec.Command("node", "testdata/calendar-draft-empty-matter-browser.mjs", plan)
	cmd.Env = append(os.Environ(), "PUPPETEER_CORE="+mods, "CHROME="+os.Getenv("CHROME"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("empty matter list browser: %v\n%s", err, output)
	}
	if d.count(`SELECT COUNT(*) FROM calendar_events`) != before {
		t.Fatal("empty matter list draft wrote a calendar_events row")
	}
}
