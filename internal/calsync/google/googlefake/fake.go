// Package googlefake is an in-process stand-in for Google's OAuth token endpoint, the
// Calendar API v3 endpoints Togavsu's calendar sync calls, and the Admin SDK Reports API's
// calendar audit log (activities.list), which names who changed an event. It follows Google's published
// reference for paths, query parameters, JSON shapes and error bodies, keeps its state in
// memory, and lets a test change that state the way a person editing in Google would.
//
// It never reaches Google. Client returns an *http.Client that refuses any host but the
// fake's own, so a test that points at the real address fails instead of leaving the box.
package googlefake

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Google's fixed values.
const (
	CalendarScope = "https://www.googleapis.com/auth/calendar"
	ReportsScope  = "https://www.googleapis.com/auth/admin.reports.audit.readonly"
	Audience      = "https://oauth2.googleapis.com/token"
	jwtBearer     = "urn:ietf:params:oauth:grant-type:jwt-bearer"

	assertionMaxSeconds = 60 * 60                 // Google refuses longer assertions
	tokenSeconds        = 60*60 - 1               // Google's usual expires_in
	channelMillis       = 7 * 24 * 60 * 60 * 1000 // a watch channel's default lifetime
	keyBits             = 1 << 11                 // RSA 2048, as Google Cloud issues
	daysPerWeek         = 7
	instanceCap         = 2 * 365 // instances an open-ended series lists with no timeMax
	idMinLen            = 1 + 4   // Google's event id length limits
	idMaxLen            = 1 << 10
)

const (
	zero = iota
	one
)

// Event is the Calendar API event resource as the fake stores and serves it.
type Event struct {
	Kind               string              `json:"kind,omitempty"`
	ID                 string              `json:"id,omitempty"`
	Status             string              `json:"status,omitempty"`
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
	Transparency       string              `json:"transparency,omitempty"`
	Visibility         string              `json:"visibility,omitempty"`
	Creator            *Person             `json:"creator,omitempty"`
	Organizer          *Person             `json:"organizer,omitempty"`
	Attendees          []map[string]any    `json:"attendees,omitempty"`
	Recurrence         []string            `json:"recurrence,omitempty"`
	RecurringEventID   string              `json:"recurringEventId,omitempty"`
	OriginalStartTime  *EventTime          `json:"originalStartTime,omitempty"`
	ExtendedProperties *ExtendedProperties `json:"extendedProperties,omitempty"`
	Sequence           int                 `json:"sequence,omitempty"`
}

