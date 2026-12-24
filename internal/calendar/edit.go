package calendar

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// errChanged refuses a form saved over a record that changed after its page opened.
var errChanged = domain.Conflict("Someone changed this while you had it open. Your entries are still in the form, and what's saved now shows beside each one that differs. Save again to replace it")

// seenCheck refuses a patch made from a page older than the record. seen is the
// record's updated_at when the page opened, in microseconds; nil skips the check.
func seenCheck(seen *int64, updated time.Time) error {
	if seen == nil || *seen == domain.UnixMicroUTC(updated) {
		return nil
	}
	return errChanged
}

func seenText(updated time.Time) string {
	return fmt.Sprint(domain.UnixMicroUTC(updated))
}

// postedSeen reads the form's updated_at. A missing or bad one matches no record, so the
// save is refused rather than let through unchecked.
func postedSeen(v string) *int64 {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		n = unsetMicro
	}
	return &n
}

const formTimeLayout = "2006-01-02T15:04"

// personChoice is one person on a form's picker.
type personChoice struct {
	ID, Name string
	Selected bool
}

// eventForm is the Edit event form's fields as text: the saved values, or what was typed
// when a save was refused.
type eventForm struct {
	ID, Seen                                                     string
	Title, Kind, Starts, Ends, MatterID, Location, Travel, Notes string
	AllDay, Attend                                               bool
	// People is the attendee picker, the viewer left out. HasRoster is false when users
	// can't be listed, and AttendeeIDs is typed instead.
	People      []personChoice
	HasRoster   bool
	AttendeeIDs string
	attendees   []domain.ID
	// External is an event from an outside calendar; it goes on a matter through its own
	// link page, so the form has no matter field.
	External bool
	// Now is, by field, the saved value where it differs from what was typed.
	Now map[string]string
}

// savedEventForm is e as the form shows it before any change. An all-day event is stored
// with its end at the start of the following day; the form shows its last day.
func (h *Handler) savedEventForm(ctx context.Context, p domain.Principal, e Event) eventForm {
	loc := h.Svc.Zone(ctx)
	starts, ends := e.Start().In(loc), e.End().In(loc)
	if e.AllDay {
		days := eventDaysAllDay(e, loc)
		starts, ends = days[0], days[len(days)-1]
	}
	f := eventForm{ID: string(e.ID), Seen: seenText(e.UpdatedAt), Title: e.Title, Kind: e.Kind,
		Starts: starts.Format(formTimeLayout), Ends: ends.Format(formTimeLayout), MatterID: string(e.MatterID),
		Location: e.Location, Travel: strconv.Itoa(e.TravelMinutes), Notes: e.Notes, AllDay: e.AllDay, External: e.IsExternal()}
	f.setAttendees(p, e.Attendees)
	return f
}

// setAttendees fills the attendee fields. The picker's names are added by people.
func (f *eventForm) setAttendees(p domain.Principal, ids []domain.ID) {
	f.attendees, f.Attend = ids, containsID(ids, p.UserID)
	var others []string
	for _, id := range ids {
		if id != p.UserID {
			others = append(others, string(id))
		}
	}
	f.AttendeeIDs = strings.Join(others, ", ")
}

// typedEventForm is the posted form as text.
func typedEventForm(r *http.Request, p domain.Principal, saved eventForm) eventForm {
	f := eventForm{ID: saved.ID, External: saved.External, Seen: r.FormValue("updated_at"),
		Title: r.FormValue("title"), Kind: r.FormValue("kind"),
		Starts: strings.TrimSpace(r.FormValue("starts_at")), Ends: strings.TrimSpace(r.FormValue("ends_at")),
		MatterID: strings.TrimSpace(r.FormValue("matter_id")), Location: r.FormValue("location"),
		Travel: strings.TrimSpace(r.FormValue("travel_minutes")), Notes: unixLines(r.FormValue("notes")), AllDay: r.FormValue("all_day") == "on"}
	if f.Travel == "" {
		f.Travel = strconv.Itoa(none)
	}
	f.setAttendees(p, postedAttendees(r, p))
	return f
}

