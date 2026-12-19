package msgraph

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PropertyGUID is Togavsu's own property set. Togavsu made it once with a
// random UUID, as Microsoft's guide to extended properties asks.
const PropertyGUID = "8894c106-d3f4-43e4-b743-1aff2856f741"

// TogavsuIDProperty is the single-value extended property id that holds the
// Togavsu event id on every pushed event (PRD 6.4). Its form,
// "String {guid} Name name", is the documented one for a named property.
const TogavsuIDProperty = "String {" + PropertyGUID + "} Name TogavsuEventId"

// expandTogavsuID is the $expand that returns the property on reads.
const expandTogavsuID = "singleValueExtendedProperties($filter=id eq '" + TogavsuIDProperty + "')"

// preferUTC asks Graph to return every start and end in UTC.
const preferUTC = `outlook.timezone="UTC"`

// Calendar is one of a user's calendars.
type Calendar struct {
	ID                string       `json:"id"`
	Name              string       `json:"name"`
	IsDefaultCalendar bool         `json:"isDefaultCalendar"`
	CanEdit           bool         `json:"canEdit"`
	Owner             EmailAddress `json:"owner"`
}

// EmailAddress is Graph's emailAddress type.
type EmailAddress struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address,omitempty"`
}

// DateTimeTimeZone is Graph's dateTimeTimeZone type.
type DateTimeTimeZone struct {
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}