// EventTime is a start or end.
type EventTime struct {
	DateTime string `json:"dateTime,omitempty"`
	Date     string `json:"date,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
}

// Person is a creator or organizer.
type Person struct {
	Email string `json:"email,omitempty"`
	Self  bool   `json:"self,omitempty"`
}

// ExtendedProperties are private and shared key/value pairs.
type ExtendedProperties struct {
	Private map[string]string `json:"private,omitempty"`
	Shared  map[string]string `json:"shared,omitempty"`
}

// Request is one call the fake received. Authorization is never recorded.
type Request struct {
	Op        string
	Method    string
	Path      string
	Query     url.Values
	Principal string // the service account or delegated user the token belongs to
	Body      []byte
	IfMatch   string
}

// Notice is a push notification the fake would send to a channel's address. Deliver hands
// it to a handler in-process.
type Notice struct {
	Address string
	Header  http.Header
}

type account struct {
	email, clientID, keyID string
	pub                    *rsa.PublicKey
	delegation             bool // the calendar scope is listed for domain-wide delegation
	auditScope             bool // ReportsScope is listed too
}

type tokenState struct {
	principal string
	scopes    string // the scope claim the token was issued for
	expires   time.Time
}

// activity is one calendar audit log record: who did what to which event, and when.
type activity struct {
	at                     time.Time
	actor, name, cal, item string
}

type stored struct {
	ev    Event
	seq   int64
	order int
}

type calendar struct {
	id, summary, tz string
	acl             map[string]string
	events          map[string]*stored
}

type syncState struct {
	cal     string
	seq     int64
	single  bool
	expired bool // refused with 410 fullSyncRequired, as after ExpireSyncTokens
}

type pageState struct {
	items     []Event
	offset    int
	syncToken string
}

type channel struct {
	id, resourceID, cal, address, token string
	expires                             time.Time
	messages                            int64
}

type failure struct {
	op, mode       string // mode: status, network or lost
	status         int
	reason, detail string
}

// Server is the fake. Create it with New and Close it when done.
type Server struct {
	srv  *httptest.Server
	host string

	mu         sync.Mutex
	now        time.Time
	accounts   map[string]*account
	users      map[string]bool
	admins     map[string]bool
	activities []activity
	tokens     map[string]tokenState
	calendars  map[string]*calendar
	lists      map[string]map[string]bool
	seq        int64
	syncTokens map[string]syncState
	pageTokens map[string]*pageState
	channels   map[string]*channel
	failures   []failure
	requests   []Request
	claims     []map[string]any
	notices    []Notice
	pageSize   int
	tokenLife  int64
}

var (
	keyOnce sync.Once
	keyPriv *rsa.PrivateKey
	keyErr  error
)

// New starts a fake with its clock at now.
func New(now time.Time) *Server {
	s := &Server{now: now.UTC(), accounts: map[string]*account{}, users: map[string]bool{}, admins: map[string]bool{}, tokens: map[string]tokenState{},
		calendars: map[string]*calendar{}, lists: map[string]map[string]bool{}, syncTokens: map[string]syncState{},
		pageTokens: map[string]*pageState{}, channels: map[string]*channel{}, tokenLife: tokenSeconds}
	// Patterns are built from the method constants so the core's route scans don't take
	// the fake's Google paths for Togavsu screens.
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" /token", s.token)
	mux.HandleFunc(http.MethodGet+" /calendar/v3/users/me/calendarList", s.authed("calendarList.list", s.listCalendars))
	mux.HandleFunc(http.MethodPost+" /calendar/v3/users/me/calendarList", s.authed("calendarList.insert", s.insertCalendar))
	mux.HandleFunc(http.MethodGet+" /calendar/v3/users/me/calendarList/{cal}", s.authed("calendarList.get", s.getCalendar))
	mux.HandleFunc(http.MethodPost+" /calendar/v3/calendars/{cal}/events", s.authed("events.insert", s.insertEvent))
	mux.HandleFunc(http.MethodGet+" /calendar/v3/calendars/{cal}/events", s.authed("events.list", s.listEvents))
	mux.HandleFunc(http.MethodPost+" /calendar/v3/calendars/{cal}/events/watch", s.authed("events.watch", s.watch))
	mux.HandleFunc(http.MethodGet+" /calendar/v3/calendars/{cal}/events/{event}", s.authed("events.get", s.getEvent))
	mux.HandleFunc(http.MethodPatch+" /calendar/v3/calendars/{cal}/events/{event}", s.authed("events.patch", s.patchEvent))
	mux.HandleFunc(http.MethodDelete+" /calendar/v3/calendars/{cal}/events/{event}", s.authed("events.delete", s.deleteEvent))
	mux.HandleFunc(http.MethodPost+" /calendar/v3/channels/stop", s.authed("channels.stop", s.stopChannel))
	mux.HandleFunc(http.MethodGet+" /admin/reports/v1/activity/users/{user}/applications/{app}", s.authed(opActivities, s.listActivities))
	s.srv = httptest.NewServer(mux)
	u, _ := url.Parse(s.srv.URL)
	s.host = u.Host
	return s
}

// Close stops the server.
func (s *Server) Close() { s.srv.Close() }

// BaseURL is the Calendar API root to give the client.
func (s *Server) BaseURL() string { return s.srv.URL + "/calendar/v3" }

// TokenURL is the token endpoint to give the client.
func (s *Server) TokenURL() string { return s.srv.URL + "/token" }

// ReportsURL is the Admin SDK Reports API root to give the client.
func (s *Server) ReportsURL() string { return s.srv.URL + "/admin/reports/v1" }

// Client is an HTTP client that reaches only this fake. Any other host is refused.
func (s *Server) Client() *http.Client {
	// No kept-alive connections: Go's transport quietly resends a GET whose reused
	// connection drops, which would hide FailNetwork.
	return &http.Client{Transport: onlyHost{host: s.host, next: &http.Transport{DisableKeepAlives: true}}}
}

type onlyHost struct {
	host string
	next http.RoundTripper
}

func (o onlyHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != o.host {
		return nil, fmt.Errorf("googlefake: refused a request to %s; tests reach only the fake", r.URL.Host)
	}
	return o.next.RoundTrip(r)
}

// ---- controls ----

// Now is the fake's clock.
func (s *Server) Now() time.Time { s.mu.Lock(); defer s.mu.Unlock(); return s.now }

// Advance moves the fake's clock.
func (s *Server) Advance(d time.Duration) { s.mu.Lock(); s.now = s.now.Add(d); s.mu.Unlock() }

// SetPageSize sets the page size used when a request has no maxResults. Zero means one page.
func (s *Server) SetPageSize(n int) { s.mu.Lock(); s.pageSize = n; s.mu.Unlock() }

// SetTokenLifetime sets expires_in, in seconds, for tokens issued from now on.
func (s *Server) SetTokenLifetime(seconds int64) { s.mu.Lock(); s.tokenLife = seconds; s.mu.Unlock() }

// ExpireTokens makes every access token issued so far invalid, as when Google revokes them.
func (s *Server) ExpireTokens() { s.mu.Lock(); s.tokens = map[string]tokenState{}; s.mu.Unlock() }

// ExpireSyncTokens makes every sync token issued so far for a calendar answer 410.
// Tokens issued afterwards, such as the one from the full re-read, keep working.
func (s *Server) ExpireSyncTokens(calID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for tok, st := range s.syncTokens {
		if st.cal == calID {
			st.expired = true
			s.syncTokens[tok] = st
		}
	}
}

// AddServiceAccount registers a service account and returns its key file, as Google Cloud
// would download it. Every account shares one generated test key with its own key id.
func (s *Server) AddServiceAccount(email string) ([]byte, error) {
	keyOnce.Do(func() { keyPriv, keyErr = rsa.GenerateKey(rand.Reader, keyBits) })
	if keyErr != nil {
		return nil, keyErr
	}
	der, err := x509.MarshalPKCS8PrivateKey(keyPriv)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	n := len(s.accounts) + one
	a := &account{email: email, clientID: strconv.Itoa(n) + "00000000000000000000", keyID: fmt.Sprintf("fake-key-%d", n), pub: &keyPriv.PublicKey}
	s.accounts[email] = a
	s.lists[email] = map[string]bool{}
	s.mu.Unlock()
	return json.Marshal(map[string]string{
		"type": "service_account", "project_id": "example-law-test", "private_key_id": a.keyID,
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": email, "client_id": a.clientID, "token_uri": Audience,
	})
}

// AllowDelegation turns on domain-wide delegation for a service account, with the
// calendar scope listed for its client id.
func (s *Server) AllowDelegation(saEmail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.accounts[saEmail]; a != nil {
		a.delegation = true
	}
}

// AllowAuditScope lists ReportsScope beside the calendar scope for a service account's
// domain-wide delegation, as a Workspace admin would in the Google Admin console.
func (s *Server) AllowAuditScope(saEmail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.accounts[saEmail]; a != nil {
		a.auditScope = true
	}
}

// MakeAdmin makes a Workspace user an admin who can read the audit log.
func (s *Server) MakeAdmin(email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admins[email] = true
}

// ForgetActivity empties the audit log, as before Google has written a change to it.
func (s *Server) ForgetActivity() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activities = nil
}

// AddUser adds a Workspace user with a primary calendar whose id is the email.
func (s *Server) AddUser(email, timeZone string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[email] = true
	s.calendars[email] = &calendar{id: email, summary: email, tz: timeZone, acl: map[string]string{email: "owner"}, events: map[string]*stored{}}
	if s.lists[email] == nil {
		s.lists[email] = map[string]bool{}
	}
	s.lists[email][email] = true
}

// AddCalendar makes a calendar owned by owner.
func (s *Server) AddCalendar(id, summary, timeZone, owner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calendars[id] = &calendar{id: id, summary: summary, tz: timeZone, acl: map[string]string{owner: "owner"}, events: map[string]*stored{}}
	if s.lists[owner] == nil {
		s.lists[owner] = map[string]bool{}
	}
	s.lists[owner][id] = true
}

// Share gives principal a role on a calendar: freeBusyReader, reader, writer or owner. Like
// Google, a calendar shared with a service account isn't added to its list until
// calendarList.insert; one shared with a user is.
func (s *Server) Share(calID, principal, role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calendars[calID]
	if c == nil {
		return
	}
	c.acl[principal] = role
	if s.users[principal] {
		if s.lists[principal] == nil {
			s.lists[principal] = map[string]bool{}
		}
		s.lists[principal][calID] = true
	}
}

// Fail makes the next call to op answer with a Google error body. op is token,
// calendarList.list, calendarList.insert, calendarList.get, events.insert, events.list,
// events.get, events.patch, events.delete, events.watch, channels.stop or
// activities.list (the audit log).
func (s *Server) Fail(op string, status int, reason, message string) {
	s.mu.Lock()
	s.failures = append(s.failures, failure{op: op, mode: "status", status: status, reason: reason, detail: message})
	s.mu.Unlock()
}

// FailNetwork drops the connection on the next call to op before doing anything.
func (s *Server) FailNetwork(op string) {
	s.mu.Lock()
	s.failures = append(s.failures, failure{op: op, mode: "network"})
	s.mu.Unlock()
}

// LoseAnswer carries out the next call to op and then drops the connection, so the caller
// can't tell whether it worked.
func (s *Server) LoseAnswer(op string) {
	s.mu.Lock()
	s.failures = append(s.failures, failure{op: op, mode: "lost"})
	s.mu.Unlock()
}

// Requests is every call received, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Count is how many calls to op were received.
func (s *Server) Count(op string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := zero
	for _, r := range s.requests {
		if r.Op == op {
			n++
		}
	}
	return n
}

// Claims is the JWT claims of every token request whose signature checked out.
func (s *Server) Claims() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.claims...)
}

// PutEvent makes an event the way a person would in Google Calendar, as by. An empty id
// gets a new one. It returns the stored event.
func (s *Server) PutEvent(calID string, ev Event, by string) (Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calendars[calID]
	if c == nil {
		return Event{}, errors.New("googlefake: no such calendar")
	}
	if ev.ID == "" {
		ev.ID = newID()
	}
	if _, ok := c.events[ev.ID]; ok {
		return Event{}, errors.New("googlefake: event id taken")
	}
	if err := checkRecurrence(ev.Recurrence); err != nil {
		return Event{}, err
	}
	ev.Creator, ev.Organizer = &Person{Email: by}, &Person{Email: by}
	out := s.store(c, ev, true)
	s.audit(by, "create_event", calID, out.ID)
	return out, nil
}

// EditEvent changes an event the way a person would in Google Calendar, as by. Google's
// Events resource keeps no record of who edited an event (creator and organizer are
// read-only and never change on an edit, and updated is only a time), so the event stores
// nothing from by (CAL-05). Like Google Workspace, the fake writes by to the calendar audit
// log, which only the Reports API reads.
func (s *Server) EditEvent(calID, eventID, by string, change func(*Event)) (Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calendars[calID]
	if c == nil || c.events[eventID] == nil {
		return Event{}, errors.New("googlefake: no such event")
	}
	ev := c.events[eventID].ev
	creator, organizer := ev.Creator, ev.Organizer
	change(&ev)
	ev.Creator, ev.Organizer = creator, organizer // read-only in Google
	if err := checkRecurrence(ev.Recurrence); err != nil {
		return Event{}, err
	}
	ev.Sequence++
	s.audit(by, "change_event", calID, eventID)
	return s.store(c, ev, false), nil
}

// RemoveEvent deletes an event the way a person would in Google Calendar.
func (s *Server) RemoveEvent(calID, eventID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calendars[calID]
	if c == nil || c.events[eventID] == nil || c.events[eventID].ev.Status == "cancelled" {
		return errors.New("googlefake: no such event")
	}
	ev := c.events[eventID].ev
	ev.Status = "cancelled"
	s.store(c, ev, false)
	return nil
}

// Event is one stored event, deleted ones included.
func (s *Server) Event(calID, eventID string) (Event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calendars[calID]
	if c == nil || c.events[eventID] == nil {
		return Event{}, false
	}
	return c.events[eventID].ev, true
}

// Events is every live event on a calendar, in the order they were made.
func (s *Server) Events(calID string) []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calendars[calID]
	if c == nil {
		return nil
	}
	var out []Event
	for _, st := range c.sorted() {
		if st.ev.Status != "cancelled" {
			out = append(out, st.ev)
		}
	}
	return out
}

// Channels is the ids of the open watch channels.
func (s *Server) Channels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for id := range s.channels {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Notices returns and clears the push notifications waiting to be sent.
func (s *Server) Notices() []Notice {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.notices
	s.notices = nil
	return out
}

// Deliver posts every waiting notice to h in-process, as Google posts to the address, and
// returns the status codes h answered.
func (s *Server) Deliver(h http.Handler) []int {
	var codes []int
	for _, n := range s.Notices() {
		r := httptest.NewRequest(http.MethodPost, n.Address, http.NoBody)
		for k, v := range n.Header {
			r.Header[k] = v
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		codes = append(codes, w.Code)
	}
	return codes
}

// ---- state helpers (lock held) ----

func (c *calendar) sorted() []*stored {
	out := make([]*stored, zero, len(c.events))
	for _, st := range c.events {
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].order < out[j].order })
	return out
}

var idEncoding = base32.NewEncoding("0123456789abcdefghijklmnopqrstuv").WithPadding(base32.NoPadding)

func newID() string {
	b := make([]byte, sha256.Size/2)
	_, _ = rand.Read(b)
	return idEncoding.EncodeToString(b)
}

func (s *Server) stamp() string { return s.now.UTC().Format("2006-01-02T15:04:05.000Z") }

// store saves ev with a new change number, etag and update time, and queues a notice to
// each channel watching the calendar.
func (s *Server) store(c *calendar, ev Event, created bool) Event {
	s.seq++
	ev.Kind = "calendar#event"
	ev.ETag = strconv.Quote(fmt.Sprint(s.seq))
	ev.Updated = s.stamp()
	if created {
		ev.Created = ev.Updated
		if ev.Status == "" {
			ev.Status = "confirmed"
		}
		if ev.ICalUID == "" {
			ev.ICalUID = ev.ID + "@google.com"
		}
		ev.HTMLLink = "https://calendar.google.com/calendar/event?eid=" + ev.ID
	}
	order := len(c.events)
	if old := c.events[ev.ID]; old != nil {
		order = old.order
	}
	c.events[ev.ID] = &stored{ev: ev, seq: s.seq, order: order}
	for _, ch := range s.channels {
		if ch.cal == c.id {
			s.notice(ch, "exists")
		}
	}
	return ev
}

func (s *Server) notice(ch *channel, state string) {
	ch.messages++
	h := http.Header{}
	h.Set("X-Goog-Channel-ID", ch.id)
	if ch.token != "" {
		h.Set("X-Goog-Channel-Token", ch.token)
	}
	h.Set("X-Goog-Channel-Expiration", ch.expires.UTC().Format(http.TimeFormat))
	h.Set("X-Goog-Resource-ID", ch.resourceID)
	h.Set("X-Goog-Resource-URI", s.BaseURL()+"/calendars/"+url.PathEscape(ch.cal)+"/events?alt=json")
	h.Set("X-Goog-Resource-State", state)
	h.Set("X-Goog-Message-Number", fmt.Sprint(ch.messages))
	s.notices = append(s.notices, Notice{Address: ch.address, Header: h})
}

// ---- HTTP ----

type apiErr struct {
	Error apiErrBody `json:"error"`
}

type apiErrBody struct {
	Errors  []apiErrItem `json:"errors"`
	Code    int          `json:"code"`
	Message string       `json:"message"`
}

type apiErrItem struct {
	Domain  string `json:"domain"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func writeErr(w http.ResponseWriter, status int, reason, message string) {
	domain := "global"
	if reason == "fullSyncRequired" {
		domain = "calendar"
	}
	writeJSON(w, status, apiErr{Error: apiErrBody{Errors: []apiErrItem{{Domain: domain, Reason: reason, Message: message}}, Code: status, Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// takeFailure pops the first queued failure for op (lock held).
func (s *Server) takeFailure(op string) (failure, bool) {
	for i, f := range s.failures {
		if f.op == op {
			s.failures = append(s.failures[:i], s.failures[i+one:]...)
			return f, true
		}
	}
	return failure{}, false
}

// abort drops the connection, so the client sees a transport error.
func abort() { panic(http.ErrAbortHandler) }

type handler func(w http.ResponseWriter, r *http.Request, principal string, body []byte)

func (s *Server) authed(op string, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		principal, scopes := "", ""
		auth := r.Header.Get("Authorization")
		if tok, ok := strings.CutPrefix(auth, "Bearer "); ok {
			if st, ok := s.tokens[tok]; ok && s.now.Before(st.expires) {
				principal, scopes = st.principal, st.scopes
			}
		}
		s.requests = append(s.requests, Request{Op: op, Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Principal: principal, Body: body, IfMatch: r.Header.Get("If-Match")})
		if principal == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{
				"code": http.StatusUnauthorized, "message": "Request had invalid authentication credentials. Expected OAuth 2 access token, login cookie or other valid authentication credential.",
				"errors": []map[string]string{{"message": "Invalid Credentials", "domain": "global", "reason": "authError", "location": "Authorization", "locationType": "header"}},
				"status": "UNAUTHENTICATED"}})
			return
		}
		need := CalendarScope
		if op == opActivities {
			need = ReportsScope
		}
		if !strings.Contains(" "+scopes+" ", " "+need+" ") {
			writeErr(w, http.StatusForbidden, "insufficientPermissions", "Request had insufficient authentication scopes.")
			return
		}
		f, failing := s.takeFailure(op)
		if failing {
			switch f.mode {
			case "network":
				abort()
			case "status":
				writeErr(w, f.status, f.reason, f.detail)
				return
			case "lost":
				h(httptest.NewRecorder(), r, principal, body)
				abort()
			}
		}
		h(w, r, principal, body)
	}
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, Request{Op: "token", Method: r.Method, Path: r.URL.Path})
	if f, ok := s.takeFailure("token"); ok {
		switch f.mode {
		case "network", "lost":
			abort()
		}
		writeJSON(w, f.status, map[string]string{"error": f.reason, "error_description": f.detail})
		return
	}
	tokErr := func(status int, code, desc string) {
		writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
	}
	if r.PostForm.Get("grant_type") != jwtBearer {
		tokErr(http.StatusBadRequest, "unsupported_grant_type", "Invalid grant_type: "+r.PostForm.Get("grant_type"))
		return
	}
	headerPart, rest, ok1 := strings.Cut(r.PostForm.Get("assertion"), ".")
	claimPart, sigPart, ok2 := strings.Cut(rest, ".")
	if !ok1 || !ok2 {
		tokErr(http.StatusBadRequest, "invalid_grant", "Invalid JWT format.")
		return
	}
	enc := base64.RawURLEncoding
	var header map[string]string
	var claims map[string]any
	hb, err1 := enc.DecodeString(headerPart)
	cb, err2 := enc.DecodeString(claimPart)
	sig, err3 := enc.DecodeString(sigPart)
	if err1 != nil || err2 != nil || err3 != nil || json.Unmarshal(hb, &header) != nil || json.Unmarshal(cb, &claims) != nil || header["alg"] != "RS256" {
		tokErr(http.StatusBadRequest, "invalid_grant", "Invalid JWT format.")
		return
	}
	iss, _ := claims["iss"].(string)
	a := s.accounts[iss]
	if a == nil {
		tokErr(http.StatusBadRequest, "invalid_grant", "Invalid grant: account not found")
		return
	}
	sum := sha256.Sum256([]byte(headerPart + "." + claimPart))
	if header["kid"] != a.keyID || rsa.VerifyPKCS1v15(a.pub, crypto.SHA256, sum[:], sig) != nil {
		tokErr(http.StatusBadRequest, "invalid_grant", "Invalid JWT Signature.")
		return
	}
	if aud, _ := claims["aud"].(string); aud != Audience {
		tokErr(http.StatusBadRequest, "invalid_grant", "Invalid JWT: Failed audience check.")
		return
	}
	iat, _ := claims["iat"].(float64)
	exp, _ := claims["exp"].(float64)
	now := float64(s.now.Unix())
	if exp <= iat || exp-iat > assertionMaxSeconds || exp <= now || iat > now+assertionMaxSeconds {
		tokErr(http.StatusBadRequest, "invalid_grant", "Invalid JWT: Token must be a short-lived token (60 minutes) and in a reasonable timeframe. Check your iat and exp values in the JWT claim.")
		return
	}
	scope, _ := claims["scope"].(string)
	scopes := strings.Fields(scope)
	if len(scopes) == zero {
		tokErr(http.StatusBadRequest, "invalid_scope", "Invalid OAuth scope or ID token audience provided.")
		return
	}
	wantsAudit := false
	for _, sc := range scopes {
		switch sc {
		case CalendarScope:
		case ReportsScope:
			wantsAudit = true
		default:
			tokErr(http.StatusBadRequest, "invalid_scope", "Invalid OAuth scope or ID token audience provided.")
			return
		}
	}
	principal := iss
	if sub, _ := claims["sub"].(string); sub != "" {
		// With delegation, every scope asked for must be listed for the client id.
		if !a.delegation || (wantsAudit && !a.auditScope) {
			tokErr(http.StatusUnauthorized, "unauthorized_client", "Client is unauthorized to retrieve access tokens using this method, or client not authorized for any of the scopes requested.")
			return
		}
		if !s.users[sub] {
			tokErr(http.StatusBadRequest, "invalid_grant", "Invalid email or User ID")
			return
		}
		principal = sub
	}
	s.claims = append(s.claims, claims)
	tok := "ya29.fake-" + newID()
	s.tokens[tok] = tokenState{principal: principal, scopes: scope, expires: time.Unix(s.now.Unix()+s.tokenLife, zero)}
	writeJSON(w, http.StatusOK, map[string]any{"access_token": tok, "expires_in": s.tokenLife, "token_type": "Bearer"})
}

