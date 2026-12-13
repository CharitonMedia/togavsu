package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/calfake"
	"github.com/CharitonMedia/togavsu/internal/calsync/google"
	"github.com/CharitonMedia/togavsu/internal/calsync/google/googlefake"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph/msgraphfake"
)

// The calendar sync acceptance cases (batch 3 PRD 6.8) run on the composed core
// against three outside calendars: the in-memory provider, the Google Calendar client
// with the Google fake, and the Microsoft Graph client with the Graph fake. Each fake
// serves only its own test host.

// syncCall is one outside write or read, in the same words for every backend.
type syncCall struct {
	Op                           string // insert, patch, delete, get or list
	Calendar                     string
	Title, Description, Location string
}

// syncBackend is one outside calendar service a test drives.
type syncBackend interface {
	name() string
	// label is the provider's name as history lines and notices say it.
	label() string
	connectors() map[string]calsync.Connector
	// account is the POST body that connects it, and markers the credential text that
	// must never leave the sealed store.
	account() map[string]any
	markers() []string
	// other is an account body for the other provider, which a test stores but never
	// signs in to, and its marker.
	other() (map[string]any, string)
	firmCalendar() string
	// addUser gives a firm user a calendar the account can reach at their email.
	addUser(email string)
	find(cal, togavsuID string) (calsync.Remote, bool)
	events(cal string) []calsync.Remote
	outsideAdd(cal string, r calsync.Remote, by string) string
	outsideSeries(cal string, first calsync.Remote, every time.Duration, count int, by string)
	outsideEdit(cal, id, by string, change func(*calsync.Remote))
	outsideDelete(cal, id, by string)
	// failNext makes the next call of op (insert, patch) fail with message.
	failNext(op, message string)
	// refuseRead makes the next read of events fail as access denied.
	refuseRead()
	// refuseWrites makes every write to cal fail as forbidden until it's called again
	// with on false, like a calendar that is no longer shared, and returns the text the
	// Connected calendars page shows for the refusal.
	refuseWrites(cal string, on bool) string
	calls() []syncCall
	// changedBy is whom a history line names for an outside change made by by: empty
	// when the provider doesn't report who made a change (PRD 6.5, CAL-05).
	changedBy(by string) string
	// serve sends the provider's push notices to the core at base.
	serve(base string)
	// deliver sends the push notices waiting for cal and returns each answer's status.
	deliver(t *testing.T, base, cal string) []int
	// forge copies the last notice delivered twice: once with marker added to its body,
	// once with a token that doesn't match.
	forge(t *testing.T, base, marker string) (withMarker, wrong *http.Request)
}

// forEachBackend runs f once per outside calendar service.
func forEachBackend(t *testing.T, f func(t *testing.T, b syncBackend)) {
	for _, mk := range []func(*testing.T) syncBackend{newFakeBackend, newGoogleBackend, newGraphBackend} {
		b := mk(t)
		t.Run(b.name(), func(t *testing.T) { f(t, b) })
	}
}

// --- in-memory provider ---

type fakeBackend struct{ f *calfake.Fake }

func newFakeBackend(*testing.T) syncBackend { return &fakeBackend{f: calfake.New()} }

func (b *fakeBackend) name() string  { return "memory" }
func (b *fakeBackend) label() string { return "Google Calendar" }
func (b *fakeBackend) connectors() map[string]calsync.Connector {
	return map[string]calsync.Connector{calsync.ProviderGoogle: b.f.Connector(), calsync.ProviderMicrosoft: b.f.Connector()}
}
func (b *fakeBackend) account() map[string]any {
	return map[string]any{"provider": "google", "secret": googleKey, "delegated_admin": "admin@firm.example"}
}
func (b *fakeBackend) markers() []string { return []string{googleKeyMarker} }
func (b *fakeBackend) other() (map[string]any, string) {
	return map[string]any{"provider": "microsoft", "tenant_id": "tenant-synthetic", "client_id": "client-synthetic", "secret": msSecretMarker}, msSecretMarker
}
func (b *fakeBackend) firmCalendar() string { return firmCalendar }
func (b *fakeBackend) addUser(string)       {}
func (b *fakeBackend) find(cal, id string) (calsync.Remote, bool) {
	return b.f.Find(cal, id)
}
func (b *fakeBackend) events(cal string) []calsync.Remote { return b.f.Events(cal) }
func (b *fakeBackend) outsideAdd(cal string, r calsync.Remote, by string) string {
	return b.f.OutsideAdd(cal, r, by).ID
}
func (b *fakeBackend) outsideSeries(cal string, first calsync.Remote, every time.Duration, count int, by string) {
	b.f.OutsideSeries(cal, first, every, count, by)
}
func (b *fakeBackend) outsideEdit(cal, id, by string, change func(*calsync.Remote)) {
	if err := b.f.OutsideEdit(cal, id, by, change); err != nil {
		panic(err)
	}
}
func (b *fakeBackend) outsideDelete(cal, id, by string) {
	if err := b.f.OutsideDelete(cal, id, by); err != nil {
		panic(err)
	}
}
func (b *fakeBackend) failNext(op, message string) { b.f.FailNext(op, calfake.Errorf("%s", message)) }
func (b *fakeBackend) refuseRead()                 { b.f.FailNext("list", calfake.Errorf("Access denied")) }
func (b *fakeBackend) calls() []syncCall {
	var out []syncCall
	for _, c := range b.f.Calls() {
		out = append(out, syncCall{Op: c.Op, Calendar: c.Calendar, Title: c.Payload.Title, Description: c.Payload.Description, Location: c.Payload.Location})
	}
	return out
}
func (b *fakeBackend) refuseWrites(cal string, on bool) string {
	const msg = "Forbidden: the calendar is no longer shared"
	if on {
		b.f.Refuse(cal, calfake.Errorf("%s", msg))
	} else {
		b.f.Refuse(cal, nil)
	}
	return msg
}