// people fills the attendee picker: active colleagues by name, and anyone already on the
// event who isn't one now, so saving doesn't drop them.
func (h *Handler) people(r *http.Request, p domain.Principal, f *eventForm, stored []domain.ID) {
	list, ok, err := h.Svc.Colleagues(r.Context(), p)
	if err != nil || !ok {
		return
	}
	f.HasRoster = true
	extra := append(append([]domain.ID{}, stored...), f.attendees...)
	for _, c := range h.withPeople(r, list, extra...) {
		if c.ID != p.UserID {
			f.People = append(f.People, personChoice{ID: string(c.ID), Name: c.Name, Selected: containsID(f.attendees, c.ID)})
		}
	}
}

// withPeople is list and each of ids missing from it, such as someone who has left.
func (h *Handler) withPeople(r *http.Request, list []AttorneyChoice, ids ...domain.ID) []AttorneyChoice {
	names := h.rows(r)
	listed := map[domain.ID]bool{}
	for _, c := range list {
		listed[c.ID] = true
	}
	for _, id := range ids {
		if !id.IsZero() && !listed[id] {
			listed[id] = true
			list = append(list, AttorneyChoice{ID: id, Name: names.user(id)})
		}
	}
	return list
}

// unixLines undoes the CRLF a browser posts for each line break in a text area.
func unixLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// oneLine is s as a one-line text field holds it: a browser drops line breaks, which an
// event from an outside calendar can have, so they alone aren't a change.
func oneLine(s string) string { return strings.NewReplacer("\r", "", "\n", "").Replace(s) }

func samePeople(a, b []domain.ID) bool {
	set := func(ids []domain.ID) string {
		seen := map[domain.ID]bool{}
		var out []string
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				out = append(out, string(id))
			}
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	return set(a) == set(b)
}

// eventPatch is the fields the form changed. An unchanged time is left out, not sent
// back, because the form's minutes can't carry an outside calendar's seconds or tell the
// two 1:30 AMs of a fall-back night apart.
func (h *Handler) eventPatch(r *http.Request, p domain.Principal, e Event, saved, typed eventForm) (EventPatch, error) {
	var patch EventPatch
	in, err := h.eventInput(r, p)
	if err != nil {
		return patch, err
	}
	if in.AllDay {
		if in.EndsAt.Before(in.StartsAt) {
			return patch, domain.Invalid("ends_at", "end is before start")
		}
		// The form's last day; the service takes the day after it.
		in.EndsAt = nextDay(in.EndsAt)
	}
	travel, err := strconv.Atoi(typed.Travel)
	if err != nil {
		return patch, domain.Invalid("travel_minutes", "must be a whole number of minutes")
	}
	turned := typed.AllDay != saved.AllDay
	// An all-day event has dates and no times. Unticking All day and leaving Starts and
	// Ends as they were would save an event of no length at midnight, or one that stops at
	// the start of its last day, so ask for the times.
	if saved.AllDay && !typed.AllDay && (typed.Starts == saved.Starts && typed.Ends == saved.Ends || !in.EndsAt.After(in.StartsAt)) {
		return patch, domain.Invalid("ends_at", "This was an all-day event, so it has no times yet. Set the start and end times in Starts and Ends, then save.")
	}
	if oneLine(e.Title) != typed.Title {
		patch.Title = &in.Title
	}
	if e.Kind != typed.Kind {
		patch.Kind = &in.Kind
	}
	if turned {
		patch.AllDay = &in.AllDay
	}
	if turned || typed.Starts != saved.Starts {
		patch.StartsAt = &in.StartsAt
	}
	if turned || typed.Ends != saved.Ends {
		patch.EndsAt = &in.EndsAt
	}
	if !saved.External && typed.MatterID != saved.MatterID {
		patch.MatterID = &in.MatterID
	}
	if oneLine(e.Location) != typed.Location {
		patch.Location = &in.Location
	}
	if travel != e.TravelMinutes {
		patch.TravelMinutes = &travel
	}
	if unixLines(e.Notes) != typed.Notes {
		patch.Notes = &typed.Notes
	}
	if !samePeople(e.Attendees, in.Attendees) {
		patch.Attendees = &in.Attendees
	}
	return patch, nil
}

