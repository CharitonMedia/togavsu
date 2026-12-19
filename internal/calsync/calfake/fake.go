// Package calfake is an in-memory calsync.Provider for tests. It keeps calendars of
// events with private Togavsu ids, hands out sync tokens that list only what changed,
// expands recurring series into instances, records every call with its payload, and
// can be told to fail a call. It makes no network calls.
package calfake

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync"
)

// Call is one Provider call the fake received.
type Call struct {
	Op       string
	Calendar string
	EventID  string
	Payload  calsync.Payload
}

type event struct {
	r       calsync.Remote
	version int64
}

type cal struct {
	events  map[string]*event
	expired bool
}

// Fake is the in-memory provider. The zero value is not ready; use New.
type Fake struct {
	mu      sync.Mutex
	cals    map[string]*cal
	version int64
	ids     int64
	calls   []Call
	fail    map[string]error
	refuse  map[string]error
	owners  map[string]string
	watches map[string]string
	// Now stamps each change's update time. Nil uses time.Now.
	Now func() time.Time
	// Account is the email the fake names for changes Togavsu makes.
	Account string
	// WatchFor is how long a push channel lasts. Zero channels expire at once, so the
	// engine renews them on every run.
	WatchFor time.Duration
}

var (
	_ calsync.Provider    = (*Fake)(nil)
	_ calsync.PushReader  = (*Fake)(nil)
	_ calsync.OwnerReader = (*Fake)(nil)
)

// New returns an empty fake.
func New() *Fake {
	return &Fake{cals: map[string]*cal{}, fail: map[string]error{}, refuse: map[string]error{}, owners: map[string]string{}, watches: map[string]string{}, Account: "togavsu@service.example.test"}
}

// Connector returns a calsync.Connector that signs in to f whatever the secret.
func (f *Fake) Connector() calsync.Connector {
	return func(context.Context, calsync.Account, string) (calsync.Provider, error) { return f, nil }
}

func (f *Fake) now() time.Time {
	if f.Now != nil {
		return f.Now().UTC()
	}
	return time.Now().UTC()
}

func (f *Fake) calendar(id string) *cal {
	c, ok := f.cals[id]
	if !ok {
		c = &cal{events: map[string]*event{}}
		f.cals[id] = c
	}
	return c
}

func (f *Fake) nextID() string {
	f.ids++
	return fmt.Sprintf("fake-%d", f.ids)
}

// stamp gives r a new version, etag and update time.
func (f *Fake) stamp(ev *event, by string) {
	f.version++
	ev.version = f.version
	ev.r.ETag = fmt.Sprintf("etag-%d", f.version)
	ev.r.Updated = f.now()
	ev.r.ChangedBy = by
}

// FailNext makes the next call of op ("insert", "patch", "delete", "get", "list",
// "test", "watch") return err.
func (f *Fake) FailNext(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[op] = err
}

func (f *Fake) failing(op string) error {
	err, ok := f.fail[op]
	if ok {
		delete(f.fail, op)
	}
	return err
}

// Refuse makes every insert, patch and delete on calendarID return err until Refuse is
// called again with a nil err, the way a calendar that was unshared keeps answering 403.
func (f *Fake) Refuse(calendarID string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.refuse, calendarID)
		return
	}
	f.refuse[calendarID] = err
}

// SetOwner names the owner of calendarID, as the provider would report it.
func (f *Fake) SetOwner(calendarID, email string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owners[calendarID] = email
}

// CalendarOwner returns the owner SetOwner named, or empty.
func (f *Fake) CalendarOwner(_ context.Context, calendarID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owners[calendarID], nil
}

func (f *Fake) record(c Call) { f.calls = append(f.calls, c) }