// changedBy: the in-memory provider reports who made each change.
func (b *fakeBackend) changedBy(by string) string { return by }
func (b *fakeBackend) serve(string)               {}
func (b *fakeBackend) deliver(*testing.T, string, string) []int {
	return nil
}
func (b *fakeBackend) forge(*testing.T, string, string) (*http.Request, *http.Request) {
	return nil, nil
}

// --- Google Calendar client and the Google fake ---

const googleSA = "togavsu-sync@example-law.iam.test"

type googleBackend struct {
	f      *googlefake.Server
	key    []byte
	marker string
	firm   string
	last   googlefake.Notice
}

func newGoogleBackend(t *testing.T) syncBackend {
	f := googlefake.New(time.Now().UTC())
	t.Cleanup(f.Close)
	key, err := f.AddServiceAccount(googleSA)
	if err != nil {
		t.Fatal(err)
	}
	f.AllowDelegation(googleSA)
	var parsed struct {
		PrivateKey string `json:"private_key"`
	}
	if err := json.Unmarshal(key, &parsed); err != nil {
		t.Fatal(err)
	}
	// The middle of the PEM body: text only the key holds.
	body := strings.ReplaceAll(parsed.PrivateKey, "\n", "")
	b := &googleBackend{f: f, key: key, marker: body[len(body)/2 : len(body)/2+48], firm: "c_firm_calendar@group.calendar.google.com"}
	f.AddCalendar(b.firm, "Example Law LLC", "UTC", "admin@firm.example")
	f.Share(b.firm, googleSA, "writer")
	return b
}

func (b *googleBackend) name() string  { return "google" }
func (b *googleBackend) label() string { return "Google Calendar" }
func (b *googleBackend) connectors() map[string]calsync.Connector {
	c := google.Connector(google.Options{HTTP: b.f.Client(), BaseURL: b.f.BaseURL(), TokenURL: b.f.TokenURL(), ReportsURL: b.f.ReportsURL(), Now: b.f.Now})
	return map[string]calsync.Connector{calsync.ProviderGoogle: c}
}
func (b *googleBackend) account() map[string]any {
	return map[string]any{"provider": "google", "secret": string(b.key), "delegated_admin": "admin@firm.example"}
}
func (b *googleBackend) markers() []string { return []string{b.marker} }
func (b *googleBackend) other() (map[string]any, string) {
	return map[string]any{"provider": "microsoft", "tenant_id": "tenant-synthetic", "client_id": "client-synthetic", "secret": msSecretMarker}, msSecretMarker
}
func (b *googleBackend) firmCalendar() string { return b.firm }
func (b *googleBackend) addUser(email string) { b.f.AddUser(email, "UTC") }

func googleRemote(ev googlefake.Event) calsync.Remote {
	r := calsync.Remote{ID: ev.ID, Title: ev.Summary, Description: ev.Description, Location: ev.Location}
	if ev.ExtendedProperties != nil {
		r.TogavsuID = ev.ExtendedProperties.Private[google.TogavsuIDProperty]
	}
	read := func(t *googlefake.EventTime) time.Time {
		if t == nil {
			return time.Time{}
		}
		if t.Date != "" {
			r.AllDay = true
			at, _ := time.Parse(time.DateOnly, t.Date)
			return at
		}
		at, _ := time.Parse(time.RFC3339, t.DateTime)
		return at
	}
	r.Start, r.End = read(ev.Start), read(ev.End)
	return r
}