// matterLabel is a matter's name for the form, or its id when the viewer can't read it.
func (h *Handler) matterLabel(r *http.Request, p domain.Principal, id string) string {
	if m, err := h.Svc.PickedMatter(r.Context(), p, domain.ID(id)); err == nil && m.Label != "" {
		return m.Label
	}
	return id
}

// nowText is a saved value for the form's "Saved now" note.
func nowText(v string) string {
	if strings.TrimSpace(v) == "" {
		return "blank"
	}
	return v
}

// eventNow is the saved value of each field that differs from what was typed.
func (h *Handler) eventNow(r *http.Request, p domain.Principal, e Event, saved, typed eventForm) map[string]string {
	now := map[string]string{}
	note := func(field string, differs bool, v string) {
		if differs {
			now[field] = nowText(v)
		}
	}
	when := func(v string) string {
		t, err := time.Parse(formTimeLayout, v)
		if err != nil {
			return v
		}
		if saved.AllDay {
			return t.Format("Mon Jan 2, 2006")
		}
		return t.Format("Mon Jan 2, 2006, 3:04 PM")
	}
	allDay := "not all day"
	if saved.AllDay {
		allDay = "all day"
	}
	note("title", oneLine(saved.Title) != typed.Title, saved.Title)
	note("kind", saved.Kind != typed.Kind, kindLabel(saved.Kind))
	note("all_day", saved.AllDay != typed.AllDay, allDay)
	note("starts_at", saved.Starts != typed.Starts, when(saved.Starts))
	note("ends_at", saved.Ends != typed.Ends, when(saved.Ends))
	note("location", oneLine(saved.Location) != typed.Location, saved.Location)
	note("travel_minutes", saved.Travel != typed.Travel, saved.Travel)
	note("notes", unixLines(saved.Notes) != typed.Notes, saved.Notes)
	if !saved.External && saved.MatterID != typed.MatterID {
		note("matter_id", true, h.matterLabel(r, p, saved.MatterID))
	}
	if !samePeople(e.Attendees, typed.attendees) {
		names := h.rows(r)
		var who []string
		for _, id := range e.Attendees {
			who = append(who, names.user(id))
		}
		note("attendees", true, strings.Join(who, ", "))
	}
	return now
}

// recordPage is r as if it asked for the record's own page, so a form shown again after
// a refused save keeps that page's tabs and layout links.
func recordPage(r *http.Request) *http.Request {
	out := r.Clone(r.Context())
	out.URL.Path = strings.TrimSuffix(strings.TrimSuffix(out.URL.Path, "/edit"), "/delete")
	return out
}

// refusal is a refused save's status and message, or false for an unexpected error.
func refusal(err error) (int, string, bool) {
	var api *domain.APIError
	if !errors.As(err, &api) {
		return 0, "", false
	}
	msg := api.Message
	if api.Field != "" {
		msg = api.Field + ": " + msg
	}
	return api.HTTPStatus(), msg, true
}

// keepMatter adds the record's own matter to the form's picker by name when the list
// leaves it out, as it does a closed one.
func (h *Handler) keepMatter(r *http.Request, p domain.Principal, v *view, id string) {
	if id == "" || !v.HasMatters || v.Matters.Pickable.Full {
		return
	}
	for _, c := range v.Matters.Pickable.Choices {
		if string(c.ID) == id {
			return
		}
	}
	for _, c := range v.Matters.Readable.Choices {
		if string(c.ID) == id {
			v.Matters.Pickable.Choices = append(v.Matters.Pickable.Choices, c)
			return
		}
	}
}

func (h *Handler) canWrite(ctx context.Context, p domain.Principal, matter domain.ID) bool {
	return h.Svc.gate(ctx, p, domain.ActionWrite, matter) == nil
}