// Calls returns every call so far.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// Events lists a calendar's current events, by start.
func (f *Fake) Events(calendarID string) []calsync.Remote {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []calsync.Remote
	for _, ev := range f.calendar(calendarID).events {
		if !ev.r.Deleted {
			out = append(out, ev.r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Find returns the event carrying togavsuID in calendarID.
func (f *Fake) Find(calendarID, togavsuID string) (calsync.Remote, bool) {
	for _, r := range f.Events(calendarID) {
		if r.TogavsuID == togavsuID {
			return r, true
		}
	}
	return calsync.Remote{}, false
}

// ExpireToken makes the calendar refuse its sync tokens once, as Google's 410 does.
func (f *Fake) ExpireToken(calendarID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calendar(calendarID).expired = true
}

// --- changes made outside Togavsu, as a person in Google or Outlook would ---

// OutsideAdd adds an event as someone using the calendar would, with no Togavsu id.
func (f *Fake) OutsideAdd(calendarID string, r calsync.Remote, by string) calsync.Remote {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.ID, r.TogavsuID, r.Deleted = f.nextID(), "", false
	ev := &event{r: r}
	f.stamp(ev, by)
	f.calendar(calendarID).events[r.ID] = ev
	return ev.r
}

// OutsideSeries adds a recurring series: count instances, every apart, each one its own
// event in change lists, as Google's singleEvents and Graph's calendarView give them.
func (f *Fake) OutsideSeries(calendarID string, first calsync.Remote, every time.Duration, count int, by string) []calsync.Remote {
	f.mu.Lock()
	defer f.mu.Unlock()
	series := f.nextID()
	var out []calsync.Remote
	for i := range count {
		r := first
		shift := every * time.Duration(i)
		r.ID, r.SeriesID, r.TogavsuID = series+"_"+strconv.Itoa(i), series, ""
		r.Start, r.End = first.Start.Add(shift), first.End.Add(shift)
		ev := &event{r: r}
		f.stamp(ev, by)
		f.calendar(calendarID).events[r.ID] = ev
		out = append(out, ev.r)
	}
	return out
}

// OutsideEdit changes an event as someone using the calendar would.
func (f *Fake) OutsideEdit(calendarID, eventID string, by string, change func(*calsync.Remote)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	ev, ok := f.calendar(calendarID).events[eventID]
	if !ok || ev.r.Deleted {
		return calsync.ErrNotFound
	}
	change(&ev.r)
	f.stamp(ev, by)
	return nil
}

// OutsideDelete deletes an event as someone using the calendar would.
func (f *Fake) OutsideDelete(calendarID, eventID, by string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	ev, ok := f.calendar(calendarID).events[eventID]
	if !ok || ev.r.Deleted {
		return calsync.ErrNotFound
	}
	ev.r.Deleted = true
	f.stamp(ev, by)
	return nil
}

// --- calsync.Provider ---

// ListChanges lists events changed since token, or every event in window for an empty
// token. The fake returns instances of a series outside the window too, so the engine's
// own window check is what keeps them out.
func (f *Fake) ListChanges(_ context.Context, calendarID, token string, window calsync.Window) (calsync.Changes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "list", Calendar: calendarID})
	if err := f.failing("list"); err != nil {
		return calsync.Changes{}, err
	}
	c := f.calendar(calendarID)
	var since int64
	full := token == ""
	if !full {
		if c.expired {
			c.expired = false
			return calsync.Changes{}, calsync.ErrSyncTokenExpired
		}
		n, err := strconv.ParseInt(token, 10, 64)
		if err != nil {
			return calsync.Changes{}, calsync.ErrSyncTokenExpired
		}
		since = n
	}
	out := calsync.Changes{Full: full, NextToken: fmt.Sprint(f.version)}
	for _, ev := range c.events {
		if full && ev.r.Deleted {
			continue
		}
		if !full && ev.version <= since {
			continue
		}
		if full && ev.r.SeriesID == "" && !window.Contains(ev.r.Start, ev.r.End) {
			continue
		}
		out.Events = append(out.Events, ev.r)
	}
	sort.Slice(out.Events, func(i, j int) bool { return out.Events[i].ID < out.Events[j].ID })
	return out, nil
}

func (f *Fake) put(calendarID, id string, p calsync.Payload) calsync.Remote {
	c := f.calendar(calendarID)
	ev, ok := c.events[id]
	if !ok {
		ev = &event{r: calsync.Remote{ID: id}}
		c.events[id] = ev
	}
	ev.r.Title, ev.r.Description, ev.r.Location = p.Title, p.Description, p.Location
	ev.r.Start, ev.r.End, ev.r.AllDay, ev.r.TogavsuID, ev.r.Deleted = p.Start, p.End, p.AllDay, p.TogavsuID, false
	if p.AllDay {
		// Like Google and Graph, an all-day event holds dates: midnight UTC on the dates
		// the firm's zone gives, the end exclusive.
		loc := time.UTC
		if l, err := time.LoadLocation(p.TimeZone); err == nil && p.TimeZone != "" {
			loc = l
		}
		date := func(t time.Time) time.Time {
			t = t.In(loc)
			return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		}
		ev.r.Start, ev.r.End = date(p.Start), date(p.End)
	}
	f.stamp(ev, f.Account)
	return ev.r
}

func (f *Fake) Insert(_ context.Context, calendarID string, p calsync.Payload) (calsync.Remote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "insert", Calendar: calendarID, Payload: p})
	if err := f.failing("insert"); err != nil {
		return calsync.Remote{}, err
	}
	if err := f.refuse[calendarID]; err != nil {
		return calsync.Remote{}, err
	}
	return f.put(calendarID, f.nextID(), p), nil
}

