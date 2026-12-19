package msgraph

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync"
)

// Options point the provider at Microsoft, or at a test fake. The zero value reaches
// Microsoft's own addresses with http.DefaultClient.
type Options struct {
	HTTPClient *http.Client
	Now        func() time.Time
}

// Connector signs in to Microsoft Graph with an account's tenant id, client id and
// client secret, for the sync engine (calsync.Connector).
func Connector(opt Options) calsync.Connector {
	return func(_ context.Context, a calsync.Account, secret string) (calsync.Provider, error) {
		c, err := New(Config{TenantID: a.Settings.TenantID, ClientID: a.Settings.ClientID, ClientSecret: secret, HTTPClient: opt.HTTPClient, Now: opt.Now})
		if err != nil {
			return nil, err
		}
		return &Provider{c: c, defaults: map[string]string{}}, nil
	}
}

// Provider adapts the client to the sync engine's calsync.Provider. A linked calendar
// is named "user" for that user's default calendar, or "user/calendar id" for another
// of their calendars; user is a user principal name (their work email) or object id.
type Provider struct {
	c *Client
	// defaults caches each user's default calendar id.
	mu       sync.Mutex
	defaults map[string]string
}

var (
	_ calsync.Provider    = (*Provider)(nil)
	_ calsync.PushReader  = (*Provider)(nil)
	_ calsync.Tester      = (*Provider)(nil)
	_ calsync.OwnerReader = (*Provider)(nil)
)

// String keeps the secret out of formatted output.
func (p *Provider) String() string { return "msgraph.Provider(" + p.c.String() + ")" }

// calendar splits a linked calendar into its user and calendar id, looking up the
// user's default calendar when none is named.
func (p *Provider) calendar(ctx context.Context, linked string) (string, string, error) {
	user, cal, _ := strings.Cut(strings.TrimSpace(linked), "/")
	if cal != "" {
		return user, cal, nil
	}
	p.mu.Lock()
	cal, ok := p.defaults[user]
	p.mu.Unlock()
	if ok {
		return user, cal, nil
	}
	cals, err := p.c.ListCalendars(ctx, user)
	if err != nil {
		return "", "", err
	}
	for _, c := range cals {
		if c.IsDefaultCalendar {
			cal = c.ID
			break
		}
	}
	if cal == "" {
		return "", "", &Error{Kind: KindNotFound, Plain: "Microsoft lists no default calendar for " + user + ". Enter the calendar as user/calendar id."}
	}
	p.mu.Lock()
	p.defaults[user] = cal
	p.mu.Unlock()
	return user, cal, nil
}

// syncState is the token the engine stores: the day the delta round's window started
// and Graph's delta link. The window is fixed into the link, so a new day starts a full
// round and the window follows calendar.sync_window_days.
func syncState(day, link string) string { return day + "|" + link }

// ListChanges is a calendarView delta round with recurring series as their instances.
func (p *Provider) ListChanges(ctx context.Context, linked, state string, w calsync.Window) (calsync.Changes, error) {
	user, cal, err := p.calendar(ctx, linked)
	if err != nil {
		return calsync.Changes{}, err
	}
	day := w.From.UTC().Format(time.DateOnly)
	link := ""
	if state != "" {
		have, l, ok := strings.Cut(state, "|")
		if !ok || have != day || l == "" {
			return calsync.Changes{}, calsync.ErrSyncTokenExpired
		}
		link = l
	}
	res, err := p.c.SyncDelta(ctx, user, cal, Window{Start: w.From, End: w.To}, link, DeltaOptions{ResolveTogavsuIDs: true})
	if errors.Is(err, ErrResyncRequired) {
		return calsync.Changes{}, calsync.ErrSyncTokenExpired
	}
	if err != nil {
		return calsync.Changes{}, err
	}
	out := calsync.Changes{NextToken: syncState(day, res.DeltaLink), Full: link == ""}
	for _, ev := range res.Events {
		if ev.Type == "seriesMaster" {
			continue
		}
		if ev.Removed {
			// Graph sends @removed for an event that left the window as well as for a
			// deleted one. One that still exists comes through as a change.
			full, err := p.c.GetEvent(ctx, user, cal, ev.ID)
			switch {
			case errors.Is(err, ErrNotFound):
			case err != nil:
				return calsync.Changes{}, err
			case !full.IsCancelled:
				ev = full
			}
		}
		out.Events = append(out.Events, remote(ev))
	}
	return out, nil
}