func (b *googleBackend) find(cal, id string) (calsync.Remote, bool) {
	for _, r := range b.events(cal) {
		if r.TogavsuID == id {
			return r, true
		}
	}
	return calsync.Remote{}, false
}
func (b *googleBackend) events(cal string) []calsync.Remote {
	var out []calsync.Remote
	for _, ev := range b.f.Events(cal) {
		out = append(out, googleRemote(ev))
	}
	return out
}
func googleTime(t time.Time, allDay bool) *googlefake.EventTime {
	if allDay {
		return &googlefake.EventTime{Date: t.UTC().Format(time.DateOnly)}
	}
	return &googlefake.EventTime{DateTime: t.UTC().Format(time.RFC3339)}
}
func (b *googleBackend) outsideAdd(cal string, r calsync.Remote, by string) string {
	ev, err := b.f.PutEvent(cal, googlefake.Event{Summary: r.Title, Location: r.Location, Description: r.Description, Start: googleTime(r.Start, r.AllDay), End: googleTime(r.End, r.AllDay)}, by)
	if err != nil {
		panic(err)
	}
	return ev.ID
}
func (b *googleBackend) outsideSeries(cal string, first calsync.Remote, every time.Duration, count int, by string) {
	rule := "RRULE:FREQ=DAILY;INTERVAL=" + strconv.Itoa(int(every/(24*time.Hour))) + ";COUNT=" + strconv.Itoa(count)
	if _, err := b.f.PutEvent(cal, googlefake.Event{Summary: first.Title, Start: googleTime(first.Start, first.AllDay), End: googleTime(first.End, first.AllDay), Recurrence: []string{rule}}, by); err != nil {
		panic(err)
	}
}
func (b *googleBackend) outsideEdit(cal, id, by string, change func(*calsync.Remote)) {
	if _, err := b.f.EditEvent(cal, id, by, func(ev *googlefake.Event) {
		r := googleRemote(*ev)
		change(&r)
		ev.Summary, ev.Description, ev.Location, ev.Start, ev.End = r.Title, r.Description, r.Location, googleTime(r.Start, r.AllDay), googleTime(r.End, r.AllDay)
	}); err != nil {
		panic(err)
	}
}
func (b *googleBackend) outsideDelete(cal, id, _ string) {
	if err := b.f.RemoveEvent(cal, id); err != nil {
		panic(err)
	}
}
func (b *googleBackend) failNext(op, message string) {
	b.f.Fail("events."+op, http.StatusTooManyRequests, "rateLimitExceeded", message)
}
func (b *googleBackend) refuseRead() {
	b.f.Fail("events.list", http.StatusForbidden, "forbidden", "The caller does not have access to this calendar.")
}
func (b *googleBackend) calls() []syncCall {
	var out []syncCall
	for _, r := range b.f.Requests() {
		op := strings.TrimPrefix(r.Op, "events.")
		switch op {
		case "insert", "patch", "delete", "get", "list":
		default:
			continue
		}
		c := syncCall{Op: op}
		if rest, ok := strings.CutPrefix(r.Path, "/calendar/v3/calendars/"); ok {
			seg, _, _ := strings.Cut(rest, "/")
			c.Calendar, _ = url.PathUnescape(seg)
		}
		var body struct {
			Summary, Description, Location string
		}
		if len(r.Body) > 0 && json.Unmarshal(r.Body, &body) == nil {
			c.Title, c.Description, c.Location = body.Summary, body.Description, body.Location
		}
		out = append(out, c)
	}
	return out
}

// refuseWrites takes the calendar's user down to reader on their own calendar, so Google
// answers every write with 403 requiredAccessLevel, as it does for a calendar that is
// no longer shared for writing.
func (b *googleBackend) refuseWrites(cal string, on bool) string {
	role := "owner"
	if on {
		role = "reader"
	}
	b.f.Share(cal, cal, role)
	return "The service account can't change events on this calendar. Share the calendar with " + googleSA +
		" and choose Make changes to events. Google said: You need to have writer access to this calendar."
}

// changedBy: Google's Events API names no editor (google.Event.ChangedBy), so the
// pull's own history line names no one. Only the Workspace audit log can, after the
// pull (TestCalendarSyncGoogleEditorLookup); this backend's admin can't read it.
func (b *googleBackend) changedBy(string) string { return "" }
func (b *googleBackend) serve(string)            {}

// deliver posts each waiting watch notice to the core, at the path of its address.
func (b *googleBackend) deliver(t *testing.T, base, _ string) []int {
	t.Helper()
	var out []int
	for _, n := range b.f.Notices() {
		u, err := url.Parse(n.Address)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, base+u.Path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = n.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		out = append(out, resp.StatusCode)
		b.last = n
	}
	return out
}