// showEvent draws an event's page. typed is a refused form to show again; nil shows the
// saved values.
func (h *Handler) showEvent(w http.ResponseWriter, r *http.Request, p domain.Principal, e Event, typed *eventForm, status int, problem string) {
	row := h.eventRow(r, e)
	row.Mine = !e.BusyOnly || e.ExternalOwner == p.UserID
	v := view{Title: e.Title, Error: problem}
	h.chrome(r, p, &v)
	if row.Mine && h.canWrite(r.Context(), p, e.MatterID) {
		if typed == nil {
			f := h.savedEventForm(r.Context(), p, e)
			typed = &f
		}
		h.people(r, p, typed, e.Attendees)
		h.matterPicker(r, p, &v)
		h.keepMatter(r, p, &v, typed.MatterID)
		row.Edit = typed
	}
	v.Data = row
	if err := h.arrange(r, p, &v, PageEvent); err != nil {
		h.pageErr(w, r, err)
		return
	}
	h.render(w, r, status, "event.html", v)
}

func (h *Handler) editEventPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	ctx, id := r.Context(), domain.ID(r.PathValue("id"))
	e, err := h.Svc.GetEvent(ctx, p, id)
	if err == nil {
		err = ownsExternal(p, e)
	}
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	saved := h.savedEventForm(ctx, p, e)
	typed := typedEventForm(r, p, saved)
	patch, err := h.eventPatch(r, p, e, saved, typed)
	if err == nil && patch != (EventPatch{}) {
		patch.Seen = postedSeen(typed.Seen)
		_, err = h.Svc.UpdateEvent(ctx, p, id, patch)
	}
	if err == nil {
		http.Redirect(w, r, "/calendar/events/"+string(id), http.StatusSeeOther)
		return
	}
	changed := errors.Is(err, errChanged)
	status, problem, ok := refusal(err)
	if !ok {
		h.pageErr(w, r, err)
		return
	}
	if e, err = h.Svc.GetEvent(ctx, p, id); err != nil {
		h.pageErr(w, r, err)
		return
	}
	saved = h.savedEventForm(ctx, p, e)
	if changed {
		// The notes now show what changed, so the next save is made knowing it.
		typed.Seen = saved.Seen
	}
	typed.Now = h.eventNow(r, p, e, saved, typed)
	h.showEvent(w, recordPage(r), p, e, &typed, status, problem)
}

// deadlineForm is the Edit deadline form's fields as text, as eventForm is.
type deadlineForm struct {
	ID, Seen                                       string
	Title, DueOn, MatterID, Responsible, Reminders string
	People                                         []personChoice
	HasRoster                                      bool
	Now                                            map[string]string
}

func savedDeadlineForm(d Deadline) deadlineForm {
	return deadlineForm{ID: string(d.ID), Seen: seenText(d.UpdatedAt), Title: d.Title, DueOn: d.DueOn, MatterID: string(d.MatterID),
		Responsible: string(d.ResponsibleUserID), Reminders: joinInts(d.Offsets)}
}

func typedDeadlineForm(r *http.Request, id domain.ID) deadlineForm {
	v := func(field string) string { return strings.TrimSpace(r.FormValue(field)) }
	return deadlineForm{ID: string(id), Seen: r.FormValue("updated_at"), Title: r.FormValue("title"), DueOn: v("due_on"), MatterID: v("matter_id"),
		Responsible: v("responsible_user_id"), Reminders: v("reminder_offsets_days")}
}

// deadlinePatch is the fields the form changed. A blank reminder field is no reminders.
func deadlinePatch(d Deadline, saved, typed deadlineForm) (DeadlinePatch, error) {
	var patch DeadlinePatch
	offsets, err := parseOffsets(typed.Reminders)
	if err != nil {
		return patch, err
	}
	if oneLine(d.Title) != typed.Title {
		patch.Title = &typed.Title
	}
	if typed.DueOn != saved.DueOn {
		patch.DueOn = &typed.DueOn
	}
	if typed.MatterID != saved.MatterID {
		id := domain.ID(typed.MatterID)
		patch.MatterID = &id
	}
	if typed.Responsible != saved.Responsible {
		id := domain.ID(typed.Responsible)
		patch.ResponsibleUserID = &id
	}
	if joinInts(offsets) != saved.Reminders {
		patch.Offsets = &offsets
	}
	return patch, nil
}

