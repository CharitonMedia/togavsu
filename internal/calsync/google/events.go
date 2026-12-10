package google

import (
	"context"
	"encoding/base32"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// TogavsuIDProperty is the private extended property that holds the Togavsu event id on
// every event Togavsu pushes (PRD 6.4). Private properties are visible only on this copy.
const TogavsuIDProperty = "togavsuEventId"

// testProperty marks the connection test's event.
const testProperty = "togavsuConnectionTest"

// Event is a Google Calendar event resource, as far as sync needs it. Times stay Google's
// ISO strings; parse them with EventTime.Time.
type Event struct {
	ID                 string              `json:"id,omitempty"`
	Status             string              `json:"status,omitempty"` // confirmed, tentative or cancelled
	ETag               string              `json:"etag,omitempty"`
	HTMLLink           string              `json:"htmlLink,omitempty"`
	ICalUID            string              `json:"iCalUID,omitempty"`
	Created            string              `json:"created,omitempty"`
	Updated            string              `json:"updated,omitempty"`
	Summary            string              `json:"summary,omitempty"`
	Description        string              `json:"description,omitempty"`
	Location           string              `json:"location,omitempty"`
	Start              *EventTime          `json:"start,omitempty"`
	End                *EventTime          `json:"end,omitempty"`
	Transparency       string              `json:"transparency,omitempty"` // opaque (busy) or transparent
	Visibility         string              `json:"visibility,omitempty"`   // default, public, private, confidential
	Creator            *Person             `json:"creator,omitempty"`      // who made it; never changes on an edit
	Organizer          *Person             `json:"organizer,omitempty"`    // read-only; never changes on an edit
	Attendees          []Attendee          `json:"attendees,omitempty"`
	HangoutLink        string              `json:"hangoutLink,omitempty"`
	Recurrence         []string            `json:"recurrence,omitempty"`
	RecurringEventID   string              `json:"recurringEventId,omitempty"`
	OriginalStartTime  *EventTime          `json:"originalStartTime,omitempty"`
	ExtendedProperties *ExtendedProperties `json:"extendedProperties,omitempty"`
}

// EventTime is Google's start or end: DateTime for a timed event, Date for an all-day one.
type EventTime struct {
	DateTime string `json:"dateTime,omitempty"`
	Date     string `json:"date,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
}

// Person is an event's creator or organizer.
type Person struct {
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Self        bool   `json:"self,omitempty"`
}

// Attendee is read from Google only. Togavsu never sends attendees, so sync never invites
// anyone (PRD 6.5).
type Attendee struct {
	Email          string `json:"email,omitempty"`
	DisplayName    string `json:"displayName,omitempty"`
	ResponseStatus string `json:"responseStatus,omitempty"`
	Self           bool   `json:"self,omitempty"`
	Organizer      bool   `json:"organizer,omitempty"`
}

// ExtendedProperties are an event's private and shared key/value pairs.
type ExtendedProperties struct {
	Private map[string]string `json:"private,omitempty"`
	Shared  map[string]string `json:"shared,omitempty"`
}

// At is a timed EventTime in RFC 3339.
func At(t time.Time) *EventTime { return &EventTime{DateTime: t.Format(time.RFC3339)} }

// OnDate is an all-day EventTime. Google's all-day end date is the day after the last day.
func OnDate(date string) *EventTime { return &EventTime{Date: date} }

// Time is the instant this EventTime names. An all-day date is midnight in TimeZone, or
// UTC when there is none. Google rarely sets TimeZone on all-day events; use TimeIn with the
// calendar's zone for those.
func (t *EventTime) Time() (time.Time, error) { return t.TimeIn("") }

// TimeIn is Time with a fallback zone (the calendar's, from EventPage.TimeZone) for an
// all-day date that names none.
func (t *EventTime) TimeIn(calendarZone string) (time.Time, error) {
	if t == nil {
		return time.Time{}, localError("time", KindInvalid, "The event has no start or end time.")
	}
	if t.DateTime != "" {
		return time.Parse(time.RFC3339, t.DateTime)
	}
	loc := time.UTC
	for _, zone := range []string{t.TimeZone, calendarZone} {
		if zone == "" {
			continue
		}
		if l, err := time.LoadLocation(zone); err == nil {
			loc = l
			break
		}
	}
	return time.ParseInLocation(time.DateOnly, t.Date, loc)
}

// ChangedBy is the email of whoever last changed the event, as far as the Events resource
// says, and it is always "". Google's Events resource names no editor: creator and
// organizer are read-only and stay the same on every edit, and updated is only a time.
// Don't use Creator or Organizer in its place; they would name someone who may not have
// made the change. The email for a history line (PRD 6.5, CAL-05) comes only from the
// Google Workspace audit log, through EditorLookup: that works only on a Workspace
// connection with an admin email for domain-wide delegation and the optional
// ReportsScope granted. Anywhere else, the history names Google with no email, and the
// Editor's Why says why.
func (e Event) ChangedBy() string { return "" }

// TogavsuID is the Togavsu event id this event carries, or "" for an event made outside.
func (e Event) TogavsuID() string {
	if e.ExtendedProperties == nil {
		return ""
	}
	return e.ExtendedProperties.Private[TogavsuIDProperty]
}

// SetTogavsuID stores the Togavsu event id in the private extended properties.
func (e *Event) SetTogavsuID(id string) {
	if e.ExtendedProperties == nil {
		e.ExtendedProperties = &ExtendedProperties{}
	}
	if e.ExtendedProperties.Private == nil {
		e.ExtendedProperties.Private = map[string]string{}
	}
	e.ExtendedProperties.Private[TogavsuIDProperty] = id
}

// Cancelled is true for a deleted event, as Google reports it in an incremental sync.
func (e Event) Cancelled() bool { return e.Status == "cancelled" }

// UpdatedTime parses Updated.
func (e Event) UpdatedTime() (time.Time, error) { return time.Parse(time.RFC3339Nano, e.Updated) }

// eventIDEncoding is base32hex in lower case: Google's event id alphabet is a-v and 0-9.
var eventIDEncoding = base32.NewEncoding("0123456789abcdefghijklmnopqrstuv").WithPadding(base32.NoPadding)

// EventIDFor turns a Togavsu event id into a valid Google event id. Inserting with it makes
// an insert safe to send twice: the second answers ErrConflict instead of adding a copy.
func EventIDFor(togavsuID string) string {
	return "tv" + eventIDEncoding.EncodeToString([]byte(togavsuID))
}

// eventWrite is the body Togavsu sends. It has no attendees field on purpose. Summary,
// description and location are always sent, so a patch that lowers the detail level clears
// them in Google.
type eventWrite struct {
	ID                 string              `json:"id,omitempty"`
	Status             string              `json:"status,omitempty"`
	Summary            string              `json:"summary"`
	Description        string              `json:"description"`
	Location           string              `json:"location"`
	Start              *EventTime          `json:"start,omitempty"`
	End                *EventTime          `json:"end,omitempty"`
	Transparency       string              `json:"transparency,omitempty"`
	Visibility         string              `json:"visibility,omitempty"`
	ExtendedProperties *ExtendedProperties `json:"extendedProperties,omitempty"`
}

func writeBody(e Event) eventWrite {
	return eventWrite{ID: e.ID, Status: e.Status, Summary: e.Summary, Description: e.Description, Location: e.Location,
		Start: e.Start, End: e.End, Transparency: e.Transparency, Visibility: e.Visibility, ExtendedProperties: e.ExtendedProperties}
}

// patchBody is eventWrite with start and end that name the unused field as null. Google
// merges nested objects on a patch, so moving an all-day event to a time (or back) must
// clear the other field or Google keeps both.
type patchBody struct {
	eventWrite
	Start *patchEventTime `json:"start,omitempty"`
	End   *patchEventTime `json:"end,omitempty"`
}

type patchEventTime struct {
	DateTime *string `json:"dateTime"`
	Date     *string `json:"date"`
	TimeZone string  `json:"timeZone,omitempty"`
}

func patchTime(t *EventTime) *patchEventTime {
	if t == nil {
		return nil
	}
	out := &patchEventTime{TimeZone: t.TimeZone}
	if t.DateTime != "" {
		out.DateTime = &t.DateTime
	} else {
		out.Date = &t.Date
	}
	return out
}

// noInvites keeps Google from emailing anyone about a change Togavsu makes.
func noInvites() url.Values { return url.Values{"sendUpdates": {"none"}} }

// InsertEvent is events.insert. Set ev.ID (see EventIDFor) to choose the id; leave it empty
// to let Google pick. Attendees are never sent. Returns the event as Google stored it.
func (c *Client) InsertEvent(ctx context.Context, calendarID string, ev Event) (Event, error) {
	var out Event
	_, err := c.call(ctx, "events.insert", http.MethodPost, calPath(calendarID, "events"), noInvites(), nil, writeBody(ev), &out)
	return out, err
}

// PatchEvent is events.patch. Title, notes and location are replaced with ev's values, and
// an empty one clears the field in Google. Start, end, transparency, visibility, status and
// extended properties change only when set. ifMatch, when not empty, is the etag the change
// is based on; Google answers ErrPrecondition when the event has changed since.
func (c *Client) PatchEvent(ctx context.Context, calendarID, eventID string, ev Event, ifMatch string) (Event, error) {
	var h http.Header
	if ifMatch != "" {
		h = http.Header{"If-Match": {ifMatch}}
	}
	body := patchBody{eventWrite: writeBody(ev), Start: patchTime(ev.Start), End: patchTime(ev.End)}
	body.ID = ""
	var out Event
	_, err := c.call(ctx, "events.patch", http.MethodPatch, calPath(calendarID, "events", eventID), noInvites(), h, body, &out)
	return out, err
}

// RestoreEvent brings back an event deleted in Google: a patch that sets status confirmed
// with ev's content. Google keeps a deleted event's id, so inserting it again would fail.
func (c *Client) RestoreEvent(ctx context.Context, calendarID, eventID string, ev Event) (Event, error) {
	ev.Status = "confirmed"
	return c.PatchEvent(ctx, calendarID, eventID, ev, "")
}

// GetEvent is events.get. A deleted event comes back with status cancelled; an unknown one
// is ErrNotFound.
func (c *Client) GetEvent(ctx context.Context, calendarID, eventID string) (Event, error) {
	var out Event
	_, err := c.call(ctx, "events.get", http.MethodGet, calPath(calendarID, "events", eventID), nil, nil, nil, &out)
	return out, err
}

// DeleteEvent is events.delete. A 404 or 410 from Google counts as success (PRD 6.2), so
// deleting twice is fine.
func (c *Client) DeleteEvent(ctx context.Context, calendarID, eventID string) error {
	_, err := c.call(ctx, "events.delete", http.MethodDelete, calPath(calendarID, "events", eventID), noInvites(), nil, nil, nil)
	if e, ok := err.(*Error); ok && (e.Kind == KindNotFound || e.Kind == KindGone) {
		return nil
	}
	return err
}

// ListOptions are events.list query parameters. Google refuses SyncToken together with
// TimeMin, TimeMax or PrivateProperty; ListEvents checks that before calling.
type ListOptions struct {
	SyncToken       string
	PageToken       string
	TimeMin         time.Time // events ending after this
	TimeMax         time.Time // events starting before this
	SingleEvents    bool      // expand recurring series into their instances
	ShowDeleted     bool
	MaxResults      int               // 0 leaves Google's default
	PrivateProperty map[string]string // privateExtendedProperty=key=value filters
}

// EventPage is one page of events.list.
type EventPage struct {
	Events        []Event `json:"items"`
	NextPageToken string  `json:"nextPageToken"`
	NextSyncToken string  `json:"nextSyncToken"`
	TimeZone      string  `json:"timeZone"`
	Updated       string  `json:"updated"`
}

// ListEvents is one events.list call. An expired sync token is ErrFullSyncRequired.
func (c *Client) ListEvents(ctx context.Context, calendarID string, opt ListOptions) (EventPage, error) {
	if opt.SyncToken != "" && (!opt.TimeMin.IsZero() || !opt.TimeMax.IsZero() || len(opt.PrivateProperty) > 0) {
		return EventPage{}, localError("events.list", KindInvalid, "Togavsu asked for changes since a sync token together with a time window or event filter, which Google doesn't allow, so nothing was sent to Google.")
	}
	q := url.Values{}
	if opt.SyncToken != "" {
		q.Set("syncToken", opt.SyncToken)
	}
	if opt.PageToken != "" {
		q.Set("pageToken", opt.PageToken)
	}
	if !opt.TimeMin.IsZero() {
		q.Set("timeMin", opt.TimeMin.UTC().Format(time.RFC3339))
	}
	if !opt.TimeMax.IsZero() {
		q.Set("timeMax", opt.TimeMax.UTC().Format(time.RFC3339))
	}
	if opt.SingleEvents {
		q.Set("singleEvents", "true")
	}
	if opt.ShowDeleted {
		q.Set("showDeleted", "true")
	}
	if opt.MaxResults > unset {
		q.Set("maxResults", strconv.Itoa(opt.MaxResults))
	}
	for k, v := range opt.PrivateProperty {
		q.Add("privateExtendedProperty", k+"="+v)
	}
	var page EventPage
	_, err := c.call(ctx, "events.list", http.MethodGet, calPath(calendarID, "events"), q, nil, nil, &page)
	if e, ok := err.(*Error); ok && e.Kind == KindGone {
		e.Kind = KindFullSync // on a list, 410 only ever means the token is no good
	}
	return page, err
}

// SyncRequest asks for a calendar's changes. With no SyncToken it is a full read of the
// window [TimeMin, TimeMax); with one, only what changed since. Recurring series always
// come back as their single instances (PRD 6.5).
type SyncRequest struct {
	SyncToken        string
	TimeMin, TimeMax time.Time
	PageSize         int // 0 leaves Google's default
}

// SyncResult is every page of one sync. Store NextSyncToken for the next call.
type SyncResult struct {
	// Events are the changes inside the window, every deletion, and every change to an
	// event that carries a Togavsu id wherever it now sits, so a move out of the window
	// still reaches Togavsu.
	Events []Event
	// Outside are changes to events made outside Togavsu that now fall outside the window.
	// The token moves past them, so a caller that ignores them should read the calendar in
	// full when its window moves forward.
	Outside       []Event
	NextSyncToken string
	Full          bool // true when this was a full read rather than an incremental one
}

// Sync reads every page of a full or incremental sync. Google ignores the window on an
// incremental sync, so Sync sorts changes outside it into Outside (see SyncResult);
// deletions always come through in Events, since Google sends them without times. When the
// token has expired Sync returns ErrFullSyncRequired, and the caller starts again with no
// token.
func (c *Client) Sync(ctx context.Context, calendarID string, r SyncRequest) (SyncResult, error) {
	res := SyncResult{Full: r.SyncToken == ""}
	opt := ListOptions{SingleEvents: true, SyncToken: r.SyncToken, MaxResults: r.PageSize}
	if res.Full {
		opt.TimeMin, opt.TimeMax = r.TimeMin, r.TimeMax
	}
	for {
		page, err := c.ListEvents(ctx, calendarID, opt)
		if err != nil {
			return SyncResult{}, err
		}
		for _, ev := range page.Events {
			if res.Full || ev.Cancelled() || ev.TogavsuID() != "" || inWindow(ev, page.TimeZone, r.TimeMin, r.TimeMax) {
				res.Events = append(res.Events, ev)
			} else {
				res.Outside = append(res.Outside, ev)
			}
		}
		if page.NextPageToken == "" {
			res.NextSyncToken = page.NextSyncToken
			return res, nil
		}
		opt.PageToken = page.NextPageToken
	}
}

// inWindow uses Google's own window rule: the event ends after min and starts before max.
func inWindow(ev Event, zone string, min, max time.Time) bool {
	if !min.IsZero() {
		end, err := ev.End.TimeIn(zone)
		if err == nil && !end.After(min) {
			return false
		}
	}
	if !max.IsZero() {
		start, err := ev.Start.TimeIn(zone)
		if err == nil && !start.Before(max) {
			return false
		}
	}
	return true
}

// FindByTogavsuID lists the live events that carry a Togavsu event id. Use it to find a
// copy whose insert answer was lost.
func (c *Client) FindByTogavsuID(ctx context.Context, calendarID, togavsuID string) ([]Event, error) {
	var out []Event
	opt := ListOptions{PrivateProperty: map[string]string{TogavsuIDProperty: togavsuID}}
	for {
		page, err := c.ListEvents(ctx, calendarID, opt)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Events...)
		if page.NextPageToken == "" {
			return out, nil
		}
		opt.PageToken = page.NextPageToken
	}
}
