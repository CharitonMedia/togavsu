package core

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/calfake"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The batch 3 calendar sync acceptance cases (PRD 6.8) on the running core. Each runs
// against the in-memory provider, the Google fake and the Graph fake
// (calsync_backends_pg_test.go).

// Synthetic credentials. Each carries a marker CAL-12 looks for everywhere.
const (
	googleKeyMarker = "SYNTHETIC-GOOGLE-PRIVATE-KEY-7f3a"
	msSecretMarker  = "SYNTHETIC-MS-CLIENT-SECRET-91c2"
	googleKey       = `{"type":"service_account","client_email":"togavsu-sync@example-law.iam.test","private_key":"` + googleKeyMarker + `"}`
	firmCalendar    = "firm-calendar@firm.example"
)

type syncSuite struct {
	*docs
	b       syncBackend
	firmCal string
	riley   *client
	rileyID string
	account string
	firm    string
}

func newSyncSuite(t *testing.T, b syncBackend) *syncSuite {
	t.Helper()
	d := newDocs(t, func(c *Config) {
		c.NoBackground = true
		c.CalendarProviders = b.connectors()
	})
	for _, email := range []string{"riley@firm.example", attyEmail, "sam@firm.example"} {
		b.addUser(email)
	}
	b.serve(d.srv.URL)
	s := &syncSuite{docs: d, b: b, firmCal: b.firmCalendar()}
	var id domain.ID
	s.riley, id = enrollUser(t, d.app, d.srv.URL, d.admin, "Riley Placeholder", "riley@firm.example", domain.RoleStaff)
	s.rileyID = string(id)
	acct := d.admin.must(http.StatusOK, "POST", "/api/v1/calendar/accounts", b.account())
	s.account = str(t, acct.json, "id")
	link := d.admin.must(http.StatusCreated, "POST", "/api/v1/calendar/links", map[string]any{"account_id": s.account, "calendar_id": s.firmCal})
	s.firm = str(t, link.json, "id")
	s.sync(d.admin, s.firm)
	return s
}

func (s *syncSuite) sync(c *client, link string) map[string]any {
	s.t.Helper()
	return c.must(http.StatusOK, "POST", "/api/v1/calendar/links/"+link+"/sync", map[string]any{}).json
}

func (s *syncSuite) setting(key string, value any) {
	s.t.Helper()
	s.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
}