func (b *googleBackend) forge(t *testing.T, base, marker string) (*http.Request, *http.Request) {
	t.Helper()
	u, err := url.Parse(b.last.Address)
	if err != nil {
		t.Fatal(err)
	}
	withMarker, err := http.NewRequest(http.MethodPost, base+u.Path, strings.NewReader(`{"summary":"`+marker+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	withMarker.Header = b.last.Header.Clone()
	wrong, err := http.NewRequest(http.MethodPost, base+u.Path, nil)
	if err != nil {
		t.Fatal(err)
	}
	wrong.Header = b.last.Header.Clone()
	wrong.Header.Set("X-Goog-Channel-Token", "not-the-channel-token")
	return withMarker, wrong
}

// --- Microsoft Graph client and the Graph fake ---

type graphBackend struct {
	f    *msgraphfake.Server
	firm string
	mu   sync.Mutex
	last *http.Request // the last change notice sent, and its body
	body []byte
}

func newGraphBackend(t *testing.T) syncBackend {
	f := msgraphfake.New(t)
	b := &graphBackend{f: f, firm: "firm-calendar@firm.example"}
	f.AddUser(b.firm)
	return b
}

func (b *graphBackend) name() string  { return "microsoft" }
func (b *graphBackend) label() string { return "Outlook" }
func (b *graphBackend) connectors() map[string]calsync.Connector {
	return map[string]calsync.Connector{calsync.ProviderMicrosoft: msgraph.Connector(msgraph.Options{HTTPClient: b.f.Client(), Now: b.f.Now})}
}
func (b *graphBackend) account() map[string]any {
	return map[string]any{"provider": "microsoft", "tenant_id": msgraphfake.TenantID, "client_id": msgraphfake.ClientID, "secret": msgraphfake.ClientSecret}
}
func (b *graphBackend) markers() []string { return []string{msgraphfake.ClientSecret} }
func (b *graphBackend) other() (map[string]any, string) {
	return map[string]any{"provider": "google", "secret": googleKey}, googleKeyMarker
}
func (b *graphBackend) firmCalendar() string { return b.firm }
func (b *graphBackend) addUser(email string) { b.f.AddUser(email) }

func graphRemote(e msgraphfake.Event) calsync.Remote {
	return calsync.Remote{ID: e.ID, Title: e.Subject, Description: e.Body, Location: e.Location, Start: e.Start, End: e.End,
		AllDay: e.IsAllDay, TogavsuID: e.Properties[msgraph.TogavsuIDProperty]}
}

func (b *graphBackend) find(cal, id string) (calsync.Remote, bool) {
	for _, r := range b.events(cal) {
		if r.TogavsuID == id {
			return r, true
		}
	}
	return calsync.Remote{}, false
}
func (b *graphBackend) events(cal string) []calsync.Remote {
	var out []calsync.Remote
	for _, e := range b.f.Events(cal, b.f.DefaultCalendar(cal)) {
		out = append(out, graphRemote(e))
	}
	return out
}
func (b *graphBackend) outsideAdd(cal string, r calsync.Remote, by string) string {
	return b.f.OutsideCreate(cal, b.f.DefaultCalendar(cal), msgraphfake.Event{Subject: r.Title, Location: r.Location, Body: r.Description,
		Start: r.Start, End: r.End, IsAllDay: r.AllDay, Organizer: by})
}
func (b *graphBackend) outsideSeries(cal string, first calsync.Remote, every time.Duration, count int, by string) {
	b.f.OutsideCreate(cal, b.f.DefaultCalendar(cal), msgraphfake.Event{Subject: first.Title, Start: first.Start, End: first.End, IsAllDay: first.AllDay, Organizer: by,
		Recurrence: &msgraphfake.Recurrence{Pattern: "daily", Interval: int(every / (24 * time.Hour)), Count: count}})
}
func (b *graphBackend) outsideEdit(cal, id, _ string, change func(*calsync.Remote)) {
	b.f.OutsideUpdate(cal, b.f.DefaultCalendar(cal), id, func(e *msgraphfake.Event) {
		r := graphRemote(*e)
		change(&r)
		e.Subject, e.Body, e.Location, e.Start, e.End, e.IsAllDay = r.Title, r.Description, r.Location, r.Start, r.End, r.AllDay
	})
}
func (b *graphBackend) outsideDelete(cal, id, _ string) {
	b.f.OutsideDelete(cal, b.f.DefaultCalendar(cal), id)
}
func (b *graphBackend) failNext(op, message string) {
	method := map[string]string{"insert": http.MethodPost, "patch": http.MethodPatch, "delete": http.MethodDelete}[op]
	b.f.Fail(msgraphfake.Fault{Method: method, Host: "graph.microsoft.com", PathContains: "/events", Status: http.StatusTooManyRequests,
		Code: "ApplicationThrottled", Message: message, Times: 1})
}
func (b *graphBackend) refuseRead() {
	b.f.Fail(msgraphfake.Fault{Method: http.MethodGet, Host: "graph.microsoft.com", PathContains: "/events", Status: http.StatusForbidden,
		Code: "ErrorAccessDenied", Message: "Access is denied. Check credentials and try again.", Times: 1})
}
func (b *graphBackend) calls() []syncCall {
	var out []syncCall
	for _, r := range b.f.Requests() {
		if r.Host != "graph.microsoft.com" {
			continue
		}
		path, _ := url.PathUnescape(r.Path)
		rest, ok := strings.CutPrefix(path, "/v1.0/users/")
		if !ok {
			continue
		}
		user, _, _ := strings.Cut(rest, "/")
		var op string
		switch {
		case strings.Contains(path, "/calendarView/delta"):
			op = "list"
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/events"):
			op = "insert"
		case r.Method == http.MethodPatch && strings.Contains(path, "/events/"):
			op = "patch"
		case r.Method == http.MethodDelete && strings.Contains(path, "/events/"):
			op = "delete"
		case r.Method == http.MethodGet && strings.Contains(path, "/events"):
			op = "get"
		default:
			continue
		}
		c := syncCall{Op: op, Calendar: user}
		var body struct {
			Subject  string                   `json:"subject"`
			Body     struct{ Content string } `json:"body"`
			Location struct {
				DisplayName string `json:"displayName"`
			} `json:"location"`
		}
		if r.Body != "" && json.Unmarshal([]byte(r.Body), &body) == nil {
			c.Title, c.Description, c.Location = body.Subject, body.Body.Content, body.Location.DisplayName
		}
		out = append(out, c)
	}
	return out
}

// refuseWrites fails every create, update and delete on the user's events with 403
// ErrorAccessDenied until the faults are cleared.
func (b *graphBackend) refuseWrites(cal string, on bool) string {
	const said = "Access is denied. Check credentials and try again."
	const shown = "Togavsu doesn't have permission to that calendar. In Entra, give the app the Calendars.ReadWrite application permission " +
		"and grant admin consent, and check any application access policy on the mailbox. Microsoft said: " + said
	if !on {
		b.f.ClearFaults()
		return shown
	}
	for _, m := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
		b.f.Fail(msgraphfake.Fault{Method: m, Host: "graph.microsoft.com", PathContains: "/users/" + url.PathEscape(cal) + "/", Status: http.StatusForbidden,
			Code: "ErrorAccessDenied", Message: said})
	}
	return shown
}

// changedBy: Graph's event has no field for who last changed it, so the history line
// names no one.
func (b *graphBackend) changedBy(string) string { return "" }

// serve points the fake's notices, handshakes included, at the core at base.
func (b *graphBackend) serve(base string) {
	target, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	b.f.SetNotifyClient(&http.Client{Transport: rewriteHost{to: target, sent: b.sent}})
}

// sent keeps the last change notice, so forge can copy it.
func (b *graphBackend) sent(r *http.Request, body []byte) {
	if r.URL.Query().Has("validationToken") {
		return
	}
	b.mu.Lock()
	b.last, b.body = r, body
	b.mu.Unlock()
}

func (b *graphBackend) forge(t *testing.T, base, marker string) (*http.Request, *http.Request) {
	t.Helper()
	b.mu.Lock()
	last, body := b.last, b.body
	b.mu.Unlock()
	if last == nil {
		t.Fatal("no notice was sent")
	}
	edit := func(change func(n map[string]any)) *http.Request {
		var msg struct {
			Value []map[string]any `json:"value"`
		}
		if err := json.Unmarshal(body, &msg); err != nil || len(msg.Value) == 0 {
			t.Fatalf("notice body %s: %v", body, err)
		}
		change(msg.Value[0])
		out, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, base+last.URL.Path, strings.NewReader(string(out)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	withMarker := edit(func(n map[string]any) {
		n["resourceData"].(map[string]any)["subject"] = marker
		n["resource"] = n["resource"].(string) + "/" + marker
	})
	wrong := edit(func(n map[string]any) { n["clientState"] = "not-the-client-state" })
	return withMarker, wrong
}

// deliver sends a created notice for the newest event on cal to every subscription.
func (b *graphBackend) deliver(t *testing.T, _ string, cal string) []int {
	t.Helper()
	evs := b.f.Events(cal, b.f.DefaultCalendar(cal))
	if len(evs) == 0 {
		t.Fatal("no event to notify about")
	}
	var out []int
	for _, sub := range b.f.Subscriptions() {
		code, err := b.f.Notify(context.Background(), sub, "created", evs[len(evs)-1].ID)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, code)
	}
	return out
}

// rewriteHost sends a request for the firm's public address to the test server.
type rewriteHost struct {
	to   *url.URL
	sent func(*http.Request, []byte)
}

func (r rewriteHost) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "firm.example" {
		return nil, &url.Error{Op: req.Method, URL: req.URL.String(), Err: errOnlyFirm}
	}
	out := req.Clone(req.Context())
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
		r.sent(req, body)
		out.Body = io.NopCloser(bytes.NewReader(body))
	}
	out.URL.Scheme, out.URL.Host, out.Host = r.to.Scheme, r.to.Host, ""
	return http.DefaultTransport.RoundTrip(out)
}