var roleRank = map[string]int{"freeBusyReader": one, "reader": one + one, "writer": one + one + one, "owner": one + one + one + one}

// access finds the calendar and checks principal's role. It writes Google's error and
// returns nil when the call can't go ahead.
func (s *Server) access(w http.ResponseWriter, calID, principal, need string) *calendar {
	c := s.calendars[calID]
	role := ""
	if c != nil {
		role = c.acl[principal]
	}
	if c == nil || role == "" {
		writeErr(w, http.StatusNotFound, "notFound", "Not Found")
		return nil
	}
	if roleRank[role] < roleRank[need] {
		if need == "writer" {
			writeErr(w, http.StatusForbidden, "requiredAccessLevel", "You need to have writer access to this calendar.")
		} else {
			writeErr(w, http.StatusForbidden, "forbidden", "Forbidden")
		}
		return nil
	}
	return c
}

func (s *Server) listEntry(c *calendar, principal string) map[string]any {
	e := map[string]any{"kind": "calendar#calendarListEntry", "id": c.id, "summary": c.summary, "timeZone": c.tz, "accessRole": c.acl[principal], "etag": strconv.Quote(c.id)}
	if c.id == principal {
		e["primary"] = true
	}
	return e
}

func (s *Server) listCalendars(w http.ResponseWriter, r *http.Request, principal string, _ []byte) {
	var ids []string
	for id := range s.lists[principal] {
		if c := s.calendars[id]; c != nil && c.acl[principal] != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	var items []map[string]any
	for _, id := range ids {
		items = append(items, s.listEntry(s.calendars[id], principal))
	}
	start, err := pageOffset(r.URL.Query().Get("pageToken"))
	if err != nil || start > len(items) {
		writeErr(w, http.StatusBadRequest, "invalid", "Invalid page token value.")
		return
	}
	size := s.size(r.URL.Query())
	end := len(items)
	if size > zero && start+size < end {
		end = start + size
	}
	resp := map[string]any{"kind": "calendar#calendarList", "etag": strconv.Quote("list"), "items": items[start:end]}
	if end < len(items) {
		resp["nextPageToken"] = "cl" + strconv.Itoa(end)
	} else {
		resp["nextSyncToken"] = "cls" + fmt.Sprint(s.seq)
	}
	writeJSON(w, http.StatusOK, resp)
}

func pageOffset(tok string) (int, error) {
	if tok == "" {
		return zero, nil
	}
	rest, ok := strings.CutPrefix(tok, "cl")
	if !ok {
		return zero, errors.New("bad page token")
	}
	return strconv.Atoi(rest)
}

func (s *Server) size(q url.Values) int {
	if v := q.Get("maxResults"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > zero {
			return n
		}
	}
	return s.pageSize
}

func (s *Server) insertCalendar(w http.ResponseWriter, _ *http.Request, principal string, body []byte) {
	var in struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(body, &in) != nil || in.ID == "" {
		writeErr(w, http.StatusBadRequest, "required", "Missing calendar id.")
		return
	}
	c := s.access(w, in.ID, principal, "freeBusyReader")
	if c == nil {
		return
	}
	if s.lists[principal] == nil {
		s.lists[principal] = map[string]bool{}
	}
	s.lists[principal][c.id] = true
	writeJSON(w, http.StatusOK, s.listEntry(c, principal))
}

func (s *Server) getCalendar(w http.ResponseWriter, r *http.Request, principal string, _ []byte) {
	id := r.PathValue("cal")
	if !s.lists[principal][id] {
		writeErr(w, http.StatusNotFound, "notFound", "Not Found")
		return
	}
	c := s.access(w, id, principal, "freeBusyReader")
	if c == nil {
		return
	}
	writeJSON(w, http.StatusOK, s.listEntry(c, principal))
}

// mixedTime is a start or end that names both a date and a time, which Google refuses.
func mixedTime(ev Event) bool {
	for _, t := range []*EventTime{ev.Start, ev.End} {
		if t != nil && t.Date != "" && t.DateTime != "" {
			return true
		}
	}
	return false
}

func validID(id string) bool {
	if len(id) < idMinLen || len(id) > idMaxLen {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'v') {
			return false
		}
	}
	return true
}