// remote reads a Graph event for the engine. All-day events come back at midnight UTC
// on their dates, which is what the engine expects. ChangedBy stays empty: Graph's event
// resource has no field for who last changed it (organizer is who made it, and
// lastModifiedDateTime is only a time), so the history line for a change made in Outlook
// has no email (PRD 6.5, CAL-05).
func remote(ev Event) calsync.Remote {
	r := calsync.Remote{ID: ev.ID, ETag: ev.ETag, SeriesID: ev.SeriesMasterID, Title: ev.Subject, Description: ev.Body.Content,
		Location: ev.Location, Start: ev.Start.UTC(), End: ev.End.UTC(), AllDay: ev.IsAllDay, Updated: ev.LastModified.UTC(),
		TogavsuID: ev.TogavsuID, Deleted: ev.Removed || ev.IsCancelled}
	return r
}

// input is the Graph body for a payload. Attendees are never sent.
func input(pay calsync.Payload) EventInput {
	in := EventInput{TogavsuID: pay.TogavsuID, Subject: pay.Title, Notes: pay.Description, Location: pay.Location,
		Start: pay.Start, End: pay.End, IsAllDay: pay.AllDay, ShowAs: "busy", Private: pay.Busy, IfMatch: pay.IfMatch}
	if in.End.Before(in.Start) {
		in.End = in.Start
	}
	if pay.AllDay {
		in.TimeZone = pay.TimeZone
		if loc, err := time.LoadLocation(pay.TimeZone); err == nil && pay.TimeZone != "" {
			in.Start, in.End = pay.Start.In(loc), pay.End.In(loc)
		}
		if !in.End.After(in.Start) {
			in.End = in.Start.AddDate(0, 0, 1)
		}
	}
	return in
}

// Insert creates the event with the Togavsu id as an extended property.
func (p *Provider) Insert(ctx context.Context, linked string, pay calsync.Payload) (calsync.Remote, error) {
	user, cal, err := p.calendar(ctx, linked)
	if err != nil {
		return calsync.Remote{}, err
	}
	ev, err := p.c.CreateEvent(ctx, user, cal, input(pay))
	if err != nil {
		return calsync.Remote{}, err
	}
	return remote(ev), nil
}