type onlyFirmErr struct{}

func (onlyFirmErr) Error() string { return "the test client only reaches the firm's own address" }

var errOnlyFirm = onlyFirmErr{}

// Push notices (PRD 6.4) on the real clients: a Google watch notice and a Graph change
// notice start a pull of that calendar, a notice with the wrong token or client state
// is refused, and nothing in a notice's body is stored.
func TestCalendarSyncPushNotices(t *testing.T) {
	for _, mk := range []func(*testing.T) syncBackend{newGoogleBackend, newGraphBackend} {
		b := mk(t)
		t.Run(b.name(), func(t *testing.T) { testCalendarSyncPushNotices(t, b) })
	}
}

func testCalendarSyncPushNotices(t *testing.T, b syncBackend) {
	s := newSyncSuite(t, b)
	s.setting(calsync.SettingPush, true)
	ctx := context.Background()
	if err := s.app.CalSync.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().AddDate(0, 0, 3).Truncate(24 * time.Hour)
	b.outsideAdd(s.firmCal, calsync.Remote{Title: "Bar association lunch", Start: day.Add(17 * time.Hour), End: day.Add(18 * time.Hour)}, "riley@firm.example")
	codes := b.deliver(t, s.srv.URL, s.firmCal)
	if len(codes) == 0 {
		t.Fatal("no push registration sent a notice")
	}
	for _, code := range codes {
		if code != http.StatusAccepted {
			t.Fatalf("notice answers %v", codes)
		}
	}
	s.app.CalSync.WaitPulls()
	if body := s.admin.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external", nil).body; !strings.Contains(body, "Bar association lunch") {
		t.Fatalf("the notice didn't pull the firm calendar: %s", body)
	}
	const marker = "SYNTHETIC-PUSH-BODY-5d1e"
	withMarker, wrong := b.forge(t, s.srv.URL, marker)
	for _, c := range []struct {
		req  *http.Request
		want int
	}{{wrong, http.StatusNotFound}, {withMarker, http.StatusAccepted}} {
		resp, err := http.DefaultClient.Do(c.req)
		if err != nil {
			t.Fatal(err)
		}
		text, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.want || strings.Contains(string(text), marker) {
			t.Fatalf("forged notice: %d %s, want %d", resp.StatusCode, text, c.want)
		}
	}
	s.app.CalSync.WaitPulls()
	if held := s.tablesHolding(marker); len(held) != 0 {
		t.Fatalf("%v keep text from a notice body", held)
	}
	resp, err := http.Post(s.srv.URL+"/calendar-sync/push/"+s.account, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a notice for no link answers %d", resp.StatusCode)
	}
}