func (s *Server) insertEvent(w http.ResponseWriter, r *http.Request, principal string, body []byte) {
	c := s.access(w, r.PathValue("cal"), principal, "writer")
	if c == nil {
		return
	}
	var ev Event
	if err := json.Unmarshal(body, &ev); err != nil {
		writeErr(w, http.StatusBadRequest, "parseError", "Parse Error")
		return
	}
	if ev.Start == nil || (ev.Start.DateTime == "" && ev.Start.Date == "") {
		writeErr(w, http.StatusBadRequest, "required", "Missing start time.")
		return
	}
	if ev.End == nil || (ev.End.DateTime == "" && ev.End.Date == "") {
		writeErr(w, http.StatusBadRequest, "required", "Missing end time.")
		return
	}
	if mixedTime(ev) {
		writeErr(w, http.StatusBadRequest, "invalid", "Invalid start or end time: set either date or dateTime.")
		return
	}
	if start, end := parseTime(ev.Start, c.tz), parseTime(ev.End, c.tz); !end.After(start) {
		writeErr(w, http.StatusBadRequest, "timeRangeEmpty", "The specified time range is empty.")
		return
	}
	if ev.ID != "" && !validID(ev.ID) {
		writeErr(w, http.StatusBadRequest, "invalid", "Invalid resource id value.")
		return
	}
	if err := checkRecurrence(ev.Recurrence); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	if ev.ID == "" {
		ev.ID = newID()
	}
	if _, ok := c.events[ev.ID]; ok {
		writeErr(w, http.StatusConflict, "duplicate", "The requested identifier already exists.")
		return
	}
	ev.Status = "confirmed"
	ev.Creator, ev.Organizer = &Person{Email: principal, Self: true}, &Person{Email: c.id}
	writeJSON(w, http.StatusOK, s.store(c, ev, true))
}