func (f *Fake) Patch(_ context.Context, calendarID, eventID string, p calsync.Payload) (calsync.Remote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "patch", Calendar: calendarID, EventID: eventID, Payload: p})
	if err := f.failing("patch"); err != nil {
		return calsync.Remote{}, err
	}
	if err := f.refuse[calendarID]; err != nil {
		return calsync.Remote{}, err
	}
	ev, ok := f.calendar(calendarID).events[eventID]
	if !ok || ev.r.Deleted {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	if p.IfMatch != "" && p.IfMatch != ev.r.ETag {
		return calsync.Remote{}, calsync.ErrPrecondition
	}
	return f.put(calendarID, eventID, p), nil
}

// Delete removes an event; a missing or deleted one is success, as 404 and 410 are.
func (f *Fake) Delete(_ context.Context, calendarID, eventID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "delete", Calendar: calendarID, EventID: eventID})
	if err := f.failing("delete"); err != nil {
		return err
	}
	if err := f.refuse[calendarID]; err != nil {
		return err
	}
	ev, ok := f.calendar(calendarID).events[eventID]
	if !ok || ev.r.Deleted {
		return nil
	}
	ev.r.Deleted = true
	f.stamp(ev, f.Account)
	return nil
}

func (f *Fake) Get(_ context.Context, calendarID, eventID string) (calsync.Remote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "get", Calendar: calendarID, EventID: eventID})
	if err := f.failing("get"); err != nil {
		return calsync.Remote{}, err
	}
	ev, ok := f.calendar(calendarID).events[eventID]
	if !ok || ev.r.Deleted {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	return ev.r, nil
}

func (f *Fake) SetTogavsuID(_ context.Context, calendarID, eventID, togavsuID string) (calsync.Remote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "set_id", Calendar: calendarID, EventID: eventID})
	ev, ok := f.calendar(calendarID).events[eventID]
	if !ok || ev.r.Deleted {
		return calsync.Remote{}, calsync.ErrNotFound
	}
	ev.r.TogavsuID = togavsuID
	f.stamp(ev, f.Account)
	return ev.r, nil
}

func (f *Fake) TogavsuID(_ context.Context, calendarID, eventID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ev, ok := f.calendar(calendarID).events[eventID]
	if !ok || ev.r.Deleted {
		return "", calsync.ErrNotFound
	}
	return ev.r.TogavsuID, nil
}

// Watch registers a push channel; Token reads back its token for a test notice.
func (f *Fake) Watch(_ context.Context, calendarID, address, token string) (calsync.Watch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "watch", Calendar: calendarID, EventID: address})
	if err := f.failing("watch"); err != nil {
		return calsync.Watch{}, err
	}
	id := f.nextID()
	f.watches[id] = token
	return calsync.Watch{ID: id, ResourceID: "resource-" + id, Expires: f.now().Add(f.WatchFor)}, nil
}

func (f *Fake) StopWatch(_ context.Context, calendarID string, w calsync.Watch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "stop_watch", Calendar: calendarID, EventID: w.ID})
	delete(f.watches, w.ID)
	return nil
}

// WatchToken is the token a live push channel sends back.
func (f *Fake) WatchToken(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.watches[id]
}

func (f *Fake) TestConnection(_ context.Context, calendarID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "test", Calendar: calendarID})
	return f.failing("test")
}

// TokenHeader carries a fake push notice's token, as Google's X-Goog-Channel-Token does.
const TokenHeader = "X-Fake-Channel-Token"

// ReadPush reads a fake push notice.
func (f *Fake) ReadPush(r *http.Request) (string, string, error) {
	if v := r.URL.Query().Get("validationToken"); v != "" {
		return "", v, nil
	}
	token := r.Header.Get(TokenHeader)
	if token == "" {
		return "", "", errors.New("calfake: no channel token")
	}
	return token, "", nil
}

// Errorf is a provider refusal with the message a person would see.
func Errorf(format string, args ...any) error { return fmt.Errorf(format, args...) }
