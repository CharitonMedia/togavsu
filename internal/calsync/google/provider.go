package google

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync"
)

// Options point the provider at Google, or at a test fake. The zero value reaches
// Google's own addresses with http.DefaultClient.
type Options struct {
	HTTP                          *http.Client
	BaseURL, TokenURL, ReportsURL string
	Now                           func() time.Time
}

// Connector signs in to Google with an account's service account key, for the sync
// engine (calsync.Connector).
func Connector(opt Options) calsync.Connector {
	return func(_ context.Context, a calsync.Account, secret string) (calsync.Provider, error) {
		c, err := New(Config{Key: []byte(secret), HTTP: opt.HTTP, BaseURL: opt.BaseURL, TokenURL: opt.TokenURL,
			ReportsURL: opt.ReportsURL, Now: opt.Now})
		if err != nil {
			return nil, err
		}
		return &Provider{c: c, delegated: a.DelegatedAdmin != "", editors: c.Editors(a.DelegatedAdmin)}, nil
	}
}

// Provider adapts the client to the sync engine's calsync.Provider.
type Provider struct {
	c *Client
	// delegated is on when the account has an admin email for domain-wide delegation:
	// a calendar named by a user's email is then reached as that user.
	delegated bool
	// editors names who made a change from the Workspace audit log, as the admin.
	editors *EditorLookup
}

var (
	_ calsync.Provider     = (*Provider)(nil)
	_ calsync.PushReader   = (*Provider)(nil)
	_ calsync.Tester       = (*Provider)(nil)
	_ calsync.EditorFinder = (*Provider)(nil)
)

// String keeps the key out of formatted output.
func (p *Provider) String() string { return "google.Provider(" + p.c.String() + ")" }

// client picks who the call acts as: the calendar's own user through domain-wide
// delegation when the calendar id is a person's email, otherwise the service account,
// which reaches calendars shared with it.
func (p *Provider) client(calendarID string) *Client {
	if p.delegated && userCalendar(calendarID) {
		return p.c.As(calendarID)
	}
	return p.c
}

// userCalendar reports whether a calendar id is a person's primary calendar (their
// email) rather than a secondary or group calendar, whose ids end in
// calendar.google.com.
func userCalendar(id string) bool {
	return strings.Contains(id, "@") && !strings.HasSuffix(strings.ToLower(id), "calendar.google.com")
}

// syncState is the token the engine stores: the day the full read's window started
// and Google's sync token. Google ignores the window on an incremental sync, so a new
// day starts a full read and the window follows calendar.sync_window_days.
func syncState(day, token string) string { return day + "|" + token }

func splitState(state string) (string, string) {
	day, token, ok := strings.Cut(state, "|")
	if !ok {
		return "", ""
	}
	return day, token
}

// ListChanges is a full or incremental sync with recurring series expanded. Every
// change comes back, inside the window or not.
func (p *Provider) ListChanges(ctx context.Context, calendarID, state string, w calsync.Window) (calsync.Changes, error) {
	day := w.From.UTC().Format(time.DateOnly)
	have, token := splitState(state)
	if state != "" && (have != day || token == "") {
		return calsync.Changes{}, calsync.ErrSyncTokenExpired
	}
	res, err := p.client(calendarID).Sync(ctx, calendarID, SyncRequest{SyncToken: token, TimeMin: w.From, TimeMax: w.To})
	if errors.Is(err, ErrFullSyncRequired) {
		return calsync.Changes{}, calsync.ErrSyncTokenExpired
	}
	if err != nil {
		return calsync.Changes{}, err
	}
	out := calsync.Changes{NextToken: syncState(day, res.NextSyncToken), Full: res.Full}
	// Changes to events made outside Togavsu that now sit outside the window go to the
	// engine too: an event it brought in follows the move, and the rest are counted.
	for _, ev := range append(res.Events, res.Outside...) {
		r, err := p.remote(ctx, calendarID, ev)
		if err != nil {
			return calsync.Changes{}, err
		}
		p.editor(&r)
		out.Events = append(out.Events, r)
	}
	return out, nil
}