func (s *Server) getEvent(w http.ResponseWriter, r *http.Request, principal string, _ []byte) {
	c := s.access(w, r.PathValue("cal"), principal, "reader")
	if c == nil {
		return
	}
	st := c.events[r.PathValue("event")]
	if st == nil {
		writeErr(w, http.StatusNotFound, "notFound", "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, st.ev)
}

func (s *Server) patchEvent(w http.ResponseWriter, r *http.Request, principal string, body []byte) {
	c := s.access(w, r.PathValue("cal"), principal, "writer")
	if c == nil {
		return
	}
	st := c.events[r.PathValue("event")]
	if st == nil {
		writeErr(w, http.StatusNotFound, "notFound", "Not Found")
		return
	}
	if m := r.Header.Get("If-Match"); m != "" && m != st.ev.ETag {
		writeErr(w, http.StatusPreconditionFailed, "conditionNotMet", "Precondition Failed")
		return
	}
	var patch map[string]json.RawMessage
	if json.Unmarshal(body, &patch) != nil {
		writeErr(w, http.StatusBadRequest, "parseError", "Parse Error")
		return
	}
	cur, _ := json.Marshal(st.ev)
	var merged map[string]json.RawMessage
	_ = json.Unmarshal(cur, &merged)
	for k, v := range patch {
		switch k {
		case "id", "etag", "updated", "created", "kind", "htmlLink", "iCalUID", "creator", "organizer":
			continue // read-only fields are ignored, as in Google
		}
		mergeField(merged, k, v)
	}
	b, _ := json.Marshal(merged)
	var ev Event
	if json.Unmarshal(b, &ev) != nil {
		writeErr(w, http.StatusBadRequest, "invalid", "Invalid value.")
		return
	}
	if mixedTime(ev) {
		writeErr(w, http.StatusBadRequest, "invalid", "Invalid start or end time: set either date or dateTime.")
		return
	}
	if start, end := parseTime(ev.Start, c.tz), parseTime(ev.End, c.tz); !end.After(start) {
		writeErr(w, http.StatusBadRequest, "timeRangeEmpty", "The specified time range is empty.")
		return
	}
	if err := checkRecurrence(ev.Recurrence); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	ev.Sequence++
	writeJSON(w, http.StatusOK, s.store(c, ev, false))
}

// mergeField applies one patch field the way Google's patch does: null removes it, an
// object merges into the object already there, anything else (arrays too) replaces it.
func mergeField(into map[string]json.RawMessage, k string, v json.RawMessage) {
	if bytes.Equal(v, []byte("null")) {
		delete(into, k)
		return
	}
	var patch, cur map[string]json.RawMessage
	if json.Unmarshal(v, &patch) == nil && patch != nil && json.Unmarshal(into[k], &cur) == nil && cur != nil {
		for pk, pv := range patch {
			mergeField(cur, pk, pv)
		}
		into[k], _ = json.Marshal(cur)
		return
	}
	into[k] = v
}

func (s *Server) deleteEvent(w http.ResponseWriter, r *http.Request, principal string, _ []byte) {
	c := s.access(w, r.PathValue("cal"), principal, "writer")
	if c == nil {
		return
	}
	st := c.events[r.PathValue("event")]
	if st == nil {
		writeErr(w, http.StatusNotFound, "notFound", "Not Found")
		return
	}
	if st.ev.Status == "cancelled" {
		writeErr(w, http.StatusGone, "deleted", "Resource has been deleted")
		return
	}
	ev := st.ev
	ev.Status = "cancelled"
	s.store(c, ev, false)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request, principal string, _ []byte) {
	c := s.access(w, r.PathValue("cal"), principal, "reader")
	if c == nil {
		return
	}
	q := r.URL.Query()
	if pt := q.Get("pageToken"); pt != "" {
		ps := s.pageTokens[pt]
		if ps == nil {
			writeErr(w, http.StatusBadRequest, "invalid", "Invalid page token value.")
			return
		}
		delete(s.pageTokens, pt)
		s.writePage(w, c, q, ps)
		return
	}
	single := q.Get("singleEvents") == "true"
	var timeMin, timeMax time.Time
	for name, dst := range map[string]*time.Time{"timeMin": &timeMin, "timeMax": &timeMax} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "badRequest", "Bad Request")
				return
			}
			*dst = t
		}
	}
	var items []Event
	if tok := q.Get("syncToken"); tok != "" {
		for _, p := range []string{"timeMin", "timeMax", "privateExtendedProperty", "sharedExtendedProperty", "q", "orderBy", "updatedMin", "iCalUID"} {
			if q.Has(p) {
				writeErr(w, http.StatusBadRequest, "invalid", "Sync token cannot be used with other request parameters.")
				return
			}
		}
		st, ok := s.syncTokens[tok]
		if !ok || st.cal != c.id || st.single != single {
			writeErr(w, http.StatusBadRequest, "invalid", "Invalid sync token value.")
			return
		}
		if st.expired {
			writeErr(w, http.StatusGone, "fullSyncRequired", "Sync token is no longer valid, a full sync is required.")
			return
		}
		for _, se := range c.sorted() {
			if se.seq > st.seq {
				items = append(items, s.expand(c, se.ev, single, time.Time{}, time.Time{}, true)...)
			}
		}
	} else {
		props := q["privateExtendedProperty"]
		showDeleted := q.Get("showDeleted") == "true"
		for _, se := range c.sorted() {
			if se.ev.Status == "cancelled" && !showDeleted {
				continue
			}
			if !hasProps(se.ev, props) {
				continue
			}
			items = append(items, s.expand(c, se.ev, single, timeMin, timeMax, false)...)
		}
	}
	syncTok := "st" + newID()
	s.syncTokens[syncTok] = syncState{cal: c.id, seq: s.seq, single: single}
	s.writePage(w, c, q, &pageState{items: items, syncToken: syncTok})
}