// tablesHolding names the core tables with a row whose text holds marker.
func (s *syncSuite) tablesHolding(marker string) []string {
	s.t.Helper()
	super := s.superuser()
	rows, err := super.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema = 'core' AND table_type = 'BASE TABLE' ORDER BY table_name`)
	if err != nil {
		s.t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			s.t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if len(tables) < 10 {
		s.t.Fatalf("schema core lists %d tables", len(tables))
	}
	var out []string
	for _, table := range tables {
		var n int
		if err := super.QueryRow(`SELECT COUNT(*) FROM core.`+table+` t WHERE t::text LIKE '%' || $1 || '%'`, marker).Scan(&n); err != nil {
			s.t.Fatal(table, err)
		}
		if n != 0 {
			out = append(out, "core."+table)
		}
	}
	return out
}

func (s *syncSuite) at(days, hour int) string {
	d := time.Now().UTC().AddDate(0, 0, days)
	return time.Date(d.Year(), d.Month(), d.Day(), hour, 0, 0, 0, time.UTC).Format(time.RFC3339)
}

func (s *syncSuite) event(c *client, body map[string]any) string {
	s.t.Helper()
	return str(s.t, c.must(http.StatusCreated, "POST", "/api/v1/calendar-events", body).json, "id")
}

func (s *syncSuite) remote(cal, id string) calsync.Remote {
	s.t.Helper()
	r, ok := s.b.find(cal, id)
	if !ok {
		s.t.Fatalf("%s has no copy of %s", cal, id)
	}
	return r
}

func (s *syncSuite) summaries(record string) []string {
	s.t.Helper()
	rows, err := s.superuser().Query(`SELECT summary FROM core.events WHERE record_id = $1 ORDER BY created_at, id`, record)
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			s.t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func has(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// changedLine is the history line for a change made outside by by: it always names the
// outside calendar, and names the person only when the provider reports who made it.
func changedLine(b syncBackend, by string) string {
	if who := b.changedBy(by); who != "" {
		return "Changed in " + b.label() + " by " + who
	}
	return "Changed in " + b.label()
}

// CAL-05 (PRD 6.5), no editor reported: Google's and Microsoft's event APIs don't say who
// changed an event, so a change from either comes in with a history line that names the
// outside calendar and no one else; the in-memory provider is given no editor. On Google
// a later line may add the email from the Workspace audit log
// (TestCalendarSyncGoogleEditorLookup); this backend's admin can't read it.
func TestCalendarSyncChangeWithNoEditor(t *testing.T) {
	forEachBackend(t, testCalendarSyncChangeWithNoEditor)
}

func testCalendarSyncChangeWithNoEditor(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	editor := "riley@firm.example"
	if b.name() == "memory" {
		editor = ""
	}
	if b.changedBy(editor) != "" {
		t.Fatalf("%s reports an editor", b.name())
	}
	matter, _ := s.matter("Sample v. Placeholder", "avery@example.test", nil)
	hearing := s.event(s.staff, map[string]any{"title": "Status conference", "kind": "court_date", "matter_id": matter,
		"starts_at": s.at(8, 9), "ends_at": s.at(8, 10)})
	s.sync(s.admin, s.firm)
	moved := time.Now().UTC().AddDate(0, 0, 9).Truncate(time.Hour)
	s.b.outsideEdit(s.firmCal, s.remote(s.firmCal, hearing).ID, editor, func(x *calsync.Remote) {
		x.Start, x.End = moved, moved.Add(time.Hour)
	})
	s.sync(s.admin, s.firm)
	got := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+hearing, nil).json
	if got["starts_at"] != moved.Format(time.RFC3339) {
		t.Fatalf("CAL-05 event %v", got)
	}
	lines := s.summaries(hearing)
	if !has(lines, "Changed in "+b.label()) {
		t.Fatalf("CAL-05 history %v", lines)
	}
	for _, l := range lines {
		if strings.Contains(l, " by ") || strings.Contains(l, "@") {
			t.Fatalf("CAL-05 history names someone: %q", l)
		}
	}
}

// CAL-01 to CAL-06, CAL-07, CAL-10 and CAL-11 through the API on Postgres; CAL-06 is
// the Microsoft run, whose pulls follow Graph delta links.
func TestCalendarSyncAcceptance(t *testing.T) { forEachBackend(t, testCalendarSyncAcceptance) }

func testCalendarSyncAcceptance(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	firmCalendar := s.firmCal
	matter, _ := s.matter("Sample v. Placeholder", "avery@example.test", nil)
	number := str(t, s.admin.must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil).json, "number")

	// CAL-01: Google first; a failed database write deletes the Google event and saves nothing.
	hearing := s.event(s.staff, map[string]any{"title": "Motion hearing", "kind": "court_date", "matter_id": matter,
		"starts_at": s.at(7, 15), "ends_at": s.at(7, 16), "location": "Testcounty Courthouse", "notes": "Work product: cross outline",
		"attendee_user_ids": []string{s.attyID}})
	r := s.remote(firmCalendar, hearing)
	if r.Title != "Motion hearing" || !strings.Contains(r.Description, "Matter "+number) || strings.Contains(r.Description, "cross outline") {
		t.Fatalf("CAL-10 title_and_matter sent %+v", r)
	}
	super := s.superuser()
	for _, q := range []string{
		`CREATE FUNCTION core.calsync_test_save() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.title = 'Breaks the save' THEN RAISE EXCEPTION 'synthetic calendar write failure'; END IF; RETURN NEW; END $$`,
		`CREATE TRIGGER calsync_test BEFORE INSERT ON core.calendar_events FOR EACH ROW EXECUTE FUNCTION core.calsync_test_save()`,
	} {
		if _, err := super.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	before := len(s.b.calls())
	events := s.count(`SELECT COUNT(*) FROM calendar_events`)
	if res := s.staff.do("POST", "/api/v1/calendar-events", map[string]any{"title": "Breaks the save", "kind": "client_meeting",
		"starts_at": s.at(8, 15), "ends_at": s.at(8, 16)}); res.code < http.StatusInternalServerError {
		t.Fatalf("save with a failing database write: %d %s", res.code, res.body)
	}
	var ops []string
	for _, c := range s.b.calls()[before:] {
		ops = append(ops, c.Op)
	}
	if strings.Join(ops, ",") != "insert,delete" || s.count(`SELECT COUNT(*) FROM calendar_events`) != events {
		t.Fatalf("CAL-01 Google calls %v, events %d", ops, s.count(`SELECT COUNT(*) FROM calendar_events`))
	}
	if s.count(`SELECT COUNT(*) FROM calendar_event_copies WHERE event_id NOT IN (SELECT id FROM calendar_events)`) != 0 {
		t.Fatal("a copy row outlived the failed save")
	}
	// A bulk save whose second item fails rolls back the first too, and the first
	// item's Google copy is deleted again.
	before = len(s.b.calls())
	batch := map[string]any{"items": []any{
		map[string]any{"title": "Bulk first", "kind": "client_meeting", "starts_at": s.at(8, 9), "ends_at": s.at(8, 10)},
		map[string]any{"title": "Breaks the save", "kind": "client_meeting", "starts_at": s.at(8, 11), "ends_at": s.at(8, 12)},
	}}
	if res := s.staff.do("POST", "/api/v1/calendar-events:bulk", batch, "Idempotency-Key", "calsync-bulk-1"); res.code < http.StatusInternalServerError {
		t.Fatalf("bulk with a failing item: %d %s", res.code, res.body)
	}
	for _, r := range s.b.events(firmCalendar) {
		if r.Title == "Bulk first" || r.Title == "Breaks the save" {
			t.Fatalf("CAL-01 %q outlived the rolled-back bulk save", r.Title)
		}
	}
	if s.count(`SELECT COUNT(*) FROM calendar_events`) != events {
		t.Fatal("the bulk save left rows")
	}

	// CAL-02: Google refuses the patch; the update rolls back and the message shows.
	s.b.failNext("patch", "Rate Limit Exceeded")
	res := s.staff.do("PATCH", "/api/v1/calendar-events/"+hearing, map[string]any{"starts_at": s.at(9, 15), "ends_at": s.at(9, 16)})
	if res.code != http.StatusConflict || !strings.Contains(res.body, "Rate Limit Exceeded") {
		t.Fatalf("CAL-02 %d %s", res.code, res.body)
	}
	if got := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+hearing, nil).json["starts_at"]; got != s.at(7, 15) {
		t.Fatalf("CAL-02 the update stayed: %v", got)
	}

	// CAL-03: delete goes to Google first; already gone counts as success.
	call := s.event(s.staff, map[string]any{"title": "Status call", "kind": "client_meeting", "starts_at": s.at(10, 15), "ends_at": s.at(10, 16)})
	s.b.outsideDelete(firmCalendar, s.remote(firmCalendar, call).ID, "riley@firm.example")
	s.staff.must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+call, nil)
	other := s.event(s.staff, map[string]any{"title": "Second call", "kind": "client_meeting", "starts_at": s.at(10, 17), "ends_at": s.at(10, 18)})
	s.staff.must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+other, nil)
	if _, ok := s.b.find(firmCalendar, other); ok {
		t.Fatal("CAL-03 Google kept the deleted event")
	}

	// CAL-04: paused saves stay local, marked not sent, and go out in order.
	s.setting(calsync.SettingPaused, true)
	before = len(s.b.calls())
	first := s.event(s.staff, map[string]any{"title": "First while paused", "kind": "client_meeting", "starts_at": s.at(11, 15), "ends_at": s.at(11, 16)})
	s.staff.must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+hearing, map[string]any{"title": "Motion hearing, renamed"})
	if got := s.count(`SELECT COUNT(*) FROM calendar_event_copies WHERE state = 'not_sent'`); got != 2 {
		t.Fatalf("CAL-04 %d copies not sent", got)
	}
	for _, c := range s.b.calls()[before:] {
		if c.Op != "list" {
			t.Fatalf("CAL-04 Google got %s while paused", c.Op)
		}
	}
	s.setting(calsync.SettingPaused, false)
	s.sync(s.admin, s.firm)
	var replay []string
	for _, c := range s.b.calls()[before:] {
		if c.Op == "insert" || c.Op == "patch" {
			replay = append(replay, c.Title)
		}
	}
	if strings.Join(replay, "|") != "First while paused|Motion hearing, renamed" {
		t.Fatalf("CAL-04 replay %v", replay)
	}
	if s.count(`SELECT COUNT(*) FROM calendar_event_copies WHERE state = 'not_sent'`) != 0 {
		t.Fatal("CAL-04 copies still not sent")
	}
	_ = first

	// CAL-05: a time change in Google comes in with a history entry; notes stay.
	moved := time.Now().UTC().AddDate(0, 0, 12).Truncate(time.Hour)
	s.b.outsideEdit(firmCalendar, s.remote(firmCalendar, hearing).ID, "riley@firm.example", func(x *calsync.Remote) {
		x.Start, x.End, x.Description = moved, moved.Add(time.Hour), "Outside text never comes in"
	})
	s.sync(s.admin, s.firm)
	got := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+hearing, nil).json
	if got["starts_at"] != moved.Format(time.RFC3339) || got["notes"] != "Work product: cross outline" || got["matter_id"] != matter {
		t.Fatalf("CAL-05 event %v", got)
	}
	if !has(s.summaries(hearing), changedLine(b, "riley@firm.example")) {
		t.Fatalf("CAL-05 history %v", s.summaries(hearing))
	}

	// CAL-07: a court date deleted in Google is put back with notices; a client meeting
	// is deleted and restorable.
	meeting := s.event(s.staff, map[string]any{"title": "Meeting with Avery Sample", "kind": "client_meeting", "matter_id": matter,
		"starts_at": s.at(13, 15), "ends_at": s.at(13, 16)})
	for _, id := range []string{hearing, meeting} {
		s.b.outsideDelete(firmCalendar, s.remote(firmCalendar, id).ID, "riley@firm.example")
	}
	pull := s.sync(s.admin, s.firm)
	if pull["put_back"] != float64(1) || pull["removed"] != float64(1) {
		t.Fatalf("CAL-07 pull %v", pull)
	}
	s.remote(firmCalendar, hearing)
	notice := "A court date was deleted in " + b.label() + " and Togavsu put it back."
	if n := s.count(`SELECT COUNT(*) FROM calendar_notices WHERE body = '` + notice + `' AND user_id IN ('` + s.staffID + `', '` + s.attyID + `')`); n != 2 {
		t.Fatalf("CAL-07 notices to the owner and responsible attorney: %d", n)
	}
	s.staff.must(http.StatusNotFound, "GET", "/api/v1/calendar-events/"+meeting, nil)
	gone := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar/deleted-events", nil).json["data"].([]any)
	if len(gone) != 1 || gone[0].(map[string]any)["calendar_event_id"] != meeting {
		t.Fatalf("CAL-07 deleted list %v", gone)
	}
	back := s.staff.must(http.StatusOK, "POST", "/api/v1/calendar/deleted-events/"+meeting+"/restore", map[string]any{}).json
	if back["id"] != meeting || back["matter_id"] != matter {
		t.Fatalf("CAL-07 restored %v", back)
	}
	s.remote(firmCalendar, meeting)

	// CAL-10: busy_only sends no title, full sends the notes.
	s.setting(calsync.SettingDetail, "busy_only")
	busy := s.event(s.staff, map[string]any{"title": "Private strategy", "kind": "block", "starts_at": s.at(14, 15), "ends_at": s.at(14, 16), "notes": "Theory"})
	if r := s.remote(firmCalendar, busy); r.Title != "Busy" || r.Description != "" {
		t.Fatalf("CAL-10 busy_only sent %+v", r)
	}
	s.setting(calsync.SettingDetail, "full")
	full := s.event(s.staff, map[string]any{"title": "Full detail", "kind": "block", "starts_at": s.at(14, 17), "ends_at": s.at(14, 18), "notes": "Visible notes"})
	if r := s.remote(firmCalendar, full); !strings.Contains(r.Description, "Visible notes") {
		t.Fatalf("CAL-10 full sent %+v", r)
	}
	s.setting(calsync.SettingDetail, "title_and_matter")

	// CAL-11: a recurring series comes in only inside the window.
	s.setting(calsync.SettingWindowAhead, 30)
	s.setting(calsync.SettingWindowBack, 7)
	start := time.Now().UTC().AddDate(0, 0, -21).Truncate(time.Hour)
	s.b.outsideSeries(firmCalendar, calsync.Remote{Title: "Weekly docket review", Start: start, End: start.Add(time.Hour)}, 7*24*time.Hour, 12, "admin@firm.example")
	s.sync(s.admin, s.firm)
	n := s.count(`SELECT COUNT(*) FROM calendar_events WHERE title = 'Weekly docket review'`)
	from, to := time.Now().UTC().AddDate(0, 0, -7), time.Now().UTC().AddDate(0, 0, 30)
	want := 0
	for i := range 12 {
		at := start.Add(time.Duration(i) * 7 * 24 * time.Hour)
		if at.Before(to) && at.Add(time.Hour).After(from) {
			want++
		}
	}
	if n != want || want == 0 {
		t.Fatalf("CAL-11 %d instances came in, want %d", n, want)
	}
	if s.count(`SELECT COUNT(*) FROM calendar_events WHERE title = 'Weekly docket review' AND origin = 'external' AND kind = 'other' AND matter_id IS NULL`) != n {
		t.Fatal("CAL-11 firm outside events are firm events of kind other with no matter")
	}
	// Staff see a firm calendar outside event with its title.
	list := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external&from_time="+from.Format(time.RFC3339)+"&to_time="+to.Format(time.RFC3339), nil).json["data"].([]any)
	if len(list) != n || list[0].(map[string]any)["title"] != "Weekly docket review" {
		t.Fatalf("origin=external list %v", list)
	}
}

// CAL-08 and CORE-45: an event only on Riley's calendar is busy to others with no
// title, counts in busy blocks, and Riley links it to 2026-0001.
func TestCalendarSyncOutsideOnlyEvents(t *testing.T) {
	forEachBackend(t, testCalendarSyncOutsideOnlyEvents)
}

func testCalendarSyncOutsideOnlyEvents(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	firmCalendar := s.firmCal
	matter, _ := s.matter("Sample v. Placeholder", "avery@example.test", nil)
	link := s.riley.must(http.StatusCreated, "POST", "/api/v1/calendar/links", map[string]any{"account_id": s.account, "owner_user_id": s.rileyID}).json
	if link["calendar_id"] != "riley@firm.example" {
		t.Fatalf("default calendar %v", link["calendar_id"])
	}
	rileyLink := str(t, link, "id")
	s.sync(s.riley, rileyLink)
	day := time.Now().UTC().AddDate(0, 0, 9).Truncate(24 * time.Hour)
	s.b.outsideAdd("riley@firm.example", calsync.Remote{Title: "Dentist", Location: "Main Street", Start: day.Add(15 * time.Hour), End: day.Add(16 * time.Hour)}, "riley@firm.example")
	s.sync(s.riley, rileyLink)
	window := "&from_time=" + day.Format(time.RFC3339) + "&to_time=" + day.AddDate(0, 0, 1).Format(time.RFC3339)
	mine := s.riley.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external"+window, nil).json["data"].([]any)
	if len(mine) != 1 || mine[0].(map[string]any)["title"] != "Dentist" {
		t.Fatalf("Riley's view %v", mine)
	}
	id := mine[0].(map[string]any)["id"].(string)
	for _, c := range []*client{s.admin, s.staff, s.atty} {
		e := c.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+id, nil).json
		if e["title"] != "Busy" || e["location"] != "" || e["external_busy_only"] != true || e["origin"] != "external" {
			t.Fatalf("others see %v", e)
		}
		if strings.Contains(c.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external"+window, nil).body, "Dentist") {
			t.Fatal("the outside title reached another user")
		}
	}
	s.staff.must(http.StatusForbidden, "PATCH", "/api/v1/calendar-events/"+id, map[string]any{"title": "Peek"})
	// Riley edits her own event; the firm's activity feed still shows only Busy.
	s.riley.must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+id, map[string]any{"location": "Main Street, suite 2"})
	if feed := s.staff.must(http.StatusOK, "GET", "/api/v1/events", nil).body; strings.Contains(feed, "Dentist") || strings.Contains(feed, "Main Street") {
		t.Fatalf("the activity feed shows Riley's own event: %s", feed)
	}
	busy := s.admin.must(http.StatusOK, "GET", "/api/v1/calendar-events?view=busy&user_id="+s.rileyID+window, nil)
	if blocks := busy.json["data"].([]any); len(blocks) != 1 || strings.Contains(busy.body, "Dentist") {
		t.Fatalf("CORE-45 busy blocks %s", busy.body)
	}
	// Available dates are for attorneys: the attorney's own outside all-afternoon event
	// takes that day.
	atty := s.atty.must(http.StatusCreated, "POST", "/api/v1/calendar/links", map[string]any{"account_id": s.account, "owner_user_id": s.attyID}).json
	s.sync(s.atty, str(t, atty, "id"))
	s.b.outsideAdd(str(t, atty, "calendar_id"), calsync.Remote{Title: "Bar lunch", Start: day.Add(9 * time.Hour), End: day.Add(20 * time.Hour)}, "ada@firm.example")
	s.sync(s.atty, str(t, atty, "id"))
	avail := s.admin.must(http.StatusOK, "POST", "/api/v1/calendar/available-dates", map[string]any{"user_id": s.attyID,
		"start_date": day.AddDate(0, 0, -1).Format("2006-01-02"), "end_date": day.AddDate(0, 0, 1).Format("2006-01-02")})
	if strings.Contains(avail.body, day.Format("2006-01-02")) || strings.Contains(avail.body, "Bar lunch") {
		t.Fatalf("CORE-45 available dates %s", avail.body)
	}
	linked := s.riley.must(http.StatusOK, "POST", "/api/v1/calendar/events/"+id+"/link-matter", map[string]any{"matter_id": matter, "kind": "client_meeting"}).json
	if linked["origin"] != "togavsu" || linked["matter_id"] != matter || linked["external_busy_only"] != false {
		t.Fatalf("linked %v", linked)
	}
	if e := s.atty.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+id, nil).json; e["title"] != "Dentist" {
		t.Fatalf("after linking %v", e)
	}
	if r := s.remote(firmCalendar, id); r.Title != "Dentist" {
		t.Fatalf("firm copy %+v", r)
	}
	if r := s.remote("riley@firm.example", id); r.TogavsuID != id {
		t.Fatalf("Riley's copy %+v", r)
	}
}

// CAL-09 and walls: a walled matter's event is Busy on the firm calendar and outside
// the wall; a user outside the wall can't read, link to or restore it.
func TestCalendarSyncWalls(t *testing.T) { forEachBackend(t, testCalendarSyncWalls) }

func testCalendarSyncWalls(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	firmCalendar := s.firmCal
	sealed, _ := s.matter("Sealed Guardianship", "sealed@example.test", nil)
	s.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+sealed+"/wall", map[string]any{"user_ids": []string{s.adminID, s.attyID}})
	attyLink := s.admin.must(http.StatusCreated, "POST", "/api/v1/calendar/links", map[string]any{"account_id": s.account, "owner_user_id": s.attyID}).json
	rileyLink := s.admin.must(http.StatusCreated, "POST", "/api/v1/calendar/links", map[string]any{"account_id": s.account, "owner_user_id": s.rileyID}).json
	s.sync(s.admin, str(t, attyLink, "id"))
	s.sync(s.admin, str(t, rileyLink, "id"))
	id := s.event(s.atty, map[string]any{"title": "Guardianship hearing", "kind": "court_date", "matter_id": sealed,
		"starts_at": s.at(6, 15), "ends_at": s.at(6, 16), "location": "Testcounty Courthouse", "notes": "Sealed notes",
		"attendee_user_ids": []string{s.attyID, s.rileyID}})
	for _, cal := range []string{firmCalendar, "riley@firm.example"} {
		if r := s.remote(cal, id); r.Title != "Busy" || r.Location != "" || r.Description != "" {
			t.Fatalf("CAL-09 %s holds %+v", cal, r)
		}
	}
	if r := s.remote(str(t, attyLink, "calendar_id"), id); r.Title != "Guardianship hearing" {
		t.Fatalf("CAL-09 inside the wall %+v", r)
	}
	for _, c := range s.b.calls() {
		if c.Calendar != str(t, attyLink, "calendar_id") && strings.Contains(c.Title+c.Description+c.Location, "Guardianship") {
			t.Fatalf("CAL-09 %s received the walled title", c.Calendar)
		}
	}
	s.riley.must(http.StatusNotFound, "GET", "/api/v1/calendar-events/"+id, nil)
	// Riley can't link an outside event to the walled matter.
	day := time.Now().UTC().AddDate(0, 0, 5).Truncate(24 * time.Hour)
	s.b.outsideAdd("riley@firm.example", calsync.Remote{Title: "Call", Start: day.Add(14 * time.Hour), End: day.Add(15 * time.Hour)}, "riley@firm.example")
	s.sync(s.riley, str(t, rileyLink, "id"))
	ext := s.riley.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external", nil).json["data"].([]any)
	if len(ext) != 1 {
		t.Fatalf("Riley's outside events %v", ext)
	}
	res := s.riley.do("POST", "/api/v1/calendar/events/"+ext[0].(map[string]any)["id"].(string)+"/link-matter", map[string]any{"matter_id": sealed, "kind": "other"})
	if res.code != http.StatusNotFound || strings.Contains(res.body, "Sealed") {
		t.Fatalf("link to a walled matter: %d %s", res.code, res.body)
	}
	// A walled event deleted outside stays behind the wall in the deleted list.
	gone := s.event(s.atty, map[string]any{"title": "Guardianship meeting", "kind": "client_meeting", "matter_id": sealed,
		"starts_at": s.at(6, 17), "ends_at": s.at(6, 18)})
	s.b.outsideDelete(firmCalendar, s.remote(firmCalendar, gone).ID, "ada@firm.example")
	s.sync(s.admin, s.firm)
	if body := s.riley.must(http.StatusOK, "GET", "/api/v1/calendar/deleted-events", nil).body; strings.Contains(body, gone) || strings.Contains(body, "Guardianship") {
		t.Fatalf("Riley sees the walled deleted event: %s", body)
	}
	s.riley.must(http.StatusNotFound, "POST", "/api/v1/calendar/deleted-events/"+gone+"/restore", map[string]any{})
	if body := s.atty.must(http.StatusOK, "GET", "/api/v1/calendar/deleted-events", nil).body; !strings.Contains(body, gone) {
		t.Fatal("the attorney inside the wall can't see it")
	}
	// Staff can't manage accounts or other people's links.
	s.staff.must(http.StatusForbidden, "GET", "/api/v1/calendar/accounts", nil)
	s.staff.must(http.StatusForbidden, "POST", "/api/v1/calendar/links", map[string]any{"account_id": s.account, "owner_user_id": s.attyID})
	s.staff.must(http.StatusNotFound, "POST", "/api/v1/calendar/links/"+s.firm+"/sync", map[string]any{})
}

// syncLog collects the process log while a test runs.
type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// CAL-12: no calendar table, other table, log, page or response holds the service
// account key or the client secret; only the sealed settings store has them, sealed.
func TestCalendarSyncCredentialsStaySealed(t *testing.T) {
	forEachBackend(t, testCalendarSyncCredentialsStaySealed)
}

func testCalendarSyncCredentialsStaySealed(t *testing.T, b syncBackend) {
	logs := &syncLog{}
	was := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(was) })
	s := newSyncSuite(t, b)
	otherAccount, otherMarker := b.other()
	markers := append(b.markers(), otherMarker)
	leaks := func(text string) bool {
		for _, m := range markers {
			if strings.Contains(text, m) {
				return true
			}
		}
		return false
	}
	var bodies []string
	keep := func(r resp) { bodies = append(bodies, r.body) }
	keep(s.admin.must(http.StatusOK, "POST", "/api/v1/calendar/accounts", otherAccount))
	keep(s.admin.must(http.StatusOK, "GET", "/api/v1/calendar/accounts", nil))
	keep(s.admin.must(http.StatusOK, "GET", "/api/v1/calendar/links", nil))
	keep(s.admin.must(http.StatusOK, "POST", "/api/v1/calendar/links/"+s.firm+"/test", map[string]any{}))
	keep(s.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+calsync.SecretGoogle, nil))
	keep(s.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+calsync.SecretMicrosoft, nil))
	keep(s.admin.must(http.StatusOK, "GET", "/calendar/connected", nil))
	keep(s.admin.must(http.StatusOK, "GET", "/admin?tab=calendar", nil))
	s.event(s.staff, map[string]any{"title": "Pushed", "kind": "other", "starts_at": s.at(3, 15), "ends_at": s.at(3, 16)})
	s.b.failNext("insert", "Synthetic refusal")
	keep(s.staff.do("POST", "/api/v1/calendar-events", map[string]any{"title": "Refused", "kind": "other", "starts_at": s.at(3, 17), "ends_at": s.at(3, 18)}))
	for _, body := range bodies {
		if leaks(body) {
			t.Fatalf("CAL-12 a response holds a credential: %s", body)
		}
	}
	if leaks(logs.String()) {
		t.Fatal("CAL-12 the log holds a credential")
	}
	for _, marker := range markers {
		if held := s.tablesHolding(marker); len(held) != 0 {
			t.Fatalf("CAL-12 %v hold a credential in plain text", held)
		}
	}
	super := s.superuser()
	var sealedKey string
	if err := super.QueryRow(`SELECT value FROM core.settings WHERE key = $1`, calsync.SecretGoogle).Scan(&sealedKey); err != nil || !strings.HasPrefix(sealedKey, "enc:") {
		t.Fatalf("CAL-12 the Google key is not sealed: %v", err)
	}
	// Sync audit rows never hold event notes.
	s.event(s.staff, map[string]any{"title": "Noted", "kind": "other", "starts_at": s.at(4, 15), "ends_at": s.at(4, 16), "notes": "SYNTHETIC-NOTE-c0de"})
	if n := s.count(`SELECT COUNT(*) FROM audit_log WHERE entity IN ('calendar_link', 'calendar_account') AND (new_value LIKE '%SYNTHETIC-NOTE%' OR old_value LIKE '%SYNTHETIC-NOTE%')`); n != 0 {
		t.Fatal("sync audit rows hold event notes")
	}
	if n := s.count(`SELECT COUNT(*) FROM audit_log WHERE entity = 'calendar_link' AND field IN ('push', 'pull', 'failure')`); n < 3 {
		t.Fatalf("pushes, pulls and failures are audited: %d rows", n)
	}
}

// CAL-13: every calendar sync action works through its API endpoint and MCP tool.
func TestCalendarSyncMCPTools(t *testing.T) { forEachBackend(t, testCalendarSyncMCPTools) }

func testCalendarSyncMCPTools(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	matter, _ := s.matter("Sample v. Placeholder", "avery@example.test", nil)
	tool := func(c *client, name string, args map[string]any) map[string]any {
		t.Helper()
		r := c.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		result, ok := r.json["result"].(map[string]any)
		if !ok || result["isError"] == true {
			t.Fatalf("%s: %s", name, r.body)
		}
		return result
	}
	if out := tool(s.admin, "listCalendarLinks", map[string]any{}); !strings.Contains(mcpText(out), s.firm) {
		t.Fatalf("listCalendarLinks %v", out)
	}
	if out := tool(s.admin, "listCalendarAccounts", map[string]any{}); strings.Contains(mcpText(out), b.markers()[0]) || !strings.Contains(mcpText(out), s.account) {
		t.Fatalf("listCalendarAccounts %v", out)
	}
	s.b.outsideAdd(s.firmCal, calsync.Remote{Title: "Office closed", Start: time.Now().UTC().AddDate(0, 0, 4), End: time.Now().UTC().AddDate(0, 0, 4).Add(time.Hour)}, "admin@firm.example")
	if out := tool(s.admin, "syncCalendarLink", map[string]any{"path": map[string]any{"link_id": s.firm}, "body": map[string]any{}}); !strings.Contains(mcpText(out), `"added":1`) {
		t.Fatalf("syncCalendarLink %v", out)
	}
	ext := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external", nil).json["data"].([]any)
	id := ext[0].(map[string]any)["id"].(string)
	if out := tool(s.staff, "linkExternalEvent", map[string]any{"path": map[string]any{"calendar_event_id": id}, "body": map[string]any{"matter_id": matter, "kind": "other"}}); !strings.Contains(mcpText(out), `"origin":"togavsu"`) {
		t.Fatalf("linkExternalEvent %v", out)
	}
	if out := tool(s.admin, "testCalendarLink", map[string]any{"path": map[string]any{"link_id": s.firm}, "body": map[string]any{}}); !strings.Contains(mcpText(out), `"ok":true`) {
		t.Fatalf("testCalendarLink %v", out)
	}
	tool(s.admin, "listDeletedCalendarEvents", map[string]any{})
	link := tool(s.admin, "saveCalendarLink", map[string]any{"body": map[string]any{"account_id": s.account, "owner_user_id": s.rileyID}})
	if !strings.Contains(mcpText(link), "riley@firm.example") {
		t.Fatalf("saveCalendarLink %v", link)
	}
}

// mcpText is the text content of a tool result.
func mcpText(result map[string]any) string {
	var b strings.Builder
	content, _ := result["content"].([]any)
	for _, c := range content {
		if m, ok := c.(map[string]any); ok {
			if s, ok := m["text"].(string); ok {
				b.WriteString(strings.ReplaceAll(s, ": ", ":"))
			}
		}
	}
	return b.String()
}

// htmlForm is one form on a rendered page: where it posts and the fields it carries.
type htmlForm struct {
	Method, Action string
	Fields         url.Values
	Text           string
}

// pageForms parses every form on a page the way a browser would submit it: inputs with
// their values (checked radios and checkboxes only), each select's selected or first
// option, and textareas.
func pageForms(t *testing.T, body string) []htmlForm {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	attr := func(n *html.Node, k string) (string, bool) {
		for _, a := range n.Attr {
			if a.Key == k {
				return a.Val, true
			}
		}
		return "", false
	}
	text := func(n *html.Node) string {
		var b strings.Builder
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if n.Type == html.TextNode {
				b.WriteString(n.Data)
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(n)
		return b.String()
	}
	var out []htmlForm
	var collect func(*html.Node, *htmlForm)
	collect = func(n *html.Node, f *htmlForm) {
		if n.Type == html.ElementNode {
			name, named := attr(n, "name")
			switch n.Data {
			case "input":
				typ, _ := attr(n, "type")
				val, _ := attr(n, "value")
				_, checked := attr(n, "checked")
				if named && ((typ != "radio" && typ != "checkbox") || checked) && typ != "submit" {
					f.Fields.Add(name, val)
				}
			case "textarea":
				if named {
					f.Fields.Add(name, text(n))
				}
			case "select":
				if named {
					var first, chosen string
					var seen, picked bool
					var opts func(*html.Node)
					opts = func(o *html.Node) {
						if o.Type == html.ElementNode && o.Data == "option" {
							v, ok := attr(o, "value")
							if !ok {
								v = text(o)
							}
							if !seen {
								first, seen = v, true
							}
							if _, sel := attr(o, "selected"); sel && !picked {
								chosen, picked = v, true
							}
						}
						for c := o.FirstChild; c != nil; c = c.NextSibling {
							opts(c)
						}
					}
					opts(n)
					if !picked {
						chosen = first
					}
					f.Fields.Add(name, chosen)
				}
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c, f)
		}
	}
	var find func(*html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "form" {
			method, _ := attr(n, "method")
			action, _ := attr(n, "action")
			f := htmlForm{Method: strings.ToUpper(method), Action: action, Fields: url.Values{}, Text: text(n)}
			if f.Method == "" {
				f.Method = "GET"
			}
			collect(n, &f)
			out = append(out, f)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	return out
}

// form finds the form on page posting to action whose text holds button.
func form(t *testing.T, body, action, button string) htmlForm {
	t.Helper()
	for _, f := range pageForms(t, body) {
		if f.Action == action && strings.Contains(f.Text, button) {
			return f
		}
	}
	t.Fatalf("no form to %s with %q on the page", action, button)
	return htmlForm{}
}

// submit posts exactly the fields f carries, with the given ones filled in, and expects
// a plain HTML result page, never JSON.
func submit(t *testing.T, c *client, f htmlForm, fill map[string]string, want int) resp {
	t.Helper()
	v := url.Values{}
	for k, vals := range f.Fields {
		v[k] = append([]string(nil), vals...)
	}
	for k, val := range fill {
		if _, ok := v[k]; !ok {
			t.Fatalf("the form to %s has no field %s", f.Action, k)
		}
		v.Set(k, val)
	}
	var r resp
	if f.Method == "GET" {
		// A browser sends a GET form's fields in the address.
		r = c.do("GET", f.Action+"?"+v.Encode(), nil)
	} else {
		r = c.do(f.Method, f.Action, v, "X-CSRF-Token", "")
	}
	if r.code != want {
		t.Fatalf("%s %s: %d %s", f.Method, f.Action, r.code, r.body)
	}
	if strings.HasPrefix(strings.TrimSpace(r.body), "{") || !strings.Contains(r.body, "<html") {
		t.Fatalf("%s %s answered with no page: %s", f.Method, f.Action, r.body)
	}
	return r
}

// Every Connected calendars screen works from its own forms in a browser: the admin
// connects accounts and links calendars, tests and syncs them; Riley picks her own
// calendar, links an outside event to a matter and restores a deleted one; the calendar
// filters by origin.
func TestCalendarSyncScreens(t *testing.T) {
	fake := calfake.New()
	d := newDocs(t, func(c *Config) {
		c.NoBackground = true
		c.CalendarProviders = map[string]calsync.Connector{calsync.ProviderGoogle: fake.Connector(), calsync.ProviderMicrosoft: fake.Connector()}
	})
	riley, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Riley Placeholder", "riley@firm.example", domain.RoleStaff)
	matter, _ := d.matter("Sample v. Placeholder", "avery@example.test", nil)
	number := str(t, d.admin.must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil).json, "number")

	page := d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	// A refused form says why at the top, in a sentence.
	bad := submit(t, d.admin, form(t, page, "/calendar/connected/accounts", "Save Google account"), map[string]string{"secret": "not a key"}, http.StatusBadRequest)
	if !strings.Contains(bad.body, "Paste the whole JSON key file Google gave you for the service account.") {
		t.Fatalf("refused account form: %s", bad.body)
	}
	done := submit(t, d.admin, form(t, page, "/calendar/connected/accounts", "Save Google account"),
		map[string]string{"secret": googleKey, "delegated_admin": "admin@firm.example"}, http.StatusOK)
	if !strings.Contains(done.body, "Google Calendar is connected") || !strings.Contains(done.body, `href="/calendar/connected"`) || strings.Contains(done.body, googleKeyMarker) {
		t.Fatalf("account result %s", done.body)
	}
	page = d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	if !strings.Contains(page, "togavsu-sync@example-law.iam.test") || strings.Contains(page, googleKeyMarker) {
		t.Fatal("the page doesn't show the service account email, or shows the key")
	}
	submit(t, d.admin, form(t, page, "/calendar/connected/accounts", "Save Microsoft 365 account"),
		map[string]string{"tenant_id": "tenant-synthetic", "client_id": "client-synthetic", "secret": msSecretMarker}, http.StatusOK)
	page = d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	linked := submit(t, d.admin, form(t, page, "/calendar/connected/links", "Link firm calendar"), map[string]string{"calendar_id": firmCalendar}, http.StatusOK)
	if !strings.Contains(linked.body, "The firm calendar is linked") {
		t.Fatalf("firm link result %s", linked.body)
	}
	page = d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	var firmID string
	for _, f := range pageForms(t, page) {
		if strings.HasSuffix(f.Action, "/test") && firmID == "" {
			firmID = strings.TrimSuffix(strings.TrimPrefix(f.Action, "/calendar/connected/links/"), "/test")
		}
	}
	tested := submit(t, d.admin, form(t, page, "/calendar/connected/links/"+firmID+"/test", "Test"), nil, http.StatusOK)
	if !strings.Contains(tested.body, "The test worked") || !strings.Contains(tested.body, "wrote and deleted a test event") {
		t.Fatalf("test result %s", tested.body)
	}
	synced := submit(t, d.admin, form(t, page, "/calendar/connected/links/"+firmID+"/sync", "Sync now"), nil, http.StatusOK)
	if !strings.Contains(synced.body, "The calendar is up to date") {
		t.Fatalf("sync result %s", synced.body)
	}
	// The admin sets Riley's calendar from the people table; names, not ids, label it.
	if !strings.Contains(page, "Link Riley Placeholder&#39;s calendar") {
		t.Fatal("people table has no row for Riley Placeholder")
	}
	submit(t, d.admin, form(t, page, "/calendar/connected/links", "Link Riley Placeholder's calendar"), nil, http.StatusOK)
	// CORE-46: the Calendar tab heads the group and points to this page; My settings
	// points each person to their own calendar.
	tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=calendar", nil).body
	if !strings.Contains(tab, `<h3 class="setting-group">Connected calendars</h3>`) || !strings.Contains(tab, `href="/calendar/connected"`) ||
		!strings.Contains(tab, "What outside calendars show") || strings.Contains(tab, googleKeyMarker) {
		t.Fatal("the Calendar tab has no Connected calendars group")
	}
	if me := riley.must(http.StatusOK, "GET", "/me/settings", nil).body; !strings.Contains(me, `href="/calendar/connected#mine"`) {
		t.Fatal("My settings has no link to the person's own calendar")
	}
	// Riley's own calendar section: she links her own calendar (users choose is on).
	mine := riley.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	if strings.Contains(mine, "Save Google account") || strings.Contains(mine, "Link firm calendar") {
		t.Fatal("staff see the admin forms")
	}
	submit(t, riley, form(t, mine, "/calendar/connected/links", "Link your calendar"), map[string]string{"calendar_id": "riley@firm.example"}, http.StatusOK)
	mine = riley.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	var rileyLink string
	for _, f := range pageForms(t, mine) {
		if strings.HasSuffix(f.Action, "/sync") {
			rileyLink = f.Action
		}
	}
	day := time.Now().UTC().AddDate(0, 0, 6).Truncate(24 * time.Hour)
	fake.OutsideAdd("riley@firm.example", calsync.Remote{Title: "Dentist", Start: day.Add(15 * time.Hour), End: day.Add(16 * time.Hour)}, "riley@firm.example")
	submit(t, riley, form(t, mine, rileyLink, "Sync now"), nil, http.StatusOK)

	// The calendar's filter form keeps outside events only.
	cal := riley.must(http.StatusOK, "GET", "/calendar?view=week&date="+day.Format("2006-01-02"), nil).body
	filter := form(t, cal, "/calendar", "Filter")
	filtered := submit(t, riley, filter, map[string]string{"origin": "external"}, http.StatusOK)
	if !strings.Contains(filtered.body, "Dentist") {
		t.Fatal("origin filter lost Riley's outside event")
	}
	adminCal := submit(t, d.admin, form(t, d.admin.must(http.StatusOK, "GET", "/calendar?view=week&date="+day.Format("2006-01-02"), nil).body, "/calendar", "Filter"),
		map[string]string{"origin": "external"}, http.StatusOK)
	if strings.Contains(adminCal.body, "Dentist") || !strings.Contains(adminCal.body, ">Busy<") {
		t.Fatal("another user sees the outside title on the calendar page")
	}
	ext := riley.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external", nil).json["data"].([]any)[0].(map[string]any)["id"].(string)
	event := riley.must(http.StatusOK, "GET", "/calendar/events/"+ext, nil).body
	if !strings.Contains(event, "/calendar/connected/events/"+ext+"/link") {
		t.Fatal("the event page has no Link it to a matter link")
	}
	search := riley.must(http.StatusOK, "GET", "/calendar/connected/events/"+ext+"/link", nil).body
	found := submit(t, riley, form(t, search, "/calendar/connected/events/"+ext+"/link", "Search"), map[string]string{"q": "Sample"}, http.StatusOK)
	if !strings.Contains(found.body, number) {
		t.Fatalf("matter search shows no %s: %s", number, found.body)
	}
	result := submit(t, riley, form(t, found.body, "/calendar/connected/events/"+ext+"/link", "Link to this matter"), map[string]string{"kind": "client_meeting"}, http.StatusOK)
	if !strings.Contains(result.body, "Dentist is linked to "+number) || !strings.Contains(result.body, `href="/practice/matters/`+matter+`"`) {
		t.Fatalf("link result %s", result.body)
	}

	// Deleted outside, restored from the deleted list.
	if err := fake.OutsideDelete("riley@firm.example", fake.Events("riley@firm.example")[0].ID, "riley@firm.example"); err != nil {
		t.Fatal(err)
	}
	submit(t, riley, form(t, riley.must(http.StatusOK, "GET", "/calendar/connected", nil).body, rileyLink, "Sync now"), nil, http.StatusOK)
	list := riley.must(http.StatusOK, "GET", "/calendar/connected/deleted", nil).body
	restored := submit(t, riley, form(t, list, "/calendar/connected/deleted/"+ext+"/restore", "Restore"), nil, http.StatusOK)
	if !strings.Contains(restored.body, "Dentist is back on the calendar") {
		t.Fatalf("restore result %s", restored.body)
	}
	riley.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+ext, nil)

	// Unlink and remove an account from their forms.
	page = d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	submit(t, d.admin, form(t, page, "/calendar/connected/links/"+firmID+"/delete", "Unlink"), nil, http.StatusOK)
	page = d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	for _, f := range pageForms(t, page) {
		if strings.Contains(f.Text, "Remove Microsoft 365 account") {
			submit(t, d.admin, f, nil, http.StatusOK)
		}
	}
	if d.count(`SELECT COUNT(*) FROM calendar_accounts WHERE provider = 'microsoft'`) != 0 {
		t.Fatal("the Microsoft account is still connected")
	}
}

// CAL-08 (PRD 6.3 and 6.7): through the API and the page form, a user who isn't an
// admin links only a calendar of their own. CAL-04 (PRD 6.2): a waiting change that
// Riley's calendar keeps refusing is marked failed after calendar.sync_retry_limit
// tries, doesn't hold up other writes, shows on the Connected calendars page and in
// failed_changes, and Sync now sends it once the calendar takes changes again.
func TestCalendarSyncOwnLinksAndFailedChanges(t *testing.T) {
	forEachBackend(t, testCalendarSyncOwnLinksAndFailedChanges)
}

func testCalendarSyncOwnLinksAndFailedChanges(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	firmCalendar := s.firmCal
	for _, cal := range []string{"admin@firm.example", firmCalendar} {
		s.riley.must(http.StatusForbidden, "POST", "/api/v1/calendar/links", map[string]any{"account_id": s.account, "owner_user_id": s.rileyID, "calendar_id": cal})
	}
	page := s.riley.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	bad := submit(t, s.riley, form(t, page, "/calendar/connected/links", "Link your calendar"), map[string]string{"calendar_id": "admin@firm.example"}, http.StatusForbidden)
	if !strings.Contains(bad.body, "You can link only your own calendar. Leave the calendar blank to use yours, or ask an admin.") {
		t.Fatalf("refused link form: %s", bad.body)
	}
	if links := s.riley.must(http.StatusOK, "GET", "/api/v1/calendar/links", nil).json["data"].([]any); len(links) != 0 {
		t.Fatalf("a refused link was saved: %v", links)
	}
	link := s.riley.must(http.StatusCreated, "POST", "/api/v1/calendar/links", map[string]any{"account_id": s.account, "owner_user_id": s.rileyID}).json
	rileyLink := str(t, link, "id")
	if link["failed_changes"] != float64(0) {
		t.Fatalf("new link %v", link)
	}
	s.sync(s.riley, rileyLink)

	s.setting(calsync.SettingRetryLimit, 1)
	s.setting(calsync.SettingPaused, true)
	meeting := s.event(s.admin, map[string]any{"title": "Team meeting", "kind": "other", "starts_at": s.at(4, 15), "ends_at": s.at(4, 16),
		"attendee_user_ids": []string{s.rileyID}})
	refused := b.refuseWrites("riley@firm.example", true)
	s.setting(calsync.SettingPaused, false)
	other := s.event(s.admin, map[string]any{"title": "Filing day", "kind": "other", "starts_at": s.at(5, 15), "ends_at": s.at(5, 16)})
	s.remote(firmCalendar, meeting)
	s.remote(firmCalendar, other)
	s.sync(s.admin, s.firm)
	mine := s.riley.must(http.StatusOK, "GET", "/api/v1/calendar/links", nil).json["data"].([]any)
	if len(mine) != 1 || mine[0].(map[string]any)["failed_changes"] != float64(1) {
		t.Fatalf("Riley's links %v", mine)
	}
	page = s.riley.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	if !strings.Contains(page, "This calendar kept refusing 1 change, so Togavsu stopped trying.") ||
		!strings.Contains(page, `<a href="/calendar/events/`+meeting+`">Team meeting</a>: `+html.EscapeString(refused)) {
		t.Fatalf("the page doesn't show the failed change: %s", page)
	}
	b.refuseWrites("riley@firm.example", false)
	synced := submit(t, s.riley, form(t, page, "/calendar/connected/links/"+rileyLink+"/sync", "Sync now"), nil, http.StatusOK)
	if !strings.Contains(synced.body, "The calendar is up to date") {
		t.Fatalf("sync result %s", synced.body)
	}
	if r := s.remote("riley@firm.example", meeting); r.Title != "Team meeting" {
		t.Fatal(r.Title)
	}
	if mine := s.riley.must(http.StatusOK, "GET", "/api/v1/calendar/links", nil).json["data"].([]any); mine[0].(map[string]any)["failed_changes"] != float64(0) {
		t.Fatalf("after Sync now %v", mine)
	}
}

// CAL-07 (PRD 6.5): restoring an event deleted outside drops it from the deleted list
// in the same write. When that drop fails, the restore rolls back whole: the event
// stays deleted and listed, nothing stays on the outside calendar, and a second restore
// works once the drop can go through.
func TestCalendarSyncRestoreIsOneWrite(t *testing.T) {
	forEachBackend(t, testCalendarSyncRestoreIsOneWrite)
}

func testCalendarSyncRestoreIsOneWrite(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	matter, _ := s.matter("Sample v. Placeholder", "avery@example.test", nil)
	meeting := s.event(s.staff, map[string]any{"title": "Meeting with Avery Sample", "kind": "client_meeting", "matter_id": matter,
		"starts_at": s.at(13, 15), "ends_at": s.at(13, 16)})
	s.b.outsideDelete(s.firmCal, s.remote(s.firmCal, meeting).ID, "riley@firm.example")
	if pull := s.sync(s.admin, s.firm); pull["removed"] != float64(1) {
		t.Fatalf("pull %v", pull)
	}
	super := s.superuser()
	for _, q := range []string{
		`CREATE FUNCTION zz_refuse_drop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic drop failure'; END $$`,
		`CREATE TRIGGER zz_refuse_drop BEFORE DELETE ON calendar_sync_deleted FOR EACH ROW EXECUTE FUNCTION zz_refuse_drop()`,
	} {
		if _, err := super.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// The engine itself, with no request transaction around it (the API's Idempotency-Key
	// transaction would hide a restore that commits in two steps).
	staff := domain.Principal{UserID: domain.ID(s.staffID), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	if _, err := s.app.CalSync.RestoreDeleted(context.Background(), staff, domain.ID(meeting)); err == nil {
		t.Fatal("the restore went through though the drop failed")
	}
	s.staff.must(http.StatusNotFound, "GET", "/api/v1/calendar-events/"+meeting, nil)
	if gone := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar/deleted-events", nil).json["data"].([]any); len(gone) != 1 {
		t.Fatalf("deleted list after the failed restore %v", gone)
	}
	if r, ok := s.b.find(s.firmCal, meeting); ok {
		t.Fatalf("the failed restore left a copy outside: %+v", r)
	}
	if _, err := super.Exec(`DROP TRIGGER zz_refuse_drop ON calendar_sync_deleted; DROP FUNCTION zz_refuse_drop()`); err != nil {
		t.Fatal(err)
	}
	back := s.staff.must(http.StatusOK, "POST", "/api/v1/calendar/deleted-events/"+meeting+"/restore", map[string]any{}).json
	if back["id"] != meeting {
		t.Fatalf("restored %v", back)
	}
	s.remote(s.firmCal, meeting)
	if gone := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar/deleted-events", nil).json["data"].([]any); len(gone) != 0 {
		t.Fatalf("deleted list after the restore %v", gone)
	}
}