// The admin's screens on the real clients (PRD 6.6): the account form picks the
// provider, the firm calendar links, Test runs the client's own connection check and
// says plainly when it fails, and Sync now pulls.
func TestCalendarSyncScreensRealClients(t *testing.T) {
	for _, mk := range []func(*testing.T) syncBackend{newGoogleBackend, newGraphBackend} {
		b := mk(t)
		t.Run(b.name(), func(t *testing.T) { testCalendarSyncScreensRealClients(t, b) })
	}
}

func testCalendarSyncScreensRealClients(t *testing.T, b syncBackend) {
	d := newDocs(t, func(c *Config) {
		c.NoBackground = true
		c.CalendarProviders = b.connectors()
	})
	fields := map[string]string{}
	button := "Save Google account"
	for k, v := range b.account() {
		if k == "provider" {
			if v == calsync.ProviderMicrosoft {
				button = "Save Microsoft 365 account"
			}
			continue
		}
		fields[k] = v.(string)
	}
	page := d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	if done := submit(t, d.admin, form(t, page, "/calendar/connected/accounts", button), fields, http.StatusOK); !strings.Contains(done.body, b.label()+" is connected") {
		t.Fatalf("account result %s", done.body)
	}
	page = d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	if linked := submit(t, d.admin, form(t, page, "/calendar/connected/links", "Link firm calendar"), map[string]string{"calendar_id": b.firmCalendar()}, http.StatusOK); !strings.Contains(linked.body, "The firm calendar is linked") {
		t.Fatalf("firm link result %s", linked.body)
	}
	page = d.admin.must(http.StatusOK, "GET", "/calendar/connected", nil).body
	var firmID string
	for _, f := range pageForms(t, page) {
		if strings.HasSuffix(f.Action, "/test") {
			firmID = strings.TrimSuffix(strings.TrimPrefix(f.Action, "/calendar/connected/links/"), "/test")
		}
	}
	test := form(t, page, "/calendar/connected/links/"+firmID+"/test", "Test")
	before := len(b.calls())
	tested := submit(t, d.admin, test, nil, http.StatusOK)
	if !strings.Contains(tested.body, "The test worked") || !strings.Contains(tested.body, b.label()+": ") || !strings.Contains(tested.body, "test event") {
		t.Fatalf("test result %s", tested.body)
	}
	var ops []string
	for _, c := range b.calls()[before:] {
		ops = append(ops, c.Op)
	}
	if !strings.Contains(strings.Join(ops, " "), "insert") || !strings.Contains(strings.Join(ops, " "), "delete") {
		t.Fatalf("Test didn't write and delete a test event on the outside calendar: %v", ops)
	}
	if len(b.events(b.firmCalendar())) != 0 {
		t.Fatalf("the test event stayed: %+v", b.events(b.firmCalendar()))
	}
	b.refuseRead()
	failed := html.UnescapeString(submit(t, d.admin, test, nil, http.StatusOK).body)
	if !strings.Contains(failed, "The test didn't work") || !strings.Contains(failed, "couldn't read this calendar") {
		t.Fatalf("failed test result %s", failed)
	}
	// All-day events keep their dates in a firm zone behind UTC, both ways.
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour)
	b.outsideAdd(b.firmCalendar(), calsync.Remote{Title: "Office closed", Start: day, End: day.AddDate(0, 0, 1), AllDay: true}, "riley@firm.example")
	next := day.AddDate(0, 0, 1)
	local := time.Date(next.Year(), next.Month(), next.Day(), 0, 0, 0, 0, chicago)
	retreat := str(t, d.admin.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Firm retreat", "kind": "other", "all_day": true,
		"starts_at": local.UTC().Format(time.RFC3339), "ends_at": local.AddDate(0, 0, 1).UTC().Format(time.RFC3339)}).json, "id")
	if r, ok := b.find(b.firmCalendar(), retreat); !ok || !r.AllDay || r.Start.Format(time.DateOnly) != next.Format(time.DateOnly) {
		t.Fatalf("the all-day event went out as %+v, want %s", r, next.Format(time.DateOnly))
	}
	if synced := submit(t, d.admin, form(t, page, "/calendar/connected/links/"+firmID+"/sync", "Sync now"), nil, http.StatusOK); !strings.Contains(synced.body, "The calendar is up to date") {
		t.Fatalf("sync result %s", synced.body)
	}
	got := d.admin.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external", nil).json["data"].([]any)
	if len(got) != 1 {
		t.Fatalf("outside events after Sync now: %v", got)
	}
	ev := got[0].(map[string]any)
	starts := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, chicago).UTC().Format(time.RFC3339)
	if ev["title"] != "Office closed" || ev["all_day"] != true || ev["starts_at"] != starts {
		t.Fatalf("the all-day outside event came in as %v, want it to start %s", ev, starts)
	}
	if back := d.admin.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+retreat, nil).json; back["starts_at"] != local.UTC().Format(time.RFC3339) || back["all_day"] != true {
		t.Fatalf("the firm retreat moved on the pull: %v", back)
	}
}