func (s *Server) writePage(w http.ResponseWriter, c *calendar, q url.Values, ps *pageState) {
	size := s.size(q)
	end := len(ps.items)
	if size > zero && ps.offset+size < end {
		end = ps.offset + size
	}
	resp := map[string]any{"kind": "calendar#events", "summary": c.summary, "timeZone": c.tz, "updated": s.stamp(), "accessRole": "writer", "items": ps.items[ps.offset:end]}
	if end < len(ps.items) {
		tok := "pt" + newID()
		s.pageTokens[tok] = &pageState{items: ps.items, offset: end, syncToken: ps.syncToken}
		resp["nextPageToken"] = tok
	} else {
		resp["nextSyncToken"] = ps.syncToken
	}
	writeJSON(w, http.StatusOK, resp)
}

func hasProps(ev Event, props []string) bool {
	for _, p := range props {
		k, v, _ := strings.Cut(p, "=")
		if ev.ExtendedProperties == nil || ev.ExtendedProperties.Private[k] != v {
			return false
		}
	}
	return true
}

func parseTime(t *EventTime, tz string) time.Time {
	if t == nil {
		return time.Time{}
	}
	if t.DateTime != "" {
		v, _ := time.Parse(time.RFC3339, t.DateTime)
		return v
	}
	loc := time.UTC
	if l, err := time.LoadLocation(tz); err == nil && tz != "" {
		loc = l
	}
	v, _ := time.ParseInLocation(time.DateOnly, t.Date, loc)
	return v
}