// remote reads a Google event for the engine. An all-day date comes back as midnight
// UTC on that date, with the end date exclusive, as Google sends it; the engine puts it
// in the firm's zone.
func (p *Provider) remote(_ context.Context, _ string, ev Event) (calsync.Remote, error) {
	r := calsync.Remote{ID: ev.ID, ETag: ev.ETag, SeriesID: ev.RecurringEventID, Title: ev.Summary, Description: ev.Description,
		Location: ev.Location, TogavsuID: ev.TogavsuID(), Deleted: ev.Cancelled(), Free: ev.Transparency == transparent}
	// The Events resource names no editor (Event.ChangedBy); ListChanges says how the
	// history line for a change made in Google names one (PRD 6.5, CAL-05).
	r.ChangedBy = ev.ChangedBy()
	if t, err := ev.UpdatedTime(); err == nil {
		r.Updated = t.UTC()
	}
	if r.Deleted {
		return r, nil
	}
	if ev.Start == nil || ev.End == nil {
		return r, &Error{Op: "events.list", Kind: KindInvalid, Message: "an event came back with no start or end"}
	}
	if ev.Start.Date != "" {
		r.AllDay = true
		start, err := time.Parse(time.DateOnly, ev.Start.Date)
		if err != nil {
			return r, &Error{Op: "events.list", Kind: KindInvalid, Message: "an all-day date couldn't be read"}
		}
		end, err := time.Parse(time.DateOnly, ev.End.Date)
		if err != nil {
			end = start.AddDate(0, 0, 1)
		}
		r.Start, r.End = start, end
		return r, nil
	}
	start, err := ev.Start.Time()
	if err != nil {
		return r, err
	}
	end, err := ev.End.Time()
	if err != nil {
		return r, err
	}
	r.Start, r.End = start.UTC(), end.UTC()
	return r, nil
}

// editor says how the history names who made a listed change (PRD 6.5, CAL-05). Only
// the Google Workspace audit log names the person, so on a connection with a delegated
// Workspace admin the engine asks FindEditors after the pull has written the change;
// on any other connection the line says at once why no email is shown.
func (p *Provider) editor(r *calsync.Remote) {
	switch {
	case r.ChangedBy != "":
	case !p.delegated:
		r.ChangedByWhy = WhyNoWorkspace
	case r.Updated.IsZero():
		r.ChangedByWhy = WhyNoActivity
	default:
		r.FindEditor = true
	}
}

// FindEditors names who made each change from the Google Workspace audit log, as the
// delegated admin with the audit log scope only. It never fails: a change it can't name
// says why, and once Google refuses the audit log the rest of this batch answer without
// asking again. The next batch asks again, so a scope granted since then counts.
func (p *Provider) FindEditors(ctx context.Context, _ string, changes []calsync.EditorChange) []calsync.Editor {
	qs := make([]EditorQuery, len(changes))
	for i, c := range changes {
		qs[i] = EditorQuery{EventID: c.EventID, Changed: c.Changed}
	}
	found := p.editors.Find(ctx, qs)
	out := make([]calsync.Editor, len(found))
	for i, ed := range found {
		out[i] = calsync.Editor{Email: ed.Email, Why: ed.Why}
	}
	return out
}

// transparent is how Google marks an event whose time stays free.
const transparent = "transparent"

// event is the Google body for a payload. A busy-only copy is opaque and private.
func event(pay calsync.Payload) Event {
	ev := Event{Summary: pay.Title, Description: pay.Description, Location: pay.Location, Transparency: "opaque"}
	if pay.Free {
		ev.Transparency = transparent
	}
	if pay.Busy {
		ev.Visibility = "private"
	}
	if pay.AllDay {
		loc := time.UTC
		if pay.TimeZone != "" {
			if l, err := time.LoadLocation(pay.TimeZone); err == nil {
				loc = l
			}
		}
		end := pay.End.In(loc)
		start := pay.Start.In(loc)
		if !end.After(start) {
			end = start.AddDate(0, 0, 1)
		}
		ev.Start, ev.End = &EventTime{Date: start.Format(time.DateOnly)}, &EventTime{Date: end.Format(time.DateOnly)}
	} else {
		end := pay.End
		if end.Before(pay.Start) {
			end = pay.Start
		}
		ev.Start, ev.End = At(pay.Start.UTC()), At(end.UTC())
	}
	if pay.TogavsuID != "" {
		ev.SetTogavsuID(pay.TogavsuID)
	} else {
		// Patching an outside-only event back leaves no Togavsu id on it.
		ev.ExtendedProperties = nil
	}
	return ev
}

// Insert adds the event. A Togavsu event gets an id made from its Togavsu id, so
// sending it twice can't make two copies; when Google already holds that id (an
// earlier copy deleted in Google keeps it), the copy is brought back instead.
func (p *Provider) Insert(ctx context.Context, calendarID string, pay calsync.Payload) (calsync.Remote, error) {
	c := p.client(calendarID)
	ev := event(pay)
	if pay.TogavsuID != "" {
		ev.ID = EventIDFor(pay.TogavsuID)
	}
	out, err := c.InsertEvent(ctx, calendarID, ev)
	if errors.Is(err, ErrConflict) && ev.ID != "" {
		out, err = c.RestoreEvent(ctx, calendarID, ev.ID, ev)
	}
	if err != nil {
		return calsync.Remote{}, err
	}
	return p.remote(ctx, calendarID, out)
}