// Patch replaces the event's fields with the payload.
func (p *Provider) Patch(ctx context.Context, linked, eventID string, pay calsync.Payload) (calsync.Remote, error) {
	user, cal, err := p.calendar(ctx, linked)
	if err != nil {
		return calsync.Remote{}, err
	}
	ev, err := p.c.PatchEvent(ctx, user, cal, eventID, input(pay))
	var graphErr *Error
	if errors.As(err, &graphErr) && graphErr.Status == http.StatusPreconditionFailed {
		return calsync.Remote{}, calsync.ErrPrecondition
	}
	if errors.Is(err, ErrNotFound) {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	if err != nil {
		return calsync.Remote{}, err
	}
	return remote(ev), nil
}

// Delete removes the event; not found and gone count as deleted.
func (p *Provider) Delete(ctx context.Context, linked, eventID string) error {
	user, cal, err := p.calendar(ctx, linked)
	if err != nil {
		return err
	}
	return p.c.DeleteEvent(ctx, user, cal, eventID)
}

// Get reads one event; calsync.ErrNotFound when it's gone.
func (p *Provider) Get(ctx context.Context, linked, eventID string) (calsync.Remote, error) {
	user, cal, err := p.calendar(ctx, linked)
	if err != nil {
		return calsync.Remote{}, err
	}
	ev, err := p.c.GetEvent(ctx, user, cal, eventID)
	if errors.Is(err, ErrNotFound) || (err == nil && ev.IsCancelled) {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	if err != nil {
		return calsync.Remote{}, err
	}
	return remote(ev), nil
}

// SetTogavsuID writes the Togavsu id on an existing event, keeping its fields.
func (p *Provider) SetTogavsuID(ctx context.Context, linked, eventID, togavsuID string) (calsync.Remote, error) {
	user, cal, err := p.calendar(ctx, linked)
	if err != nil {
		return calsync.Remote{}, err
	}
	ev, err := p.c.GetEvent(ctx, user, cal, eventID)
	if errors.Is(err, ErrNotFound) {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	if err != nil {
		return calsync.Remote{}, err
	}
	in := EventInput{TogavsuID: togavsuID, Subject: ev.Subject, Notes: ev.Body.Content, Location: ev.Location, Start: ev.Start,
		End: ev.End, IsAllDay: ev.IsAllDay, ShowAs: ev.ShowAs, Private: ev.Sensitivity == "private"}
	out, err := p.c.PatchEvent(ctx, user, cal, eventID, in)
	if err != nil {
		return calsync.Remote{}, err
	}
	return remote(out), nil
}

// TogavsuID reads the Togavsu id property.
func (p *Provider) TogavsuID(ctx context.Context, linked, eventID string) (string, error) {
	r, err := p.Get(ctx, linked, eventID)
	return r.TogavsuID, err
}

// subscriptionLife is how long a subscription asks to last: Graph's own limit for
// Outlook events, less an hour so a clock a little ahead of Microsoft's isn't refused.
// The engine renews it before then.
func subscriptionLife() time.Duration { return EventSubscriptionLimit() - time.Hour }

// Watch creates a change subscription on the calendar's events; Graph echoes token as
// the clientState of every notice.
func (p *Provider) Watch(ctx context.Context, linked, address, token string) (calsync.Watch, error) {
	user, cal, err := p.calendar(ctx, linked)
	if err != nil {
		return calsync.Watch{}, err
	}
	sub, err := p.c.CreateSubscription(ctx, SubscriptionInput{UserID: user, CalendarID: cal, NotificationURL: address, ClientState: token,
		Expires: p.c.now().Add(subscriptionLife())})
	if err != nil {
		return calsync.Watch{}, err
	}
	return calsync.Watch{ID: sub.ID, ResourceID: sub.Resource, Expires: sub.Expires}, nil
}

// StopWatch deletes the subscription.
func (p *Provider) StopWatch(ctx context.Context, _ string, w calsync.Watch) error {
	return p.c.DeleteSubscription(ctx, w.ID)
}

// CalendarOwner is calsync.OwnerReader: the owner address Graph gives for a linked
// calendar ("user" for the default one, or "user/calendar id"). It reads the user's list
// of calendars, one call, and returns calsync.ErrNotFound when the user or the calendar
// isn't there.
func (p *Provider) CalendarOwner(ctx context.Context, linked string) (string, error) {
	user, cal, _ := strings.Cut(strings.TrimSpace(linked), "/")
	cals, err := p.c.ListCalendars(ctx, user)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUserNotFound) {
		return "", calsync.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	for _, c := range cals {
		if (cal == "" && c.IsDefaultCalendar) || (cal != "" && c.ID == cal) {
			return c.Owner.Address, nil
		}
	}
	return "", calsync.ErrNotFound
}

// TestConnection reads the calendar's list of calendars without changing anything.
func (p *Provider) TestConnection(ctx context.Context, linked string) error {
	_, _, err := p.calendar(ctx, linked)
	return err
}

// Test is the Test button: the client reads one event, writes one test event and
// deletes it, and says what happened in plain words.
func (p *Provider) Test(ctx context.Context, linked string) (string, error) {
	user, cal, err := p.calendar(ctx, linked)
	if err != nil {
		return "", err
	}
	res, err := p.c.TestConnection(ctx, user, cal)
	return res.Message, err
}

// ReadPush reads a Graph notice. The subscription handshake carries a validationToken
// to send straight back. Otherwise the notice's clientState is the token; every notice
// in one post is for the same subscription, so the first one's is used. Nothing from
// the body is kept.
func (p *Provider) ReadPush(r *http.Request) (string, string, error) {
	if v, ok := r.URL.Query()["validationToken"]; ok {
		return "", strings.Join(v, ""), nil
	}
	var body struct {
		Value []struct {
			ClientState string `json:"clientState"`
		} `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxNotificationBody)).Decode(&body); err != nil {
		return "", "", err
	}
	if len(body.Value) == 0 {
		return "", "", errors.New("msgraph: a notice with no notifications")
	}
	state := body.Value[0].ClientState
	for _, n := range body.Value[1:] {
		if n.ClientState != state {
			return "", "", errors.New("msgraph: notices with different client states")
		}
	}
	return state, "", nil
}