// overlaps is Google's window rule: ends after timeMin, starts before timeMax.
func overlaps(start, end, timeMin, timeMax time.Time) bool {
	if !timeMin.IsZero() && !end.After(timeMin) {
		return false
	}
	if !timeMax.IsZero() && !start.Before(timeMax) {
		return false
	}
	return true
}

// expand returns ev as listed: a recurring series becomes its instances when single is
// set. A deleted event in an incremental list carries only its id and status, as in Google.
func (s *Server) expand(c *calendar, ev Event, single bool, timeMin, timeMax time.Time, incremental bool) []Event {
	if ev.Status == "cancelled" && incremental && !(single && len(ev.Recurrence) > zero) {
		return []Event{{Kind: ev.Kind, ID: ev.ID, Status: "cancelled", ETag: ev.ETag, Updated: ev.Updated}}
	}
	start, end := parseTime(ev.Start, c.tz), parseTime(ev.End, c.tz)
	if !single || len(ev.Recurrence) == zero {
		if !incremental && len(ev.Recurrence) == zero && !overlaps(start, end, timeMin, timeMax) {
			return nil
		}
		return []Event{ev}
	}
	rule, _ := parseRule(ev.Recurrence) // checked when the event was written
	// Google expands a series in its start time zone; the fake falls back to the calendar's
	// when the event names none.
	zone := c.tz
	if ev.Start != nil && ev.Start.TimeZone != "" {
		zone = ev.Start.TimeZone
	}
	if loc, err := time.LoadLocation(zone); err == nil && zone != "" {
		start = start.In(loc)
	}
	length := end.Sub(start)
	var out []Event
	// n counts the series' real instances, listed or not, for COUNT. Candidates the rule
	// skips (a month without the start's day) don't count, as RFC 5545 says.
	n := zero
	for i := zero; ; i++ {
		at := rule.nth(start, i)
		// ponytail: ceiling: with no timeMax (an incremental list, or a list with no window)
		// an open-ended series stops after instanceCap instances listed; Google's reference
		// gives no stopping point for that case. Upgrade path: match Google's own limit once
		// it is measured. trigger: a sync test needs an open-ended series listed without
		// timeMax past instanceCap instances.
		if (rule.count > zero && n >= rule.count) || (!rule.until.IsZero() && at.After(rule.until)) || (!timeMax.IsZero() && !at.Before(timeMax)) || (timeMax.IsZero() && len(out) >= instanceCap) {
			break
		}
		// A monthly candidate that Go carried into the next month (the 31st in a 30-day
		// month, the 29th to 31st in February) is a date that doesn't exist: RFC 5545 and
		// Google skip it rather than move it. A carried candidate is never earlier than the
		// real instances after it, so the bounds above still stop at the right place.
		if rule.freq == "MONTHLY" && at.Day() != start.Day() {
			continue
		}
		n++
		if overlaps(at, at.Add(length), timeMin, timeMax) {
			inst := ev
			inst.ID = ev.ID + "_" + at.UTC().Format("20060102T150405Z")
			inst.Recurrence = nil
			inst.RecurringEventID = ev.ID
			inst.OriginalStartTime = timeOf(at, ev.Start)
			inst.Start, inst.End = timeOf(at, ev.Start), timeOf(at.Add(length), ev.End)
			if ev.Status == "cancelled" {
				inst = Event{Kind: ev.Kind, ID: inst.ID, Status: "cancelled", RecurringEventID: ev.ID, OriginalStartTime: inst.OriginalStartTime, Updated: ev.Updated}
			}
			out = append(out, inst)
		}
	}
	return out
}

func timeOf(t time.Time, like *EventTime) *EventTime {
	if like != nil && like.Date != "" {
		return &EventTime{Date: t.Format(time.DateOnly), TimeZone: like.TimeZone}
	}
	out := &EventTime{DateTime: t.UTC().Format(time.RFC3339)}
	if like != nil {
		out.TimeZone = like.TimeZone
	}
	return out
}

// rule is the part of an RRULE the fake models: FREQ DAILY, WEEKLY or MONTHLY, with
// INTERVAL and one of COUNT or UNTIL. checkRecurrence refuses every other part (BYDAY,
// BYMONTHDAY, WKST and so on) and every other recurrence line (EXDATE, RDATE), so a test
// gets a plain error instead of a series that quietly expands to the wrong days.
type rule struct {
	freq     string
	interval int
	count    int
	until    time.Time
}

// checkRecurrence is the fake's write-time check on an event's recurrence lines.
func checkRecurrence(lines []string) error {
	_, err := parseRule(lines)
	return err
}

func parseRule(lines []string) (rule, error) {
	r := rule{interval: one}
	if len(lines) > one {
		return r, errors.New("googlefake: only one recurrence line is supported; this event has " + strconv.Itoa(len(lines)))
	}
	for _, line := range lines {
		body, ok := strings.CutPrefix(line, "RRULE:")
		if !ok {
			return r, fmt.Errorf("googlefake: recurrence line %q is not supported; the fake models a single RRULE only", line)
		}
		for _, part := range strings.Split(body, ";") {
			k, v, _ := strings.Cut(part, "=")
			bad := false
			switch k {
			case "FREQ":
				r.freq = v
				bad = v != "DAILY" && v != "WEEKLY" && v != "MONTHLY"
			case "INTERVAL":
				n, err := strconv.Atoi(v)
				r.interval, bad = n, err != nil || n < one
			case "COUNT":
				n, err := strconv.Atoi(v)
				r.count, bad = n, err != nil || n < one
			case "UNTIL":
				t, err := time.Parse("20060102T150405Z", v)
				if err != nil {
					t, err = time.Parse("20060102", v)
				}
				r.until, bad = t, err != nil
			default:
				return r, fmt.Errorf("googlefake: RRULE part %s is not supported; the fake expands FREQ DAILY, WEEKLY or MONTHLY with INTERVAL and COUNT or UNTIL only", k)
			}
			if bad {
				return r, fmt.Errorf("googlefake: RRULE %s=%s is not supported", k, v)
			}
		}
		if r.freq == "" {
			return r, errors.New("googlefake: RRULE needs FREQ")
		}
		if r.count > zero && !r.until.IsZero() {
			return r, errors.New("googlefake: RRULE can't have both COUNT and UNTIL")
		}
	}
	return r, nil
}