func (h *Handler) deadlineNow(r *http.Request, p domain.Principal, d Deadline, saved, typed deadlineForm) map[string]string {
	now := map[string]string{}
	if oneLine(saved.Title) != typed.Title {
		now["title"] = nowText(saved.Title)
	}
	if saved.DueOn != typed.DueOn {
		now["due_on"] = nowText(saved.DueOn)
	}
	if saved.MatterID != typed.MatterID {
		now["matter_id"] = nowText(h.matterLabel(r, p, saved.MatterID))
	}
	if saved.Responsible != typed.Responsible {
		now["responsible_user_id"] = nowText(h.rows(r).user(d.ResponsibleUserID))
	}
	if saved.Reminders != typed.Reminders {
		now["reminder_offsets_days"] = nowText(saved.Reminders)
	}
	return now
}

// showDeadline draws a deadline's page, as showEvent does an event's.
func (h *Handler) showDeadline(w http.ResponseWriter, r *http.Request, p domain.Principal, d Deadline, typed *deadlineForm, status int, problem string) {
	row := h.deadlineRow(r, d)
	v := view{Title: d.Title, Error: problem}
	h.chrome(r, p, &v)
	if h.canWrite(r.Context(), p, d.MatterID) {
		if typed == nil {
			f := savedDeadlineForm(d)
			typed = &f
		}
		if list, ok, err := h.Svc.Colleagues(r.Context(), p); err == nil && ok {
			typed.HasRoster = true
			for _, c := range h.withPeople(r, list, d.ResponsibleUserID, domain.ID(typed.Responsible)) {
				typed.People = append(typed.People, personChoice{ID: string(c.ID), Name: c.Name, Selected: string(c.ID) == typed.Responsible})
			}
		}
		h.matterPicker(r, p, &v)
		h.keepMatter(r, p, &v, typed.MatterID)
		row.Edit = typed
	}
	v.Data = row
	if err := h.arrange(r, p, &v, PageDeadline); err != nil {
		h.pageErr(w, r, err)
		return
	}
	h.render(w, r, status, "deadline.html", v)
}

func (h *Handler) editDeadlinePost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	ctx, id := r.Context(), domain.ID(r.PathValue("id"))
	d, err := h.Svc.GetDeadline(ctx, p, id)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	typed := typedDeadlineForm(r, id)
	patch, err := deadlinePatch(d, savedDeadlineForm(d), typed)
	if err == nil && patch != (DeadlinePatch{}) {
		patch.Seen = postedSeen(typed.Seen)
		_, err = h.Svc.UpdateDeadline(ctx, p, id, patch)
	}
	if err == nil {
		http.Redirect(w, r, DeadlinesPath+"/"+string(id), http.StatusSeeOther)
		return
	}
	changed := errors.Is(err, errChanged)
	status, problem, ok := refusal(err)
	if !ok {
		h.pageErr(w, r, err)
		return
	}
	if d, err = h.Svc.GetDeadline(ctx, p, id); err != nil {
		h.pageErr(w, r, err)
		return
	}
	saved := savedDeadlineForm(d)
	if changed {
		typed.Seen = saved.Seen
	}
	typed.Now = h.deadlineNow(r, p, d, saved, typed)
	h.showDeadline(w, recordPage(r), p, d, &typed, status, problem)
}

// deleteDeadlinePost deletes a deadline and goes to the list. A refusal, such as a module
// holding the deadline, shows on the deadline's page.
func (h *Handler) deleteDeadlinePost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	ctx, id := r.Context(), domain.ID(r.PathValue("id"))
	err = h.Svc.DeleteDeadline(ctx, p, id)
	if err == nil {
		http.Redirect(w, r, DeadlinesPath, http.StatusSeeOther)
		return
	}
	status, problem, ok := refusal(err)
	d, gerr := h.Svc.GetDeadline(ctx, p, id)
	if !ok || gerr != nil {
		h.pageErr(w, r, err)
		return
	}
	h.showDeadline(w, recordPage(r), p, d, nil, status, problem)
}