// googleWorkspace is the Google backend with its account's audit log set one way.
type googleWorkspace struct {
	*googleBackend
	noAdmin bool
}

func (b googleWorkspace) account() map[string]any {
	a := b.googleBackend.account()
	if b.noAdmin {
		delete(a, "delegated_admin")
	}
	return a
}

// CAL-05 (PRD 6.5) on the Google client: Google's Events API names no one, so once a
// pull has written a change made in Google, Togavsu reads the Google Workspace audit
// log in the background and adds a history line with the email, or with the reason
// none is shown. The lookup never holds up or fails the pull: the pull's results and
// the event are the same whatever the audit log answers.
func TestCalendarSyncGoogleEditorLookup(t *testing.T) {
	const admin, riley = "admin@firm.example", "riley@firm.example"
	cases := []struct {
		name  string
		setup func(f *googlefake.Server)
		// noAdmin connects with no admin email for domain-wide delegation.
		noAdmin bool
		// line is the history line that names who made the change, or says why not.
		line string
		// asks is whether Togavsu reads the audit log.
		asks bool
	}{
		{name: "email found", setup: func(f *googlefake.Server) {
			f.AllowAuditScope(googleSA)
			f.MakeAdmin(admin)
		}, line: "Changed in Google Calendar by " + riley, asks: true},
		{name: "no Workspace", noAdmin: true, line: "Changed in Google Calendar (no email is shown because " + google.WhyNoWorkspace + ")"},
		{name: "scope not granted", setup: func(f *googlefake.Server) {
			f.MakeAdmin(admin)
		}, line: "Changed in Google Calendar (no email is shown because " + google.WhyNoScope + ")"},
		{name: "audit log error", setup: func(f *googlefake.Server) {
			f.AllowAuditScope(googleSA)
			f.MakeAdmin(admin)
			f.Fail("activities.list", http.StatusInternalServerError, "backendError", "Backend Error")
		}, line: "Changed in Google Calendar (no email is shown because " + google.WhyLookupFailed + ")", asks: true},
	}
	var results []map[string]any
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newGoogleBackend(t).(*googleBackend)
			g.f.AddUser(admin, "UTC")
			if c.setup != nil {
				c.setup(g.f)
			}
			s := newSyncSuite(t, googleWorkspace{googleBackend: g, noAdmin: c.noAdmin})
			matter, _ := s.matter("Sample v. Placeholder", "avery@example.test", nil)
			hearing := s.event(s.staff, map[string]any{"title": "Status conference", "kind": "court_date", "matter_id": matter,
				"starts_at": s.at(8, 9), "ends_at": s.at(8, 10)})
			s.sync(s.admin, s.firm)
			moved := time.Now().UTC().AddDate(0, 0, 9).Truncate(time.Hour)
			g.outsideEdit(s.firmCal, s.remote(s.firmCal, hearing).ID, riley, func(x *calsync.Remote) {
				x.Start, x.End = moved, moved.Add(time.Hour)
			})
			res := s.sync(s.admin, s.firm)
			results = append(results, res)
			if got := s.staff.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+hearing, nil).json; got["starts_at"] != moved.Format(time.RFC3339) {
				t.Fatalf("CAL-05 event %v", got)
			}
			s.app.CalSync.WaitPulls()
			lines := s.summaries(hearing)
			pulled := "Changed in Google Calendar"
			if c.noAdmin {
				// With no Workspace the pull's own line says why at once.
				pulled = c.line
			}
			if !has(lines, pulled) || !has(lines, c.line) {
				t.Fatalf("CAL-05 history %q, want %q and %q", lines, pulled, c.line)
			}
			if c.line != pulled && lines[len(lines)-1] != c.line {
				t.Fatalf("CAL-05 the lookup's line comes after the change: %q", lines)
			}
			if asked := g.f.Count("activities.list") > 0; asked != c.asks {
				t.Fatalf("read the audit log %v, want %v", asked, c.asks)
			}
			if c.noAdmin {
				for _, claim := range g.f.Claims() {
					if claim["scope"] == google.ReportsScope {
						t.Fatalf("asked for the audit log scope with no admin email: %v", claim)
					}
				}
			}
		})
	}
	if len(results) != len(cases) || results[0]["changed"] != float64(1) {
		t.Fatalf("CAL-05 pulls %v", results)
	}
	for i := range results {
		if fmt.Sprint(results[i]) != fmt.Sprint(results[0]) {
			t.Fatalf("CAL-05 the pull's results depend on the audit log: %v and %v", results[0], results[i])
		}
	}
}

