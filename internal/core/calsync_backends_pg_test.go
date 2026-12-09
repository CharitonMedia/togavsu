package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
	calls() []syncCall
	// changedBy is whom a history line names for an outside change made by by.
	changedBy(cal, by string) string
	// serve sends the provider's push notices to the core at base.
	serve(base string)
	// deliver sends the push notices waiting for cal and returns each answer's status.
	deliver(t *testing.T, base, cal string) []int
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
func (b *fakeBackend) calls() []syncCall {
	var out []syncCall
	for _, c := range b.f.Calls() {
		out = append(out, syncCall{Op: c.Op, Calendar: c.Calendar, Title: c.Payload.Title, Description: c.Payload.Description, Location: c.Payload.Location})
	}
	return out
}
func (b *fakeBackend) changedBy(_, by string) string { return by }
func (b *fakeBackend) serve(string)                  {}
func (b *fakeBackend) deliver(*testing.T, string, string) []int {
	return nil
}

// --- Google Calendar client and the Google fake ---

const googleSA = "togavsu-sync@example-law.iam.test"

type googleBackend struct {
	f      *googlefake.Server
	key    []byte
	marker string
	firm   string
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
	c := google.Connector(google.Options{HTTP: b.f.Client(), BaseURL: b.f.BaseURL(), TokenURL: b.f.TokenURL(), Now: b.f.Now})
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
	if ev.Start != nil && ev.Start.DateTime != "" {
		r.Start, _ = time.Parse(time.RFC3339, ev.Start.DateTime)
	}
	if ev.End != nil && ev.End.DateTime != "" {
		r.End, _ = time.Parse(time.RFC3339, ev.End.DateTime)
	}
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
func googleTime(t time.Time) *googlefake.EventTime {
	return &googlefake.EventTime{DateTime: t.UTC().Format(time.RFC3339)}
}
func (b *googleBackend) outsideAdd(cal string, r calsync.Remote, by string) string {
	ev, err := b.f.PutEvent(cal, googlefake.Event{Summary: r.Title, Location: r.Location, Description: r.Description, Start: googleTime(r.Start), End: googleTime(r.End)}, by)
	if err != nil {
		panic(err)
	}
	return ev.ID
}
func (b *googleBackend) outsideSeries(cal string, first calsync.Remote, every time.Duration, count int, by string) {
	rule := "RRULE:FREQ=DAILY;INTERVAL=" + strconv.Itoa(int(every/(24*time.Hour))) + ";COUNT=" + strconv.Itoa(count)
	if _, err := b.f.PutEvent(cal, googlefake.Event{Summary: first.Title, Start: googleTime(first.Start), End: googleTime(first.End), Recurrence: []string{rule}}, by); err != nil {
		panic(err)
	}
}
func (b *googleBackend) outsideEdit(cal, id, by string, change func(*calsync.Remote)) {
	if _, err := b.f.EditEvent(cal, id, by, func(ev *googlefake.Event) {
		r := googleRemote(*ev)
		change(&r)
		ev.Summary, ev.Description, ev.Location, ev.Start, ev.End = r.Title, r.Description, r.Location, googleTime(r.Start), googleTime(r.End)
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
func (b *googleBackend) changedBy(_, by string) string { return by }
func (b *googleBackend) serve(string)                  {}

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
	}
	return out
}

// --- Microsoft Graph client and the Graph fake ---

type graphBackend struct {
	f    *msgraphfake.Server
	firm string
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
		TogavsuID: e.Properties[msgraph.TogavsuIDProperty]}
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
		Start: r.Start, End: r.End, Organizer: by})
}
func (b *graphBackend) outsideSeries(cal string, first calsync.Remote, every time.Duration, count int, by string) {
	b.f.OutsideCreate(cal, b.f.DefaultCalendar(cal), msgraphfake.Event{Subject: first.Title, Start: first.Start, End: first.End, Organizer: by,
		Recurrence: &msgraphfake.Recurrence{Pattern: "daily", Interval: int(every / (24 * time.Hour)), Count: count}})
}
func (b *graphBackend) outsideEdit(cal, id, _ string, change func(*calsync.Remote)) {
	b.f.OutsideUpdate(cal, b.f.DefaultCalendar(cal), id, func(e *msgraphfake.Event) {
		r := graphRemote(*e)
		change(&r)
		e.Subject, e.Body, e.Location, e.Start, e.End = r.Title, r.Description, r.Location, r.Start, r.End
	})
}
func (b *graphBackend) outsideDelete(cal, id, _ string) { b.f.OutsideDelete(cal, b.f.DefaultCalendar(cal), id) }
func (b *graphBackend) failNext(op, message string) {
	method := map[string]string{"insert": http.MethodPost, "patch": http.MethodPatch, "delete": http.MethodDelete}[op]
	b.f.Fail(msgraphfake.Fault{Method: method, Host: "graph.microsoft.com", PathContains: "/events", Status: http.StatusTooManyRequests,
		Code: "ApplicationThrottled", Message: message, Times: 1})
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
			Subject  string `json:"subject"`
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

// changedBy: Graph names no last editor, so the history line names the organizer,
// which for an event Togavsu wrote is the calendar's own mailbox.
func (b *graphBackend) changedBy(cal, _ string) string { return cal }

// serve points the fake's notices, handshakes included, at the core at base.
func (b *graphBackend) serve(base string) {
	target, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	b.f.SetNotifyClient(&http.Client{Transport: rewriteHost{to: target}})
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
type rewriteHost struct{ to *url.URL }

func (r rewriteHost) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "firm.example" {
		return nil, &url.Error{Op: req.Method, URL: req.URL.String(), Err: errOnlyFirm}
	}
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host, out.Host = r.to.Scheme, r.to.Host, ""
	return http.DefaultTransport.RoundTrip(out)
}

type onlyFirmErr struct{}

func (onlyFirmErr) Error() string { return "the test client only reaches the firm's own address" }

var errOnlyFirm = onlyFirmErr{}