// ItemBody is Graph's itemBody type. ContentType is "text" or "html".
type ItemBody struct {
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

// Location is the part of Graph's location type Togavsu uses.
type Location struct {
	DisplayName string `json:"displayName"`
}

type extendedProperty struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

// EventInput is what Togavsu writes. Create and Patch both send every field,
// so the outside copy always matches what calendar.sync_detail allows: an
// empty Notes clears the body and an empty Location clears the location.
// Attendees are never sent, so sync never invites anyone (PRD 6.5).
type EventInput struct {
	TogavsuID string
	Subject   string
	Notes     string // plain text
	Location  string
	Start     time.Time
	End       time.Time
	// TimeZone is an IANA name for all-day events, which take the date of
	// Start and End as given. Timed events go as UTC.
	TimeZone string
	IsAllDay bool
	// ShowAs is free, tentative, busy, oof or workingElsewhere. Empty means busy.
	ShowAs string
	// Private sets sensitivity to private.
	Private bool
	// IfMatch makes an update conditional on the supplied event ETag.
	IfMatch string
}

type eventWire struct {
	Subject      string             `json:"subject"`
	Body         ItemBody           `json:"body"`
	Start        DateTimeTimeZone   `json:"start"`
	End          DateTimeTimeZone   `json:"end"`
	Location     Location           `json:"location"`
	IsAllDay     bool               `json:"isAllDay"`
	ShowAs       string             `json:"showAs"`
	Sensitivity  string             `json:"sensitivity"`
	IsReminderOn *bool              `json:"isReminderOn,omitempty"`
	Properties   []extendedProperty `json:"singleValueExtendedProperties,omitempty"`
}

func (in EventInput) wire() (eventWire, error) {
	if in.End.Before(in.Start) {
		return eventWire{}, &Error{Kind: KindConfig, Plain: "The event ends before it starts. Fix the times and save again."}
	}
	start, err := graphTime(in.Start, in.TimeZone, in.IsAllDay)
	if err != nil {
		return eventWire{}, err
	}
	end, err := graphTime(in.End, in.TimeZone, in.IsAllDay)
	if err != nil {
		return eventWire{}, err
	}
	w := eventWire{
		Subject:     in.Subject,
		Body:        ItemBody{ContentType: "text", Content: in.Notes},
		Start:       start,
		End:         end,
		Location:    Location{DisplayName: in.Location},
		IsAllDay:    in.IsAllDay,
		ShowAs:      in.ShowAs,
		Sensitivity: "normal",
	}
	if w.ShowAs == "" {
		w.ShowAs = "busy"
	}
	if in.Private {
		w.Sensitivity = "private"
	}
	if in.TogavsuID != "" {
		w.Properties = []extendedProperty{{ID: TogavsuIDProperty, Value: in.TogavsuID}}
	}
	return w, nil
}

const graphLayout = "2006-01-02T15:04:05"

func graphTime(t time.Time, zone string, allDay bool) (DateTimeTimeZone, error) {
	if !allDay {
		return DateTimeTimeZone{DateTime: t.UTC().Format(graphLayout), TimeZone: "UTC"}, nil
	}
	// Graph wants an all-day event at midnight in its zone. Only the date
	// of t, in t's own location, counts.
	if zone == "" {
		zone = "UTC"
	} else if _, err := time.LoadLocation(zone); err != nil {
		return DateTimeTimeZone{}, &Error{Kind: KindConfig, Plain: "The firm's time zone isn't one Togavsu knows. Check the time zone in Firm settings.", cause: err}
	}
	return DateTimeTimeZone{DateTime: t.Format("2006-01-02") + "T00:00:00", TimeZone: zone}, nil
}

// Event is what Graph returns. Start and End are in UTC because every read
// sends Prefer: outlook.timezone="UTC". All-day events come back at midnight
// UTC on their date; pass them back with TimeZone set to the firm's zone.
type Event struct {
	ID          string
	ETag        string
	ChangeKey   string
	ICalUID     string
	Subject     string
	Body        ItemBody
	Location    string
	Start, End  time.Time
	IsAllDay    bool
	IsCancelled bool
	ShowAs      string
	Sensitivity string
	// Type is singleInstance, occurrence, exception or seriesMaster.
	Type           string
	SeriesMasterID string
	Organizer      EmailAddress
	Created        time.Time
	LastModified   time.Time
	WebLink        string
	// TogavsuID is the extended property's value, empty on events made
	// outside Togavsu. Delta replies don't carry it; see DeltaOptions.
	TogavsuID string
	// Removed is set on a delta entry for an event deleted, cancelled or
	// moved out of the window; only ID is filled in then.
	Removed bool
}

type eventRead struct {
	ID             string           `json:"id"`
	ETag           string           `json:"@odata.etag"`
	ChangeKey      string           `json:"changeKey"`
	ICalUID        string           `json:"iCalUId"`
	Subject        string           `json:"subject"`
	Body           ItemBody         `json:"body"`
	Location       Location         `json:"location"`
	Start          DateTimeTimeZone `json:"start"`
	End            DateTimeTimeZone `json:"end"`
	IsAllDay       bool             `json:"isAllDay"`
	IsCancelled    bool             `json:"isCancelled"`
	ShowAs         string           `json:"showAs"`
	Sensitivity    string           `json:"sensitivity"`
	Type           string           `json:"type"`
	SeriesMasterID string           `json:"seriesMasterId"`
	Organizer      struct {
		EmailAddress EmailAddress `json:"emailAddress"`
	} `json:"organizer"`
	Created      string             `json:"createdDateTime"`
	LastModified string             `json:"lastModifiedDateTime"`
	WebLink      string             `json:"webLink"`
	Properties   []extendedProperty `json:"singleValueExtendedProperties"`
	Removed      *struct {
		Reason string `json:"reason"`
	} `json:"@removed"`
}

func (r eventRead) event() (Event, error) {
	e := Event{
		ID: r.ID, ETag: r.ETag, ChangeKey: r.ChangeKey, ICalUID: r.ICalUID,
		Subject: r.Subject, Body: r.Body, Location: r.Location.DisplayName,
		IsAllDay: r.IsAllDay, IsCancelled: r.IsCancelled, ShowAs: r.ShowAs,
		Sensitivity: r.Sensitivity, Type: r.Type, SeriesMasterID: r.SeriesMasterID,
		Organizer: r.Organizer.EmailAddress, WebLink: r.WebLink,
	}
	if r.Removed != nil {
		e.Removed = true
		return e, nil
	}
	for _, p := range r.Properties {
		if strings.EqualFold(p.ID, TogavsuIDProperty) {
			e.TogavsuID = p.Value
		}
	}
	parse := parseGraphTime
	if r.IsAllDay {
		parse = parseGraphDate
	}
	var err error
	if e.Start, err = parse(r.Start); err != nil {
		return e, err
	}
	if e.End, err = parse(r.End); err != nil {
		return e, err
	}
	if r.Created != "" {
		if e.Created, err = time.Parse(time.RFC3339Nano, r.Created); err != nil {
			return e, unreadable(err)
		}
	}
	if r.LastModified != "" {
		if e.LastModified, err = time.Parse(time.RFC3339Nano, r.LastModified); err != nil {
			return e, unreadable(err)
		}
	}
	return e, nil
}

// parseGraphDate reads an all-day start or end. All-day events float, so
// only the date counts; it comes back at midnight UTC on that date.
func parseGraphDate(d DateTimeTimeZone) (time.Time, error) {
	if len(d.DateTime) < 10 {
		return time.Time{}, unreadable(nil)
	}
	t, err := time.Parse("2006-01-02", d.DateTime[:10])
	if err != nil {
		return time.Time{}, unreadable(err)
	}
	return t, nil
}

func parseGraphTime(d DateTimeTimeZone) (time.Time, error) {
	if d.DateTime == "" {
		return time.Time{}, nil
	}
	loc := time.UTC
	if d.TimeZone != "" && !strings.EqualFold(d.TimeZone, "UTC") {
		l, err := time.LoadLocation(d.TimeZone)
		if err != nil {
			return time.Time{}, unreadable(err)
		}
		loc = l
	}
	// Graph sends up to seven fractional digits with no offset.
	t, err := time.ParseInLocation("2006-01-02T15:04:05.9999999", d.DateTime, loc)
	if err != nil {
		return time.Time{}, unreadable(err)
	}
	return t.UTC(), nil
}

func unreadable(err error) *Error {
	return &Error{Kind: KindProvider, Plain: "Microsoft sent an event time Togavsu couldn't read. Try again.", cause: err}
}

func readHeader() http.Header {
	return http.Header{"Prefer": {preferUTC}}
}

// ListCalendars returns every calendar of a user, following paging links.
func (c *Client) ListCalendars(ctx context.Context, userID string) ([]Calendar, error) {
	p, err := userPath(userID)
	if err != nil {
		return nil, err
	}
	var all []Calendar
	next := p + "/calendars"
	for next != "" {
		var page struct {
			Value    []Calendar `json:"value"`
			NextLink string     `json:"@odata.nextLink"`
		}
		if _, err := c.do(ctx, http.MethodGet, next, nil, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Value...)
		next = page.NextLink
	}
	return all, nil
}

// CreateEvent writes a new event with the Togavsu id as an extended property.
func (c *Client) CreateEvent(ctx context.Context, userID, calendarID string, in EventInput) (Event, error) {
	p, err := calendarPath(userID, calendarID)
	if err != nil {
		return Event{}, err
	}
	w, err := in.wire()
	if err != nil {
		return Event{}, err
	}
	var out eventRead
	if _, err := c.do(ctx, http.MethodPost, p+"/events", readHeader(), w, &out); err != nil {
		return Event{}, err
	}
	return written(out, in)
}

// GetEvent reads one event and its Togavsu id.
func (c *Client) GetEvent(ctx context.Context, userID, calendarID, eventID string) (Event, error) {
	p, err := eventPath(userID, calendarID, eventID)
	if err != nil {
		return Event{}, err
	}
	var out eventRead
	q := url.Values{"$expand": {expandTogavsuID}}
	if _, err := c.do(ctx, http.MethodGet, p+"?"+q.Encode(), readHeader(), nil, &out); err != nil {
		return Event{}, err
	}
	return out.event()
}

// PatchEvent replaces the fields Togavsu controls on an existing event.
func (c *Client) PatchEvent(ctx context.Context, userID, calendarID, eventID string, in EventInput) (Event, error) {
	p, err := eventPath(userID, calendarID, eventID)
	if err != nil {
		return Event{}, err
	}
	w, err := in.wire()
	if err != nil {
		return Event{}, err
	}
	var out eventRead
	headers := readHeader()
	if in.IfMatch != "" {
		headers.Set("If-Match", in.IfMatch)
	}
	if _, err := c.do(ctx, http.MethodPatch, p, headers, w, &out); err != nil {
		return Event{}, err
	}
	return written(out, in)
}

// DeleteEvent removes an event. An event that's already gone (404 or 410)
// counts as deleted, as PRD 6.2 asks.
func (c *Client) DeleteEvent(ctx context.Context, userID, calendarID, eventID string) error {
	p, err := eventPath(userID, calendarID, eventID)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodDelete, p, nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func eventPath(userID, calendarID, eventID string) (string, error) {
	p, err := calendarPath(userID, calendarID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(eventID) == "" {
		return "", &Error{Kind: KindConfig, Plain: "This event has no Outlook id yet. Sync the calendar and try again."}
	}
	return p + "/events/" + url.PathEscape(eventID), nil
}

// written reads a create or patch reply. Graph doesn't return extended
// properties there without $expand, so the id just written is filled in.
func written(out eventRead, in EventInput) (Event, error) {
	e, err := out.event()
	if err == nil && e.TogavsuID == "" {
		e.TogavsuID = in.TogavsuID
	}
	return e, err
}