// An event made in Google that Togavsu brought in follows a move to past the window's
// end on the next pull, rather than staying at its old time until the next day's full
// read (PRD 6.5 Events made outside).
func TestCalendarSyncGoogleOutsideEventMovedPastWindow(t *testing.T) {
	b := newGoogleBackend(t)
	s := newSyncSuite(t, b)
	s.setting(calsync.SettingWindowAhead, 30)
	day := time.Now().UTC().AddDate(0, 0, 9).Truncate(24 * time.Hour)
	id := b.outsideAdd(s.firmCal, calsync.Remote{Title: "Bar association lunch", Start: day.Add(17 * time.Hour), End: day.Add(18 * time.Hour)}, "riley@firm.example")
	s.sync(s.admin, s.firm)
	window := "&from_time=" + day.Format(time.RFC3339) + "&to_time=" + day.AddDate(0, 0, 1).Format(time.RFC3339)
	rows := s.admin.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external"+window, nil).json["data"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["title"] != "Bar association lunch" {
		t.Fatalf("brought in %v", rows)
	}
	event := str(t, rows[0].(map[string]any), "id")
	moved := day.AddDate(0, 0, 51).Add(17 * time.Hour)
	b.outsideEdit(s.firmCal, id, "riley@firm.example", func(r *calsync.Remote) {
		r.Start, r.End = moved, moved.Add(time.Hour)
	})
	res := s.sync(s.admin, s.firm)
	got := s.admin.must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil).json
	if got["starts_at"] != moved.Format(time.RFC3339) {
		t.Fatalf("after the move past the window: %v (pull %v)", got["starts_at"], res)
	}
}

// stallingGoogle is the Google backend with a client whose event reads, once stall is
// on, wait until the call's context ends, like a Google that stopped answering.
type stallingGoogle struct {
	*googleBackend
	stall   atomic.Bool
	waiting chan struct{}
}

func (b *stallingGoogle) connectors() map[string]calsync.Connector {
	hc := b.f.Client()
	next := hc.Transport
	hc.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if b.stall.Load() && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events") {
			b.waiting <- struct{}{}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return next.RoundTrip(r)
	})
	c := google.Connector(google.Options{HTTP: hc, BaseURL: b.f.BaseURL(), TokenURL: b.f.TokenURL(), ReportsURL: b.f.ReportsURL(), Now: b.f.Now})
	return map[string]calsync.Connector{calsync.ProviderGoogle: c}
}

// Closing the core while a pull a push notice started waits on Google: Close cancels
// the pull's call and returns, and the stop leaves no failure on the link.
func TestCalendarSyncCloseStopsAPushPull(t *testing.T) {
	b := &stallingGoogle{googleBackend: newGoogleBackend(t).(*googleBackend), waiting: make(chan struct{}, 1)}
	s := newSyncSuite(t, b)
	s.setting(calsync.SettingPush, true)
	if err := s.app.CalSync.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().AddDate(0, 0, 3).Truncate(24 * time.Hour)
	b.outsideAdd(s.firmCal, calsync.Remote{Title: "Bar association lunch", Start: day.Add(17 * time.Hour), End: day.Add(18 * time.Hour)}, "riley@firm.example")
	b.stall.Store(true)
	codes := b.deliver(t, s.srv.URL, s.firmCal)
	if len(codes) == 0 {
		t.Fatal("no push registration sent a notice")
	}
	for _, code := range codes {
		if code != http.StatusAccepted {
			t.Fatalf("notice answers %v", codes)
		}
	}
	<-b.waiting
	if err := s.app.Close(); err != nil {
		t.Fatal(err)
	}
	b.stall.Store(false)
	app, err := Open(context.Background(), s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.app = app
	h := app.Handler()
	s.handler.Store(&h)
	found := false
	for _, l := range s.admin.must(http.StatusOK, "GET", "/api/v1/calendar/links", nil).json["data"].([]any) {
		if link := l.(map[string]any); link["id"] == s.firm {
			found = true
			if link["last_error"] != "" {
				t.Fatalf("the stop left a failure on the link: %v", link["last_error"])
			}
		}
	}
	if !found {
		t.Fatal("the firm calendar's link is gone")
	}
	// The next pull reads what the stopped one didn't.
	s.sync(s.admin, s.firm)
	if body := s.admin.must(http.StatusOK, "GET", "/api/v1/calendar-events?origin=external", nil).body; !strings.Contains(body, "Bar association lunch") {
		t.Fatalf("the next pull missed the change: %s", body)
	}
}