// Patch replaces the event's fields with the payload.
func (p *Provider) Patch(ctx context.Context, calendarID, eventID string, pay calsync.Payload) (calsync.Remote, error) {
	out, err := p.client(calendarID).PatchEvent(ctx, calendarID, eventID, event(pay), "")
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	if err != nil {
		return calsync.Remote{}, err
	}
	if out.Cancelled() {
		// Google patches a deleted event without bringing it back.
		return calsync.Remote{}, calsync.ErrNotFound
	}
	return p.remote(ctx, calendarID, out)
}

// Delete removes the event; not found and gone count as deleted.
func (p *Provider) Delete(ctx context.Context, calendarID, eventID string) error {
	return p.client(calendarID).DeleteEvent(ctx, calendarID, eventID)
}

// Get reads one event; a deleted one is calsync.ErrNotFound.
func (p *Provider) Get(ctx context.Context, calendarID, eventID string) (calsync.Remote, error) {
	ev, err := p.client(calendarID).GetEvent(ctx, calendarID, eventID)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) || (err == nil && ev.Cancelled()) {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	if err != nil {
		return calsync.Remote{}, err
	}
	return p.remote(ctx, calendarID, ev)
}

// SetTogavsuID writes the private Togavsu id on an existing event, keeping its fields.
func (p *Provider) SetTogavsuID(ctx context.Context, calendarID, eventID, togavsuID string) (calsync.Remote, error) {
	c := p.client(calendarID)
	ev, err := c.GetEvent(ctx, calendarID, eventID)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrGone) || (err == nil && ev.Cancelled()) {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	if err != nil {
		return calsync.Remote{}, err
	}
	ev.SetTogavsuID(togavsuID)
	out, err := c.PatchEvent(ctx, calendarID, eventID, ev, ev.ETag)
	if err != nil {
		return calsync.Remote{}, err
	}
	return p.remote(ctx, calendarID, out)
}

// TogavsuID reads the private Togavsu id.
func (p *Provider) TogavsuID(ctx context.Context, calendarID, eventID string) (string, error) {
	r, err := p.Get(ctx, calendarID, eventID)
	return r.TogavsuID, err
}

// Watch opens a push channel; Google echoes token in X-Goog-Channel-Token.
func (p *Provider) Watch(ctx context.Context, calendarID, address, token string) (calsync.Watch, error) {
	ch, err := NewChannel()
	if err != nil {
		return calsync.Watch{}, err
	}
	ch.Token = token
	out, err := p.client(calendarID).Watch(ctx, calendarID, address, ch)
	if err != nil {
		return calsync.Watch{}, err
	}
	return calsync.Watch{ID: out.ID, ResourceID: out.ResourceID, Expires: out.Expiration.UTC()}, nil
}

// StopWatch closes a push channel.
func (p *Provider) StopWatch(ctx context.Context, calendarID string, w calsync.Watch) error {
	return p.client(calendarID).StopChannel(ctx, Channel{ID: w.ID, ResourceID: w.ResourceID})
}

// TestConnection reads the calendar's details without changing anything.
func (p *Provider) TestConnection(ctx context.Context, calendarID string) error {
	_, err := p.client(calendarID).ListEvents(ctx, calendarID, ListOptions{MaxResults: testReadCount})
	return err
}

// Test is the Test button: the client reads one event, writes one test event and
// deletes it, and says what happened in plain words.
func (p *Provider) Test(ctx context.Context, calendarID string) (string, error) {
	res, err := p.client(calendarID).TestConnection(ctx, calendarID)
	return res.Message, err
}

// ReadPush reads a watch channel notice: the channel token from its header. Google's
// notice has no body, and nothing of the request is kept. A notice that isn't Google's
// shape is refused.
func (p *Provider) ReadPush(r *http.Request) (string, string, error) {
	switch r.Header.Get(HeaderResourceState) {
	case "sync", "exists", "not_exists":
	default:
		return "", "", ErrBadNotification
	}
	if r.Header.Get(HeaderChannelID) == "" {
		return "", "", ErrBadNotification
	}
	if v := r.Header.Get(HeaderMessageNumber); v != "" {
		if _, err := strconv.ParseInt(v, 10, 64); err != nil {
			return "", "", ErrBadNotification
		}
	}
	return r.Header.Get(HeaderChannelToken), "", nil
}