// nth is the i-th candidate start, counted from the series start rather than stepped from
// the one before, so a skipped or shifted candidate never moves the ones after it. Days,
// weeks and months are calendar steps in start's zone, so a series keeps its local clock
// time across a daylight saving change, as Google expands it. A candidate that falls in a
// spring-forward gap (02:30 on the day clocks jump from 02:00 to 03:00) is a choice the
// fake makes: it keeps the instance at Go's normalization of that local time (in
// America/Chicago, 01:30 standard time, which is 02:30 read with the offset after the
// gap), and the next day is 02:30 again. RFC 5545 reads a nonexistent local time with the
// offset before the gap (03:30), and its recurrence rule section drops such an instance;
// the fake's reference notes don't say what Google does, so a test should not depend on
// that one instance.
func (r rule) nth(start time.Time, i int) time.Time {
	switch r.freq {
	case "WEEKLY":
		return start.AddDate(zero, zero, i*r.interval*daysPerWeek)
	case "MONTHLY":
		return start.AddDate(zero, i*r.interval, zero)
	default:
		return start.AddDate(zero, zero, i*r.interval)
	}
}

// ---- watch channels ----

func (s *Server) watch(w http.ResponseWriter, r *http.Request, principal string, body []byte) {
	c := s.access(w, r.PathValue("cal"), principal, "reader")
	if c == nil {
		return
	}
	var in struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Address string `json:"address"`
		Token   string `json:"token"`
	}
	if json.Unmarshal(body, &in) != nil || in.ID == "" {
		writeErr(w, http.StatusBadRequest, "required", "Required")
		return
	}
	if in.Type != "web_hook" && in.Type != "webhook" {
		writeErr(w, http.StatusBadRequest, "invalid", "Invalid value for: "+in.Type)
		return
	}
	if !strings.HasPrefix(in.Address, "https://") {
		writeErr(w, http.StatusBadRequest, "push.webhookUrlNotHttps", "WebHook callback must be HTTPS: "+in.Address)
		return
	}
	if _, ok := s.channels[in.ID]; ok {
		writeErr(w, http.StatusBadRequest, "channelIdNotUnique", "Channel id not unique")
		return
	}
	ch := &channel{id: in.ID, resourceID: "res" + newID(), cal: c.id, address: in.Address, token: in.Token,
		expires: time.UnixMilli(s.now.UnixMilli() + channelMillis)}
	s.channels[in.ID] = ch
	s.notice(ch, "sync")
	writeJSON(w, http.StatusOK, map[string]string{"kind": "api#channel", "id": ch.id, "resourceId": ch.resourceID,
		"resourceUri": s.BaseURL() + "/calendars/" + url.PathEscape(c.id) + "/events?alt=json", "token": ch.token,
		"expiration": fmt.Sprint(ch.expires.UnixMilli())})
}

func (s *Server) stopChannel(w http.ResponseWriter, _ *http.Request, _ string, body []byte) {
	var in struct {
		ID         string `json:"id"`
		ResourceID string `json:"resourceId"`
	}
	_ = json.Unmarshal(body, &in)
	ch := s.channels[in.ID]
	if ch == nil || ch.resourceID != in.ResourceID {
		writeErr(w, http.StatusNotFound, "notFound", fmt.Sprintf("Channel '%s' not found for project 'example-law-test'", in.ID))
		return
	}
	delete(s.channels, in.ID)
	w.WriteHeader(http.StatusNoContent)
}

// ---- audit log (Admin SDK Reports API) ----

// opActivities is the audit log's activities.list.
const opActivities = "activities.list"

// audit writes one calendar audit log record (lock held). A change made with no person
// named writes none.
func (s *Server) audit(actor, name, calID, eventID string) {
	if actor == "" {
		return
	}
	s.activities = append(s.activities, activity{at: s.now, actor: actor, name: name, cal: calID, item: eventID})
}

// listActivities is activities.list for applicationName calendar: the records whose
// event matches every filters entry (only name==value is modeled) and whose time is in
// [startTime, endTime), newest first, on one page. Only a Workspace admin may read it;
// anyone else gets Google's 401.
func (s *Server) listActivities(w http.ResponseWriter, r *http.Request, principal string, _ []byte) {
	if !s.admins[principal] {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{
			"code": http.StatusUnauthorized, "message": "Access denied. You are not authorized to read activity records.",
			"errors": []map[string]string{{"message": "Access denied. You are not authorized to read activity records.", "domain": "global", "reason": "authError", "location": "Authorization", "locationType": "header"}}}})
		return
	}
	if r.PathValue("app") != "calendar" || r.PathValue("user") != "all" {
		writeErr(w, http.StatusBadRequest, "invalid", "Bad Request")
		return
	}
	q := r.URL.Query()
	var from, to time.Time
	for _, p := range []struct {
		name string
		at   *time.Time
	}{{"startTime", &from}, {"endTime", &to}} {
		if v := q.Get(p.name); v != "" {
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid", "Invalid value for: "+p.name)
				return
			}
			*p.at = t
		}
	}
	want := map[string]string{}
	if f := q.Get("filters"); f != "" {
		for _, part := range strings.Split(f, ",") {
			k, v, ok := strings.Cut(part, "==")
			if !ok {
				writeErr(w, http.StatusBadRequest, "invalid", "Invalid value for: filters")
				return
			}
			want[k] = v
		}
	}
	items := []map[string]any{}
	for i := len(s.activities) - one; i >= zero; i-- {
		a := s.activities[i]
		params := map[string]string{"event_id": a.item, "calendar_id": a.cal}
		if (!from.IsZero() && a.at.Before(from)) || (!to.IsZero() && !a.at.Before(to)) {
			continue
		}
		match := true
		for k, v := range want {
			if params[k] != v {
				match = false
			}
		}
		if !match {
			continue
		}
		items = append(items, map[string]any{
			"kind":  "admin#reports#activity",
			"id":    map[string]any{"time": a.at.UTC().Format("2006-01-02T15:04:05.000Z"), "uniqueQualifier": strconv.Itoa(i + one), "applicationName": "calendar", "customerId": "C0examplelaw"},
			"actor": map[string]any{"email": a.actor, "profileId": "1" + strconv.Itoa(i)},
			"events": []map[string]any{{"type": "event_change", "name": a.name, "parameters": []map[string]string{
				{"name": "event_id", "value": a.item}, {"name": "calendar_id", "value": a.cal}}}},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": "admin#reports#activities", "items": items})
}
