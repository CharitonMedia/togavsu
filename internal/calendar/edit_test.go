package calendar

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

var (
	inputTag    = regexp.MustCompile(`<input([^>]*)>`)
	selectTag   = regexp.MustCompile(`(?s)<select([^>]*)>(.*?)</select>`)
	optionTag   = regexp.MustCompile(`<option value="([^"]*)"( selected)?>`)
	textareaTag = regexp.MustCompile(`(?s)<textarea name="([^"]*)"[^>]*>\n?(.*?)</textarea>`)
)

func attr(tag, name string) string {
	_, rest, ok := strings.Cut(tag, " "+name+`="`)
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, `"`)
	return html.UnescapeString(v)
}

// editForm reads the page's Edit form the way a browser would post it unchanged.
func editForm(t *testing.T, page string) url.Values {
	t.Helper()
	_, form, ok := strings.Cut(page, `/edit">`)
	if !ok {
		t.Fatalf("no edit form:\n%s", page)
	}
	form, _, _ = strings.Cut(form, "</form>")
	out := url.Values{}
	for _, m := range inputTag.FindAllStringSubmatch(form, -1) {
		name := attr(m[1], "name")
		if attr(m[1], "type") == "checkbox" {
			if strings.HasSuffix(m[1], " checked") {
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

func (f *fixture) openEdit(srv string, p domain.Principal, path string) url.Values {
	f.t.Helper()
	status, page := get(f.t, srv, p, path)
	if status != http.StatusOK {
		f.t.Fatalf("%s: %d %s", path, status, page)
	}
	return editForm(f.t, page)
}

func (f *fixture) later() { f.clock.Set(f.clock.Now().Add(time.Minute)) }

// Staff fix an event from its page. Only what changed is written, and the video booking
// the form doesn't show stays.
func TestEditEventPage(t *testing.T) {
	f := newFixture(t)
	f.withRoster()
	srv := f.server()
	first, second := f.matter("First case"), f.matter("Second case")
	link := "opaque-1"
	e := f.event(f.staff, EventInput{Title: `Motion "in limine"`, Kind: KindCourtDate, MatterID: first.ID, StartsAt: at(t, "2026-11-18 09:00"), EndsAt: at(t, "2026-11-18 10:00"),
		Location: "Division 3", TravelMinutes: 20, Notes: "\nBring exhibits\nand the binder", Attendees: []domain.ID{f.staff.UserID, f.other.UserID},
		Video: &domain.CalendarVideo{Requested: true, ProviderMeetingID: &link}})
	f.deactivate(f.other.UserID)
	path := "/calendar/events/" + string(e.ID)

	// Saving with no change writes nothing.
	f.later()
	form := f.openEdit(srv.URL, f.staff, path)
	if form.Get("starts_at") != "2026-11-18T09:00" || form.Get("travel_minutes") != "20" {
		t.Fatalf("form: %v", form)
	}
	if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusSeeOther || out != path {
		t.Fatalf("save unchanged: %d %s", status, out)
	}
	if got, _ := f.svc.GetEvent(f.ctx, f.staff, e.ID); !got.UpdatedAt.Equal(e.UpdatedAt) || got.Notes != e.Notes || len(got.Attendees) != 2 {
		t.Fatalf("an unchanged save wrote the event: %+v", got)
	}

	form.Set("starts_at", "2026-11-19T13:30")
	form.Set("ends_at", "2026-11-19T14:30")
	form.Set("matter_id", string(second.ID))
	form["attendee_user_ids"] = append(form["attendee_user_ids"], string(f.attorney.UserID))
	form.Del("attend_me")
	if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusSeeOther {
		t.Fatalf("save: %d %s", status, out)
	}
	got, err := f.svc.GetEvent(f.ctx, f.staff, e.ID)
	if err != nil || !got.Start().Equal(at(t, "2026-11-19 13:30")) || !got.End().Equal(at(t, "2026-11-19 14:30")) || got.MatterID != second.ID ||
		!samePeople(got.Attendees, []domain.ID{f.other.UserID, f.attorney.UserID}) {
		t.Fatalf("saved event: %+v %v", got, err)
	}
	if got.Title != e.Title || got.Location != e.Location || got.TravelMinutes != 20 || got.Notes != e.Notes || got.Video == nil || *got.Video.ProviderMeetingID != link {
		t.Fatalf("a field nobody changed moved: %+v", got)
	}

	// A refused save keeps what was typed.
	form = f.openEdit(srv.URL, f.staff, path)
	form.Set("title", "Typed title")
	form.Set("ends_at", "2026-11-19T12:00")
	status, out := postForm(t, srv.URL, f.staff, path+"/edit", form)
	if status != http.StatusBadRequest || !strings.Contains(out, "end is before start") || editForm(t, out).Get("title") != "Typed title" {
		t.Fatalf("bad end: %d %s", status, out)
	}
	form.Set("ends_at", "2026-11-19T14:30")
	form.Set("travel_minutes", "soon")
	if status, _ := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusBadRequest {
		t.Fatalf("bad travel minutes: %d", status)
	}
	if got, _ := f.svc.GetEvent(f.ctx, f.staff, e.ID); got.Title != e.Title {
		t.Fatal("a refused save wrote the event")
	}
	if status, _ := postForm(t, srv.URL, f.client, path+"/edit", form); status != http.StatusForbidden {
		t.Fatalf("client edit: %d", status)
	}
}

// All-day events are stored with the end at the start of the following day. The form
// shows the last day, so saving keeps the dates, over a daylight saving change too.
func TestEditAllDayEventKeepsDates(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	for _, c := range []struct{ first, last, after string }{
		{"2026-11-26", "2026-11-26", "2026-11-27"},
		{"2026-11-26", "2026-11-27", "2026-11-28"},
		{"2026-11-01", "2026-11-01", "2026-11-02"}, // clocks go back
		{"2026-10-31", "2026-11-01", "2026-11-02"},
		{"2027-03-14", "2027-03-15", "2027-03-16"}, // clocks go forward
	} {
		e := f.event(f.staff, EventInput{Title: "Office closed", Kind: KindBlock, AllDay: true, StartsAt: at(t, c.first+" 00:00"), EndsAt: at(t, c.after+" 00:00")})
		path := "/calendar/events/" + string(e.ID)
		check := func(what string) {
			t.Helper()
			got, err := f.svc.GetEvent(f.ctx, f.staff, e.ID)
			if err != nil || !got.AllDay || !got.Start().Equal(at(t, c.first+" 00:00")) || !got.End().Equal(at(t, c.after+" 00:00")) {
				t.Fatalf("%s to %s, %s: %s to %s %v", c.first, c.last, what, got.Start(), got.End(), err)
			}
		}
		f.later()
		form := f.openEdit(srv.URL, f.staff, path)
		if form.Get("starts_at") != c.first+"T00:00" || form.Get("ends_at") != c.last+"T00:00" || form.Get("all_day") != "on" {
			t.Fatalf("form for %s to %s: %v", c.first, c.last, form)
		}
		if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusSeeOther {
			t.Fatalf("save: %d %s", status, out)
		}
		check("saved with no change")
		form.Set("title", "Office closed early")
		if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusSeeOther {
			t.Fatalf("save title: %d %s", status, out)
		}
		check("saved with a new title")
	}

	// A new last day is included.
	e := f.event(f.staff, EventInput{Title: "Seminar", Kind: KindBlock, AllDay: true, StartsAt: at(t, "2026-12-01 00:00"), EndsAt: at(t, "2026-12-02 00:00")})
	path := "/calendar/events/" + string(e.ID)
	form := f.openEdit(srv.URL, f.staff, path)
	form.Set("ends_at", "2026-12-03T00:00")
	if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusSeeOther {
		t.Fatalf("longer: %d %s", status, out)
	}
	if got, _ := f.svc.GetEvent(f.ctx, f.staff, e.ID); !got.End().Equal(at(t, "2026-12-04 00:00")) {
		t.Fatalf("end %s, want through December 3", got.End())
	}
	form.Set("updated_at", f.openEdit(srv.URL, f.staff, path).Get("updated_at"))
	form.Set("ends_at", "2026-11-30T00:00")
	if status, _ := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusBadRequest {
		t.Fatalf("end before start: %d", status)
	}
}

// Two people have an event open. The second save is refused, keeps what was typed, and
// shows the first person's change; saving again then goes through.
func TestEditEventStaleForm(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	e := f.event(f.staff, EventInput{Title: "Mediation", Kind: KindOther, StartsAt: at(t, "2026-11-18 09:00"), EndsAt: at(t, "2026-11-18 10:00"), Location: "Room A"})
	path := "/calendar/events/" + string(e.ID)
	form := f.openEdit(srv.URL, f.staff, path)
	form.Set("title", "Mediation, day 1")
	f.later()
	room := "Room B"
	if _, err := f.svc.UpdateEvent(f.ctx, f.attorney, e.ID, EventPatch{Location: &room}); err != nil {
		t.Fatal(err)
	}
	status, page := postForm(t, srv.URL, f.staff, path+"/edit", form)
	if status != http.StatusConflict || !strings.Contains(page, "Someone changed this while you had it open") ||
		!strings.Contains(page, "Saved now: Room B") || !strings.Contains(page, "Saved now: Mediation") {
		t.Fatalf("stale save: %d %s", status, page)
	}
	if got, _ := f.svc.GetEvent(f.ctx, f.staff, e.ID); got.Title != "Mediation" || got.Location != "Room B" {
		t.Fatalf("a stale save wrote the event: %+v", got)
	}
	again := editForm(t, page)
	if again.Get("title") != "Mediation, day 1" || again.Get("location") != "Room A" {
		t.Fatalf("typed values lost: %v", again)
	}
	again.Set("location", "Room B")
	if status, out := postForm(t, srv.URL, f.staff, path+"/edit", again); status != http.StatusSeeOther {
		t.Fatalf("second save: %d %s", status, out)
	}
	if got, _ := f.svc.GetEvent(f.ctx, f.staff, e.ID); got.Title != "Mediation, day 1" || got.Location != "Room B" {
		t.Fatalf("second save: %+v", got)
	}
	// A form with no updated_at isn't let through unchecked.
	form.Del("updated_at")
	form.Set("title", "Unchecked")
	if status, _ := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusConflict {
		t.Fatalf("no updated_at: %d", status)
	}
}

// Someone else's outside calendar event reads as busy, with no form and no save.
func TestEditExternalEventRefused(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	e := f.event(f.other, EventInput{Title: "Dentist", Kind: KindOther, StartsAt: at(t, "2026-11-18 09:00"), EndsAt: at(t, "2026-11-18 10:00")})
	e.Origin, e.ExternalOwner, e.BusyOnly = OriginExternal, f.other.UserID, true
	if err := f.store.PutEvent(f.ctx, e); err != nil {
		t.Fatal(err)
	}
	path := "/calendar/events/" + string(e.ID)
	form := f.openEdit(srv.URL, f.other, path)
	if _, page := get(t, srv.URL, f.staff, path); strings.Contains(page, `/edit">`) || strings.Contains(page, "Dentist") {
		t.Fatal("the busy event offers a form or shows its title")
	}
	form.Set("title", "Mine now")
	if status, _ := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusForbidden {
		t.Fatalf("edit of another user's event: %d", status)
	}
}

// Moving a deadline's due date moves its reminder.
func TestEditDeadlinePageMovesReminder(t *testing.T) {
	f := newFixture(t)
	f.withRoster()
	srv := f.server()
	m := f.matter("Case")
	d := f.deadline(f.staff, DeadlineInput{MatterID: m.ID, Title: "Answer", DueOn: "2026-11-20", ResponsibleUserID: f.staff.UserID, Offsets: []int{1}})
	path := "/calendar/deadlines/" + string(d.ID)
	f.later()
	form := f.openEdit(srv.URL, f.staff, path)
	if form.Get("reminder_offsets_days") != "1" || form.Get("responsible_user_id") != string(f.staff.UserID) || form.Get("matter_id") != string(m.ID) {
		t.Fatalf("form: %v", form)
	}
	form.Set("due_on", "2026-11-25")
	form.Set("responsible_user_id", string(f.attorney.UserID))
	if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusSeeOther {
		t.Fatalf("save: %d %s", status, out)
	}
	run := func(day string) {
		t.Helper()
		f.clock.Set(at(t, day+" 09:00"))
		if _, err := f.svc.RunReminders(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	run("2026-11-19")
	if n := f.mail.count(); n != 0 {
		t.Fatalf("%d reminders went out for the old date", n)
	}
	run("2026-11-24")
	if got := f.mail.to("ada@firm.example"); len(got) != 1 || f.mail.count() != 1 {
		t.Fatalf("reminders for the new date: %v", f.mail.sent)
	}

	// A blank reminder field is no reminders.
	form = f.openEdit(srv.URL, f.staff, path)
	form.Set("reminder_offsets_days", "")
	if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusSeeOther {
		t.Fatalf("no reminders: %d %s", status, out)
	}
	got, _ := f.svc.GetDeadline(f.ctx, f.staff, d.ID)
	if len(got.Offsets) != 0 || got.DueOn != "2026-11-25" || got.Title != "Answer" {
		t.Fatalf("saved deadline: %+v", got)
	}
}

func TestEditDeadlineStaleForm(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	m := f.matter("Case")
	d := f.deadline(f.staff, DeadlineInput{MatterID: m.ID, Title: "Answer", DueOn: "2026-11-20", ResponsibleUserID: f.staff.UserID})
	path := "/calendar/deadlines/" + string(d.ID)
	form := f.openEdit(srv.URL, f.staff, path)
	form.Set("title", "Answer and counterclaim")
	f.later()
	due := "2026-11-23"
	if _, err := f.svc.UpdateDeadline(f.ctx, f.attorney, d.ID, DeadlinePatch{DueOn: &due}); err != nil {
		t.Fatal(err)
	}
	status, page := postForm(t, srv.URL, f.staff, path+"/edit", form)
	if status != http.StatusConflict || !strings.Contains(page, "Someone changed this while you had it open") || !strings.Contains(page, "Saved now: 2026-11-23") {
		t.Fatalf("stale save: %d %s", status, page)
	}
	if got, _ := f.svc.GetDeadline(f.ctx, f.staff, d.ID); got.Title != "Answer" || got.DueOn != due {
		t.Fatalf("a stale save wrote the deadline: %+v", got)
	}
	again := editForm(t, page)
	if again.Get("title") != "Answer and counterclaim" {
		t.Fatalf("typed title lost: %v", again)
	}
	again.Set("due_on", due)
	if status, out := postForm(t, srv.URL, f.staff, path+"/edit", again); status != http.StatusSeeOther {
		t.Fatalf("second save: %d %s", status, out)
	}
	if got, _ := f.svc.GetDeadline(f.ctx, f.staff, d.ID); got.Title != "Answer and counterclaim" || got.DueOn != due {
		t.Fatalf("second save: %+v", got)
	}
}

// A deleted deadline is gone everywhere, its values stay in the audit log, and no
// reminder goes out for it later.
func TestDeleteDeadline(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	m := f.matter("Case")
	mk := func(title string) Deadline {
		return f.deadline(f.staff, DeadlineInput{MatterID: m.ID, Title: title, DueOn: "2026-11-20", ResponsibleUserID: f.staff.UserID, Offsets: []int{1}})
	}
	d, other := mk("Entered twice"), mk("Also entered twice")
	_, link, err := f.svc.CreateFeed(f.ctx, f.staff, f.staff.UserID)
	if err != nil {
		t.Fatal(err)
	}
	api := "/api/v1/deadlines/"
	if status, _ := send(t, srv.URL, f.client, http.MethodDelete, api+string(d.ID), "", nil); status != http.StatusForbidden {
		t.Fatalf("client delete: %d", status)
	}
	if status, _ := send(t, srv.URL, f.staff, http.MethodDelete, api+string(d.ID), "", map[string]string{"Cookie": csrfCookie + "=" + testCSRF}); status != http.StatusForbidden {
		t.Fatalf("delete without the CSRF header: %d", status)
	}
	if status, out := send(t, srv.URL, f.staff, http.MethodDelete, api+string(d.ID), "", nil); status != http.StatusNoContent || out != "" {
		t.Fatalf("delete: %d %s", status, out)
	}
	_, page := get(t, srv.URL, f.staff, "/calendar/deadlines/"+string(other.ID))
	if !strings.Contains(page, "Delete only a deadline entered by mistake. Use Waive if it no longer applies.") {
		t.Fatal("the page doesn't warn before deleting")
	}
	if status, loc := postForm(t, srv.URL, f.staff, "/calendar/deadlines/"+string(other.ID)+"/delete", url.Values{}); status != http.StatusSeeOther || loc != DeadlinesPath {
		t.Fatalf("delete from the page: %d %s", status, loc)
	}
	for _, id := range []domain.ID{d.ID, other.ID} {
		if status, _ := send(t, srv.URL, f.staff, http.MethodGet, api+string(id), "", nil); status != http.StatusNotFound {
			t.Fatalf("after delete: %d", status)
		}
		if status, _ := send(t, srv.URL, f.staff, http.MethodDelete, api+string(id), "", nil); status != http.StatusNotFound {
			t.Fatalf("second delete: %d", status)
		}
	}
	for _, path := range []string{"/calendar/deadlines", "/calendar?view=month&date=2026-11-20", "/api/v1/deadlines", "/api/v1/widgets/upcoming-deadlines?from_date=2026-11-10&to_date=2026-11-30"} {
		if status, out := get(t, srv.URL, f.staff, path); status != http.StatusOK || strings.Contains(out, "ntered twice") {
			t.Fatalf("%s still has the deadline: %d %s", path, status, out)
		}
	}
	if ics, err := f.svc.Download(f.ctx, secretOf(t, link)); err != nil || strings.Contains(string(ics), "ntered twice") {
		t.Fatalf("feed: %v\n%s", err, ics)
	}
	rows, err := f.audit.Rows(f.ctx, audit.RowQuery{Entity: "deadline", EntityID: d.ID})
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]string{}
	for _, r := range rows {
		if r.NewValue == "" || r.Field == "deleted" {
			kept[r.Field] = r.OldValue + ">" + r.NewValue
		}
	}
	for field, want := range map[string]string{"title": "Entered twice>", "due_on": "2026-11-20>", "matter_id": string(m.ID) + ">",
		"responsible_user_id": string(f.staff.UserID) + ">", "status": "open>", "reminder_offsets": "1>", "deleted": "false>true"} {
		if kept[field] != want {
			t.Fatalf("audit %s is %q, want %q", field, kept[field], want)
		}
	}
	stream := f.store.Stream()
	if last := stream[len(stream)-1]; last.Action != "deadline.deleted" || last.RecordID != other.ID || last.MatterID != m.ID {
		t.Fatalf("event: %+v", last)
	}
	f.clock.Set(at(t, "2026-11-19 09:00"))
	if _, err := f.svc.RunReminders(f.ctx); err != nil || f.mail.count() != 0 {
		t.Fatalf("a reminder went out for a deleted deadline: %v %v", f.mail.sent, err)
	}
}

func TestDeleteDeadlineHeldByModule(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	d := f.deadline(f.staff, DeadlineInput{MatterID: f.matter("Case").ID, Title: "Answer", DueOn: "2026-11-20", ResponsibleUserID: f.staff.UserID})
	f.svc.DeadlineHolders = func(_ context.Context, id domain.ID) ([]string, error) {
		if id != d.ID {
			t.Fatalf("asked about %s", id)
		}
		return []string{"Sample Module"}, nil
	}
	if status, out := send(t, srv.URL, f.staff, http.MethodDelete, "/api/v1/deadlines/"+string(d.ID), "", nil); status != http.StatusConflict || !strings.Contains(out, "Sample Module") {
		t.Fatalf("held delete: %d %s", status, out)
	}
	status, page := postForm(t, srv.URL, f.staff, "/calendar/deadlines/"+string(d.ID)+"/delete", url.Values{})
	if status != http.StatusConflict || !strings.Contains(page, "Sample Module") || !strings.Contains(page, "Mark done") {
		t.Fatalf("held delete from the page: %d %s", status, page)
	}
	if _, err := f.svc.GetDeadline(f.ctx, f.staff, d.ID); err != nil {
		t.Fatalf("a refused delete removed the deadline: %v", err)
	}
}

// Unticking All day on an all-day event without setting times is refused: it would save
// an event of no length at midnight. The form comes back as typed and asks for the times,
// and with times it saves as a timed event.
func TestEditEventAllDayOffAsksForTimes(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	for _, c := range []struct{ name, first, last, after string }{
		{"one day", "2026-12-01", "2026-12-01", "2026-12-02"},
		{"three days", "2026-12-01", "2026-12-03", "2026-12-04"},
	} {
		e := f.event(f.staff, EventInput{Title: "Seminar " + c.name, Kind: KindBlock, AllDay: true, StartsAt: at(t, c.first+" 00:00"), EndsAt: at(t, c.after+" 00:00")})
		path := "/calendar/events/" + string(e.ID)
		f.later()
		form := f.openEdit(srv.URL, f.staff, path)
		form.Del("all_day")
		status, out := postForm(t, srv.URL, f.staff, path+"/edit", form)
		if status != http.StatusBadRequest || !strings.Contains(out, "Set the start and end times in Starts and Ends, then save.") {
			t.Fatalf("%s, All day unticked with no times: %d\n%s", c.name, status, out)
		}
		// The form keeps what was typed: All day stays unticked.
		if strings.Contains(out, `name="all_day" checked`) {
			t.Fatalf("%s: the refused form ticked All day again", c.name)
		}
		got, err := f.svc.GetEvent(f.ctx, f.staff, e.ID)
		if err != nil || !got.AllDay || !got.Start().Equal(at(t, c.first+" 00:00")) || !got.End().Equal(at(t, c.after+" 00:00")) {
			t.Fatalf("%s: a refused save changed the event: %s to %s all day %v %v", c.name, got.Start(), got.End(), got.AllDay, err)
		}
		// The same moment in both fields is refused too, whatever the time.
		form.Set("starts_at", c.first+"T09:00")
		form.Set("ends_at", c.first+"T09:00")
		if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusBadRequest {
			t.Fatalf("%s, no length: %d\n%s", c.name, status, out)
		}
		form.Set("ends_at", c.last+"T10:30")
		if status, out := postForm(t, srv.URL, f.staff, path+"/edit", form); status != http.StatusSeeOther {
			t.Fatalf("%s, with times: %d\n%s", c.name, status, out)
		}
		got, err = f.svc.GetEvent(f.ctx, f.staff, e.ID)
		if err != nil || got.AllDay || !got.Start().Equal(at(t, c.first+" 09:00")) || !got.End().Equal(at(t, c.last+" 10:30")) {
			t.Fatalf("%s: saved %s to %s all day %v %v", c.name, got.Start(), got.End(), got.AllDay, err)
		}
	}
}

// The New event form's Ends is the last day, as on the Edit form: December 1 to
// December 3 is three days. The API's end stays exclusive.
func TestNewAllDayEventKeepsItsLastDay(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	form := func(first, last string) (int, string) {
		return postForm(t, srv.URL, f.staff, "/calendar/events", url.Values{"title": {"Seminar"}, "kind": {"block"}, "all_day": {"on"},
			"starts_at": {first + "T09:00"}, "ends_at": {last + "T17:00"}, "attend_me": {"on"}})
	}
	for _, c := range []struct{ first, last, after string }{
		{"2026-12-01", "2026-12-03", "2026-12-04"},
		{"2026-12-01", "2026-12-01", "2026-12-02"},
	} {
		status, loc := form(c.first, c.last)
		if status != http.StatusSeeOther {
			t.Fatalf("%s to %s: %d %s", c.first, c.last, status, loc)
		}
		got, err := f.svc.GetEvent(f.ctx, f.staff, domain.ID(strings.TrimPrefix(loc, "/calendar/events/")))
		if err != nil || !got.Start().Equal(at(t, c.first+" 00:00")) || !got.End().Equal(at(t, c.after+" 00:00")) {
			t.Fatalf("%s to %s saved %s to %s %v", c.first, c.last, got.Start(), got.End(), err)
		}
	}
	if status, _ := form("2026-12-03", "2026-12-01"); status != http.StatusBadRequest {
		t.Fatalf("end before start: %d", status)
	}
	if _, page := get(t, srv.URL, f.staff, "/calendar"); !strings.Contains(page, "All day (only the dates in Starts and Ends count, and Ends is the last day)") {
		t.Fatal("the New event form doesn't say Ends is the last day")
	}
}
