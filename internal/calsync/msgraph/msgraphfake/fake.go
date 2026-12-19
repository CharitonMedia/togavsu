// Package msgraphfake is an in-process fake of the Microsoft identity
// platform token endpoint and the Microsoft Graph v1.0 calendar endpoints
// Togavsu calls. Paths, JSON shapes, error bodies and delta paging follow
// Microsoft's published Graph reference: event, calendar, calendarView delta,
// subscription and the client credentials grant. Tests drive its state
// directly to play the part of someone working in Outlook.
//
// Client returns an *http.Client that sends login.microsoftonline.com and
// graph.microsoft.com to the fake and refuses every other host, so a test
// can never reach Microsoft.
package msgraphfake

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	LoginHost = "login.microsoftonline.com"
	GraphHost = "graph.microsoft.com"
	graphRoot = "https://" + GraphHost + "/v1.0"
	scope     = "https://graph.microsoft.com/.default"
	// maxSubscription is Graph's limit for Outlook event subscriptions.
	maxSubscription = 10080 * time.Minute
	// mailboxZone is the zone the fake answers in when a request doesn't
	// send Prefer: outlook.timezone, as a real mailbox does with its own.
	mailboxZone = "Pacific Standard Time"
)

// Synthetic credential the fake accepts unless a test changes it.
const (
	TenantID     = "00000000-0000-4000-8000-00000000e1a0"
	ClientID     = "00000000-0000-4000-8000-0000000c11e7"
	ClientSecret = "synthetic-graph-client-secret"
)

// Request is one request the fake received.
type Request struct {
	Host, Method, Path, RawQuery string
	Header                       http.Header
	Body                         string
}

// Fault makes matching requests fail with a Graph or token error.
type Fault struct {
	Method       string // empty matches any
	Host         string // empty matches any
	PathContains string
	Status       int
	Code         string
	Message      string
	RetryAfter   string
	// Times is how many requests fail; zero means every one until ClearFaults.
	Times int
}

// Recurrence is the part of Graph's patternedRecurrence the fake expands.
type Recurrence struct {
	Pattern  string // daily or weekly
	Interval int
	Count    int // numbered range; zero means until Until
	Until    time.Time
}

// Event is the fake's stored event. Start and End are UTC.
type Event struct {
	ID           string
	Subject      string
	Body         string
	BodyType     string
	Location     string
	Start, End   time.Time
	IsAllDay     bool
	ShowAs       string
	Sensitivity  string
	Organizer    string
	Created      time.Time
	LastModified time.Time
	ChangeKey    string
	// Properties are single-value extended properties, by id.
	Properties map[string]string
	Recurrence *Recurrence
	// Raw is the JSON body of the last create or patch through the API.
	Raw     string
	deleted bool
	version int64
}

type calendar struct {
	id, name  string
	isDefault bool
	events    map[string]*Event
}

type user struct {
	id, upn   string
	noMailbox bool
	cals      []*calendar
}

type subscription struct {
	id, resource, changeType, notificationURL, lifecycleURL, clientState string
	expires                                                              time.Time
}

// Server is the fake. All methods are safe for concurrent use.
type Server struct {
	t   testing.TB
	srv *httptest.Server

	mu sync.Mutex
	// Credential the token endpoint accepts.
	tenant, clientID, secret string
	secretExpired            bool
	consented                bool
	tokenLifetime            time.Duration
	clock                    time.Time
	tokens                   map[string]time.Time
	tokenRequests            int
	users                    []*user
	subs                     map[string]*subscription
	faults                   []*Fault
	requests                 []Request
	version                  int64
	epoch                    int
	seq                      int
	pageSize                 int
	notifyClient             *http.Client
}

// New starts a fake with the synthetic credential, Jordan Testwell's and
// Riley Placeholder's mailboxes at example.test, a one hour token lifetime
// and a clock at 2026-12-09 15:00 UTC.
func New(t testing.TB) *Server {
	s := &Server{
		t: t, tenant: TenantID, clientID: ClientID, secret: ClientSecret, consented: true,
		tokenLifetime: time.Hour, clock: time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC),
		tokens: map[string]time.Time{}, subs: map[string]*subscription{}, pageSize: 10,
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	s.AddUser("jordan.testwell@example.test")
	s.AddUser("riley.placeholder@example.test")
	return s
}

// Client returns an HTTP client for msgraph.Config.HTTPClient. Requests to
// Microsoft's two hosts go to the fake; any other host is refused.
func (s *Server) Client() *http.Client {
	base, _ := url.Parse(s.srv.URL)
	inner := s.srv.Client().Transport
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || (r.URL.Host != LoginHost && r.URL.Host != GraphHost) {
			return nil, fmt.Errorf("msgraphfake: refused request to %s://%s; tests may only reach the fake", r.URL.Scheme, r.URL.Host)
		}
		out := r.Clone(r.Context())
		out.URL.Scheme = base.Scheme
		out.URL.Host = base.Host
		out.Host = r.URL.Host
		return inner.RoundTrip(out)
	})}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// SetNotifyClient sets the client the fake uses to call notification URLs
// (validation and Notify). Pass the test notification server's client.
func (s *Server) SetNotifyClient(c *http.Client) { s.mu.Lock(); s.notifyClient = c; s.mu.Unlock() }

// Now is the fake's clock. Pass it as msgraph.Config.Now.
func (s *Server) Now() time.Time { s.mu.Lock(); defer s.mu.Unlock(); return s.clock }

// Advance moves the fake's clock forward.
func (s *Server) Advance(d time.Duration) { s.mu.Lock(); s.clock = s.clock.Add(d); s.mu.Unlock() }

// SetTokenLifetime sets expires_in on new tokens.
func (s *Server) SetTokenLifetime(d time.Duration) { s.mu.Lock(); s.tokenLifetime = d; s.mu.Unlock() }

// RevokeTokens makes every issued token fail with 401, as when an admin
// rotates the secret while a token is still cached.
func (s *Server) RevokeTokens() { s.mu.Lock(); s.tokens = map[string]time.Time{}; s.mu.Unlock() }

// SetSecretExpired makes the token endpoint answer AADSTS7000222.
func (s *Server) SetSecretExpired(v bool) { s.mu.Lock(); s.secretExpired = v; s.mu.Unlock() }

// SetConsented false makes Graph answer 403, as when Calendars.ReadWrite
// has no admin consent.
func (s *Server) SetConsented(v bool) { s.mu.Lock(); s.consented = v; s.mu.Unlock() }

// SetPageSize sets the page size used when a request sends no
// Prefer: odata.maxpagesize.
func (s *Server) SetPageSize(n int) { s.mu.Lock(); s.pageSize = n; s.mu.Unlock() }

// TokenRequests counts calls to the token endpoint.
func (s *Server) TokenRequests() int { s.mu.Lock(); defer s.mu.Unlock(); return s.tokenRequests }

// Requests returns every request so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Fail adds a fault.
func (s *Server) Fail(f Fault) { s.mu.Lock(); s.faults = append(s.faults, &f); s.mu.Unlock() }

// ClearFaults removes every fault.
func (s *Server) ClearFaults() { s.mu.Lock(); s.faults = nil; s.mu.Unlock() }

// InvalidateSyncState makes every stored delta and skip token fail with
// 410 SyncStateNotFound, so the client must start a full sync.
func (s *Server) InvalidateSyncState() { s.mu.Lock(); s.epoch++; s.mu.Unlock() }

// AddUser adds a mailbox with one default calendar named Calendar and
// returns that calendar's id.
func (s *Server) AddUser(upn string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := &user{id: s.newID("user"), upn: upn}
	s.users = append(s.users, u)
	c := &calendar{id: s.newID("cal"), name: "Calendar", isDefault: true, events: map[string]*Event{}}
	u.cals = append(u.cals, c)
	return c.id
}

// AddUserWithoutMailbox adds a user Graph knows but who has no Exchange
// Online mailbox, which Graph answers with MailboxNotEnabledForRESTAPI.
func (s *Server) AddUserWithoutMailbox(upn string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users = append(s.users, &user{id: s.newID("user"), upn: upn, noMailbox: true})
}

// UserID returns a user's object id.
func (s *Server) UserID(upn string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.findUser(upn); u != nil {
		return u.id
	}
	return ""
}

// AddCalendar adds a second calendar to a user and returns its id.
func (s *Server) AddCalendar(upn, name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.findUser(upn)
	if u == nil {
		s.t.Fatalf("msgraphfake: no user %s", upn)
	}
	c := &calendar{id: s.newID("cal"), name: name, events: map[string]*Event{}}
	u.cals = append(u.cals, c)
	return c.id
}

// DefaultCalendar returns a user's default calendar id.
func (s *Server) DefaultCalendar(upn string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.findUser(upn)
	if u == nil || len(u.cals) == 0 {
		s.t.Fatalf("msgraphfake: no user or calendar %s", upn)
	}
	return u.cals[0].id
}

// OutsideCreate adds an event as if made in Outlook and returns its id.
func (s *Server) OutsideCreate(upn, calID string, e Event) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.mustCal(upn, calID)
	e.ID = s.newID("event")
	e.Created, e.LastModified = s.clock, s.clock
	if e.Organizer == "" {
		e.Organizer = upn
	}
	if e.ShowAs == "" {
		e.ShowAs = "busy"
	}
	if e.Sensitivity == "" {
		e.Sensitivity = "normal"
	}
	e.Start, e.End = e.Start.UTC(), e.End.UTC()
	s.touch(&e)
	c.events[e.ID] = &e
	return e.ID
}

// OutsideUpdate changes an event as if edited in Outlook.
func (s *Server) OutsideUpdate(upn, calID, id string, change func(*Event)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.mustCal(upn, calID).events[id]
	if e == nil || e.deleted {
		s.t.Fatalf("msgraphfake: no event %s", id)
	}
	change(e)
	e.Start, e.End = e.Start.UTC(), e.End.UTC()
	e.LastModified = s.clock
	s.touch(e)
}

// OutsideDelete deletes an event as if deleted in Outlook.
func (s *Server) OutsideDelete(upn, calID, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.mustCal(upn, calID).events[id]
	if e == nil {
		s.t.Fatalf("msgraphfake: no event %s", id)
	}
	e.deleted = true
	s.touch(e)
}

// Event returns a copy of a stored event.
func (s *Server) Event(upn, calID, id string) (Event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.mustCal(upn, calID).events[id]
	if e == nil || e.deleted {
		return Event{}, false
	}
	return copyEvent(e), true
}

// Events returns copies of a calendar's live events, sorted by id.
func (s *Server) Events(upn, calID string) []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Event
	for _, e := range s.sortedEvents(s.mustCal(upn, calID)) {
		if !e.deleted {
			out = append(out, copyEvent(e))
		}
	}
	return out
}

// Subscriptions returns the ids of live subscriptions.
func (s *Server) Subscriptions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for id := range s.subs {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// SubscriptionExpiry returns a subscription's expiry.
func (s *Server) SubscriptionExpiry(id string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sub := s.subs[id]; sub != nil {
		return sub.expires
	}
	return time.Time{}
}

// Notify sends one change notification for an event to a subscription's
// notification URL, carrying its clientState, and returns the status code.
func (s *Server) Notify(ctx context.Context, subID, changeType, eventID string) (int, error) {
	s.mu.Lock()
	sub := s.subs[subID]
	client := s.notifyClient
	tenant := s.tenant
	s.mu.Unlock()
	if sub == nil {
		return 0, fmt.Errorf("msgraphfake: no subscription %s", subID)
	}
	res := strings.Split(sub.resource, "/")
	resource := "Users/" + res[1] + "/Events/" + eventID
	body, _ := json.Marshal(map[string]any{"value": []any{map[string]any{
		"subscriptionId":                 sub.id,
		"subscriptionExpirationDateTime": sub.expires.Format(time.RFC3339Nano),
		"changeType":                     changeType,
		"resource":                       resource,
		"resourceData": map[string]any{
			"@odata.type": "#Microsoft.Graph.Event", "@odata.id": resource, "id": eventID,
		},
		"clientState": sub.clientState,
		"tenantId":    tenant,
	}}})
	return post(ctx, client, sub.notificationURL, "application/json", body)
}

func post(ctx context.Context, client *http.Client, target, contentType string, body []byte) (int, error) {
	if client == nil {
		return 0, errors.New("msgraphfake: no notify client set")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func copyEvent(e *Event) Event {
	c := *e
	c.Properties = map[string]string{}
	for k, v := range e.Properties {
		c.Properties[k] = v
	}
	if e.Recurrence != nil {
		r := *e.Recurrence
		c.Recurrence = &r
	}
	return c
}

func (s *Server) touch(e *Event) {
	s.version++
	e.version = s.version
	e.ChangeKey = s.newID("ck")
}

func (s *Server) newID(kind string) string {
	s.seq++
	return "AAMkAD" + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%s-%06d", kind, s.seq))
}

func (s *Server) findUser(idOrUPN string) *user {
	for _, u := range s.users {
		if strings.EqualFold(u.id, idOrUPN) || strings.EqualFold(u.upn, idOrUPN) {
			return u
		}
	}
	return nil
}

func (s *Server) mustCal(upn, calID string) *calendar {
	u := s.findUser(upn)
	if u != nil {
		for _, c := range u.cals {
			if c.id == calID {
				return c
			}
		}
	}
	s.t.Fatalf("msgraphfake: no calendar %s for %s", calID, upn)
	return nil
}

func (s *Server) sortedEvents(c *calendar) []*Event {
	out := make([]*Event, 0, len(c.events))
	for _, e := range c.events {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// graphError writes Graph's error body.
func graphError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code": code, "message": message,
		"innerError": map[string]any{"date": "2026-12-09T15:00:00", "request-id": "00000000-0000-4000-8000-0000000000aa", "client-request-id": "00000000-0000-4000-8000-0000000000bb"},
	}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; odata.metadata=minimal; odata.streaming=true; IEEE754Compatible=false; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, Request{Host: r.Host, Method: r.Method, Path: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery, Header: r.Header.Clone(), Body: string(body)})
	if f := s.fault(r); f != nil {
		s.mu.Unlock()
		if f.RetryAfter != "" {
			w.Header().Set("Retry-After", f.RetryAfter)
		}
		if r.Host == LoginHost {
			tokenError(w, f.Status, f.Code, f.Message, 0)
		} else {
			graphError(w, f.Status, f.Code, f.Message)
		}
		return
	}
	s.mu.Unlock()
	switch r.Host {
	case LoginHost:
		s.token(w, r, body)
	case GraphHost:
		s.graph(w, r, body)
	default:
		http.Error(w, "unknown host", http.StatusMisdirectedRequest)
	}
}

func (s *Server) fault(r *http.Request) *Fault {
	for i, f := range s.faults {
		if (f.Method == "" || f.Method == r.Method) && (f.Host == "" || f.Host == r.Host) && strings.Contains(r.URL.EscapedPath(), f.PathContains) {
			if f.Times > 0 {
				f.Times--
				if f.Times == 0 {
					s.faults = append(s.faults[:i:i], s.faults[i+1:]...)
				}
			}
			return f
		}
	}
	return nil
}

func tokenError(w http.ResponseWriter, status int, code, description string, aadsts int) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	body := map[string]any{
		"error": code, "error_description": description,
		"timestamp": "2026-12-09 15:00:00Z", "trace_id": "00000000-0000-4000-8000-0000000000cc",
		"correlation_id": "00000000-0000-4000-8000-0000000000dd",
	}
	if aadsts != 0 {
		body["error_codes"] = []int{aadsts}
		body["error_uri"] = "https://login.microsoftonline.com/error?code=" + strconv.Itoa(aadsts)
	}
	_ = json.NewEncoder(w).Encode(body)
}

// token is the v2.0 token endpoint for the client credentials grant.
func (s *Server) token(w http.ResponseWriter, r *http.Request, body []byte) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if r.Method != http.MethodPost || len(parts) != 4 || parts[1] != "oauth2" || parts[2] != "v2.0" || parts[3] != "token" {
		tokenError(w, http.StatusNotFound, "invalid_request", "AADSTS900561: The endpoint only accepts POST requests.", 900561)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		tokenError(w, http.StatusBadRequest, "invalid_request", "AADSTS900144: The request body must contain the following parameter: 'grant_type'.", 900144)
		return
	}
	form, _ := url.ParseQuery(string(body))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenRequests++
	switch {
	case !strings.EqualFold(parts[0], s.tenant):
		tokenError(w, http.StatusBadRequest, "invalid_request", "AADSTS90002: Tenant '"+parts[0]+"' not found. Check to make sure you have the correct tenant ID and are signing into the correct cloud.", 90002)
	case form.Get("grant_type") != "client_credentials":
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type", "AADSTS70003: The app requested an unsupported grant type.", 70003)
	case form.Get("scope") != scope:
		tokenError(w, http.StatusBadRequest, "invalid_scope", "AADSTS1002012: The provided value for scope is not valid. Client credential flows must have a scope value with /.default suffixed to the resource identifier.", 1002012)
	case form.Get("client_id") != s.clientID:
		tokenError(w, http.StatusBadRequest, "unauthorized_client", "AADSTS700016: Application with identifier '"+form.Get("client_id")+"' was not found in the directory 'Example Law LLC'.", 700016)
	case form.Get("client_secret") != s.secret:
		tokenError(w, http.StatusUnauthorized, "invalid_client", "AADSTS7000215: Invalid client secret provided. Ensure the secret being sent in the request is the client secret value, not the client secret ID.", 7000215)
	case s.secretExpired:
		tokenError(w, http.StatusUnauthorized, "invalid_client", "AADSTS7000222: The provided client secret keys for app '"+s.clientID+"' are expired.", 7000222)
	default:
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		tok := "eyJ0eXAiOiJKV1QifQ.fake." + hex.EncodeToString(b)
		s.tokens[tok] = s.clock.Add(s.tokenLifetime)
		secs := int64(s.tokenLifetime / time.Second)
		writeJSON(w, http.StatusOK, map[string]any{"token_type": "Bearer", "expires_in": secs, "ext_expires_in": secs, "access_token": tok})
	}
}

var segmentRE = regexp.MustCompile(`^[^/]+$`)

// graph routes Graph v1.0 requests.
func (s *Server) graph(w http.ResponseWriter, r *http.Request, body []byte) {
	raw := strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/")
	seg := make([]string, len(raw))
	for i, p := range raw {
		v, err := url.PathUnescape(p)
		if err != nil || !segmentRE.MatchString(v) {
			graphError(w, http.StatusBadRequest, "BadRequest", "Resource not found for the segment '"+p+"'.")
			return
		}
		seg[i] = v
	}
	if len(seg) < 2 || seg[0] != "v1.0" {
		graphError(w, http.StatusBadRequest, "BadRequest", "Invalid version.")
		return
	}
	seg = seg[1:]
	s.mu.Lock()
	defer s.mu.Unlock()
	auth := r.Header.Get("Authorization")
	exp, ok := s.tokens[strings.TrimPrefix(auth, "Bearer ")]
	switch {
	case !strings.HasPrefix(auth, "Bearer "):
		graphError(w, http.StatusUnauthorized, "InvalidAuthenticationToken", "Access token is empty.")
		return
	case !ok || !s.clock.Before(exp):
		graphError(w, http.StatusUnauthorized, "InvalidAuthenticationToken", "Lifetime validation failed, the token is expired.")
		return
	case !s.consented:
		graphError(w, http.StatusForbidden, "ErrorAccessDenied", "Access is denied. Check credentials and try again.")
		return
	}
	if seg[0] == "subscriptions" {
		s.subscriptions(w, r, seg[1:], body)
		return
	}
	if seg[0] != "users" || len(seg) < 3 || seg[2] != "calendars" {
		graphError(w, http.StatusBadRequest, "BadRequest", "Resource not found for the segment '"+seg[0]+"'.")
		return
	}
	u := s.findUser(seg[1])
	switch {
	case u == nil:
		graphError(w, http.StatusNotFound, "ErrorInvalidUser", "The requested user '"+seg[1]+"' is invalid.")
		return
	case u.noMailbox:
		graphError(w, http.StatusNotFound, "MailboxNotEnabledForRESTAPI", "The mailbox is either inactive, soft-deleted, or is hosted on-premise.")
		return
	}
	if len(seg) == 3 {
		if r.Method != http.MethodGet {
			graphError(w, http.StatusMethodNotAllowed, "ErrorInvalidRequest", "The OData request is not supported.")
			return
		}
		s.listCalendars(w, r, u)
		return
	}
	var cal *calendar
	for _, c := range u.cals {
		if c.id == seg[3] {
			cal = c
		}
	}
	if cal == nil {
		graphError(w, http.StatusNotFound, "ErrorItemNotFound", "The specified object was not found in the store.")
		return
	}
	switch {
	case len(seg) == 5 && seg[4] == "events" && r.Method == http.MethodGet:
		s.listEvents(w, r, u, cal)
	case len(seg) == 5 && seg[4] == "events" && r.Method == http.MethodPost:
		s.createEvent(w, r, u, cal, body)
	case len(seg) == 6 && seg[4] == "events":
		s.oneEvent(w, r, cal, seg[5], body)
	case len(seg) == 6 && seg[4] == "calendarView" && seg[5] == "delta" && r.Method == http.MethodGet:
		s.delta(w, r, u, cal)
	default:
		graphError(w, http.StatusBadRequest, "BadRequest", "Unsupported segment type.")
	}
}

func (s *Server) listCalendars(w http.ResponseWriter, r *http.Request, u *user) {
	off, _ := strconv.Atoi(r.URL.Query().Get("$skiptoken"))
	size := s.maxPageSize(r)
	var vals []any
	end := min(off+size, len(u.cals))
	for _, c := range u.cals[off:end] {
		vals = append(vals, map[string]any{
			"id": c.id, "name": c.name, "color": "auto", "isDefaultCalendar": c.isDefault, "canEdit": true,
			"canShare": true, "canViewPrivateItems": true, "changeKey": "ck",
			"owner": map[string]any{"name": u.upn, "address": u.upn},
		})
	}
	out := map[string]any{"@odata.context": graphRoot + "/$metadata#users('" + u.id + "')/calendars", "value": vals}
	if end < len(u.cals) {
		out["@odata.nextLink"] = graphRoot + "/users/" + url.PathEscape(u.id) + "/calendars?$skiptoken=" + strconv.Itoa(end)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) maxPageSize(r *http.Request) int {
	for _, p := range r.Header.Values("Prefer") {
		for _, part := range strings.Split(p, ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(part), "odata.maxpagesize="); ok {
				if n, err := strconv.Atoi(v); err == nil && n > 0 {
					return n
				}
			}
		}
	}
	return s.pageSize
}

func preferUTC(r *http.Request) bool {
	for _, p := range r.Header.Values("Prefer") {
		if strings.Contains(p, `outlook.timezone="UTC"`) {
			return true
		}
	}
	return false
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request, u *user, c *calendar) {
	top := s.pageSize
	if v := r.URL.Query().Get("$top"); v != "" {
		top, _ = strconv.Atoi(v)
	}
	var vals []any
	for _, e := range s.sortedEvents(c) {
		if !e.deleted && len(vals) < top {
			vals = append(vals, s.eventJSON(e, e.Start, e.End, "singleInstance", "", preferUTC(r), ""))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"@odata.context": graphRoot + "/$metadata#users('" + u.id + "')/calendars('" + c.id + "')/events", "value": vals})
}

var propertyIDRE = regexp.MustCompile(`^String \{[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\} Name [A-Za-z][A-Za-z0-9_]*$`)

type eventBody struct {
	Subject  *string `json:"subject"`
	Body     *struct{ ContentType, Content string }
	Start    *dateTimeTimeZone `json:"start"`
	End      *dateTimeTimeZone `json:"end"`
	Location *struct {
		DisplayName string `json:"displayName"`
	} `json:"location"`
	IsAllDay    *bool   `json:"isAllDay"`
	ShowAs      *string `json:"showAs"`
	Sensitivity *string `json:"sensitivity"`
	Properties  []struct {
		ID    string `json:"id"`
		Value string `json:"value"`
	} `json:"singleValueExtendedProperties"`
}

type dateTimeTimeZone struct {
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}

func (d *dateTimeTimeZone) parse() (time.Time, error) {
	loc := time.UTC
	if d.TimeZone != "UTC" {
		l, err := time.LoadLocation(d.TimeZone)
		if err != nil {
			return time.Time{}, fmt.Errorf("A valid TimeZone value must be specified. The following TimeZone value is not supported: '%s'.", d.TimeZone)
		}
		loc = l
	}
	t, err := time.ParseInLocation("2006-01-02T15:04:05.9999999", d.DateTime, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("Cannot convert the literal '%s' to the expected type 'Edm.DateTimeOffset'.", d.DateTime)
	}
	return t.UTC(), nil
}

// apply copies a create or patch body onto e and reports Graph's 400 text.
func (b *eventBody) apply(e *Event) string {
	if b.Subject != nil {
		e.Subject = *b.Subject
	}
	if b.Body != nil {
		e.Body, e.BodyType = b.Body.Content, b.Body.ContentType
	}
	if b.Location != nil {
		e.Location = b.Location.DisplayName
	}
	if b.IsAllDay != nil {
		e.IsAllDay = *b.IsAllDay
	}
	if b.ShowAs != nil {
		e.ShowAs = *b.ShowAs
	}
	if b.Sensitivity != nil {
		e.Sensitivity = *b.Sensitivity
	}
	for _, d := range []struct {
		in  *dateTimeTimeZone
		out *time.Time
	}{{b.Start, &e.Start}, {b.End, &e.End}} {
		if d.in != nil {
			t, err := d.in.parse()
			if err != nil {
				return err.Error()
			}
			*d.out = t
		}
	}
	if e.IsAllDay {
		// Graph wants all-day events at midnight in their zone. The fake
		// keeps them as midnight UTC on that date, as they float.
		for _, d := range []*dateTimeTimeZone{b.Start, b.End} {
			if d != nil && !strings.HasPrefix(d.DateTime[min(10, len(d.DateTime)):], "T00:00:00") {
				return "The start and end of an all-day event must be at midnight."
			}
		}
		if b.Start != nil && len(b.Start.DateTime) >= 10 {
			e.Start, _ = time.Parse("2006-01-02", b.Start.DateTime[:10])
		}
		if b.End != nil && len(b.End.DateTime) >= 10 {
			e.End, _ = time.Parse("2006-01-02", b.End.DateTime[:10])
		}
	}
	if e.End.Before(e.Start) {
		return "The Event's end time must be after its start time."
	}
	for _, p := range b.Properties {
		if !propertyIDRE.MatchString(p.ID) {
			return "The property id '" + p.ID + "' is not valid."
		}
		if e.Properties == nil {
			e.Properties = map[string]string{}
		}
		e.Properties[p.ID] = p.Value
	}
	return ""
}

func (s *Server) createEvent(w http.ResponseWriter, r *http.Request, u *user, c *calendar, body []byte) {
	var b eventBody
	if err := json.Unmarshal(body, &b); err != nil {
		graphError(w, http.StatusBadRequest, "RequestBodyRead", "Cannot read the request body.")
		return
	}
	if b.Start == nil || b.End == nil {
		graphError(w, http.StatusBadRequest, "ErrorInvalidRequest", "Your request can't be completed. The start and end times must be set.")
		return
	}
	e := &Event{ShowAs: "busy", Sensitivity: "normal", Organizer: u.upn, Raw: string(body)}
	if msg := b.apply(e); msg != "" {
		graphError(w, http.StatusBadRequest, "ErrorInvalidRequest", msg)
		return
	}
	e.ID = s.newID("event")
	e.Created, e.LastModified = s.clock, s.clock
	s.touch(e)
	c.events[e.ID] = e
	writeJSON(w, http.StatusCreated, s.eventJSON(e, e.Start, e.End, "singleInstance", "", preferUTC(r), ""))
}

// occurrence splits an occurrence id into its series id and start.
func occurrence(id string) (string, time.Time, bool) {
	master, stamp, ok := strings.Cut(id, ".occ.")
	if !ok {
		return id, time.Time{}, false
	}
	t, err := time.Parse("20060102T150405Z", stamp)
	return master, t, err == nil
}

func (s *Server) oneEvent(w http.ResponseWriter, r *http.Request, c *calendar, id string, body []byte) {
	master, at, isOcc := occurrence(id)
	e := c.events[master]
	if e == nil || e.deleted || isOcc && (e.Recurrence == nil || !slicesContain(expand(e, at, at.Add(time.Second)), at)) {
		graphError(w, http.StatusNotFound, "ErrorItemNotFound", "The specified object was not found in the store.")
		return
	}
	switch r.Method {
	case http.MethodGet:
		start, end, typ, series := e.Start, e.End, "singleInstance", ""
		if e.Recurrence != nil {
			typ = "seriesMaster"
		}
		if isOcc {
			start, end, typ, series = at, at.Add(e.End.Sub(e.Start)), "occurrence", e.ID
		}
		out := s.eventJSON(e, start, end, typ, series, preferUTC(r), expandedProperty(r.URL.Query().Get("$expand")))
		if isOcc {
			out["id"] = id
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPatch:
		if tag := r.Header.Get("If-Match"); tag != "" && tag != eventETag(e) {
			graphError(w, http.StatusPreconditionFailed, "ErrorIrresolvableConflict", "The change key does not match the current event.")
			return
		}
		if isOcc {
			graphError(w, http.StatusBadRequest, "ErrorInvalidRequest", "The fake doesn't edit single occurrences.")
			return
		}
		var b eventBody
		if err := json.Unmarshal(body, &b); err != nil {
			graphError(w, http.StatusBadRequest, "RequestBodyRead", "Cannot read the request body.")
			return
		}
		next := copyEvent(e)
		if msg := b.apply(&next); msg != "" {
			graphError(w, http.StatusBadRequest, "ErrorInvalidRequest", msg)
			return
		}
		next.Raw = string(body)
		next.LastModified = s.clock
		*e = next
		s.touch(e)
		writeJSON(w, http.StatusOK, s.eventJSON(e, e.Start, e.End, "singleInstance", "", preferUTC(r), ""))
	case http.MethodDelete:
		if isOcc {
			graphError(w, http.StatusBadRequest, "ErrorInvalidRequest", "The fake doesn't delete single occurrences.")
			return
		}
		e.deleted = true
		s.touch(e)
		w.WriteHeader(http.StatusNoContent)
	default:
		graphError(w, http.StatusMethodNotAllowed, "ErrorInvalidRequest", "The OData request is not supported.")
	}
}

func slicesContain(ts []time.Time, t time.Time) bool {
	for _, x := range ts {
		if x.Equal(t) {
			return true
		}
	}
	return false
}

var expandRE = regexp.MustCompile(`^singleValueExtendedProperties\(\$filter=id eq '([^']+)'\)$`)

// expandedProperty returns the property id a $expand asks for.
func expandedProperty(v string) string {
	if m := expandRE.FindStringSubmatch(v); m != nil {
		return m[1]
	}
	return ""
}

func eventETag(e *Event) string {
	return `W/"` + e.ChangeKey + `"`
}

// eventJSON renders an event or one instance of it. Extended properties
// appear only when $expand names one that is set, as in Graph.
func (s *Server) eventJSON(e *Event, start, end time.Time, typ, series string, utc bool, prop string) map[string]any {
	zone, loc := "UTC", time.UTC
	if e.IsAllDay {
		// All-day events float: the date stays the same in every zone.
		utc = true
	}
	if !utc {
		zone, loc = mailboxZone, time.FixedZone("PST", -8*3600)
	}
	out := map[string]any{
		"@odata.etag":          eventETag(e),
		"id":                   e.ID,
		"createdDateTime":      e.Created.Format("2006-01-02T15:04:05.0000000Z"),
		"lastModifiedDateTime": e.LastModified.Format("2006-01-02T15:04:05.0000000Z"),
		"changeKey":            e.ChangeKey,
		"categories":           []string{},
		"iCalUId":              "040000008200E00074C5B7101A82E008" + strings.ToUpper(hex.EncodeToString([]byte(e.ID)))[:16],
		"subject":              e.Subject,
		"bodyPreview":          firstN(e.Body, 255),
		"body":                 map[string]any{"contentType": nonEmpty(e.BodyType, "text"), "content": e.Body},
		"start":                map[string]any{"dateTime": start.In(loc).Format("2006-01-02T15:04:05.0000000"), "timeZone": zone},
		"end":                  map[string]any{"dateTime": end.In(loc).Format("2006-01-02T15:04:05.0000000"), "timeZone": zone},
		"location":             map[string]any{"displayName": e.Location, "locationType": "default"},
		"isAllDay":             e.IsAllDay,
		"isCancelled":          false,
		"isOrganizer":          true,
		"showAs":               e.ShowAs,
		"sensitivity":          e.Sensitivity,
		"type":                 typ,
		"seriesMasterId":       nilIfEmpty(series),
		"organizer":            map[string]any{"emailAddress": map[string]any{"name": e.Organizer, "address": e.Organizer}},
		"attendees":            []any{},
		"webLink":              "https://outlook.office365.com/owa/?itemid=" + url.QueryEscape(e.ID) + "&exvsurl=1&path=/calendar/item",
	}
	if prop != "" {
		if v, ok := e.Properties[prop]; ok {
			out["singleValueExtendedProperties"] = []any{map[string]any{"id": prop, "value": v}}
		}
	}
	return out
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func nonEmpty(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// expand lists a series' occurrence starts in [from, to).
func expand(e *Event, from, to time.Time) []time.Time {
	r := e.Recurrence
	step := 24 * time.Hour
	if r.Pattern == "weekly" {
		step *= 7
	}
	if r.Interval > 1 {
		step *= time.Duration(r.Interval)
	}
	var out []time.Time
	for i, t := 0, e.Start; ; i, t = i+1, t.Add(step) {
		if r.Count > 0 && i >= r.Count || r.Count == 0 && t.After(r.Until) || !t.Before(to) {
			return out
		}
		if t.Add(e.End.Sub(e.Start)).After(from) {
			out = append(out, t)
		}
	}
}

// deltaToken is the fake's opaque $skiptoken and $deltatoken.
type deltaToken struct {
	Cal    string    `json:"c"`
	Start  time.Time `json:"s"`
	End    time.Time `json:"t"`
	Since  int64     `json:"f"`
	Upto   int64     `json:"u"`
	Offset int       `json:"o"`
	Epoch  int       `json:"e"`
	// Inc marks a round that follows a delta link, which lists deletions too. Since
	// alone can't say so: a calendar can be empty at its first round.
	Inc bool `json:"i"`
}

func (t deltaToken) encode() string {
	b, _ := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(b)
}

// delta is calendarView delta. The first call needs startDateTime and
// endDateTime; later calls carry only $skiptoken or $deltatoken.
func (s *Server) delta(w http.ResponseWriter, r *http.Request, u *user, c *calendar) {
	q := r.URL.Query()
	for _, p := range []string{"$expand", "$select", "$filter", "$orderby", "$search"} {
		if q.Has(p) {
			graphError(w, http.StatusBadRequest, "ErrorInvalidUrlQuery", "The query parameter '"+p+"' is not supported with delta.")
			return
		}
	}
	var tok deltaToken
	switch {
	case q.Has("$skiptoken") || q.Has("$deltatoken"):
		raw := q.Get("$skiptoken")
		if raw == "" {
			raw = q.Get("$deltatoken")
		}
		b, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || json.Unmarshal(b, &tok) != nil || tok.Cal != c.id {
			graphError(w, http.StatusBadRequest, "SyncStateInvalid", "The sync state is invalid.")
			return
		}
		if tok.Epoch != s.epoch {
			graphError(w, http.StatusGone, "SyncStateNotFound", "The sync state generation is not found. Perform a full sync.")
			return
		}
		if q.Has("$deltatoken") {
			tok.Upto, tok.Offset = s.version, 0
		}
	default:
		start, err1 := time.Parse(time.RFC3339, q.Get("startDateTime"))
		end, err2 := time.Parse(time.RFC3339, q.Get("endDateTime"))
		if err1 != nil || err2 != nil {
			graphError(w, http.StatusBadRequest, "ErrorInvalidParameter", "This request requires a time window specified by the query string parameters StartDateTime and EndDateTime.")
			return
		}
		tok = deltaToken{Cal: c.id, Start: start.UTC(), End: end.UTC(), Upto: s.version, Epoch: s.epoch}
	}
	items := s.deltaItems(c, tok, preferUTC(r))
	size := s.maxPageSize(r)
	end := min(tok.Offset+size, len(items))
	out := map[string]any{"@odata.context": graphRoot + "/$metadata#Collection(event)", "value": items[tok.Offset:end]}
	base := graphRoot + "/users/" + url.PathEscape(u.id) + "/calendars/" + url.PathEscape(c.id) + "/calendarView/delta?"
	if end < len(items) {
		next := tok
		next.Offset = end
		out["@odata.nextLink"] = base + "$skiptoken=" + next.encode()
	} else {
		next := deltaToken{Cal: c.id, Start: tok.Start, End: tok.End, Since: tok.Upto, Epoch: tok.Epoch, Inc: true}
		out["@odata.deltaLink"] = base + "$deltatoken=" + next.encode()
	}
	writeJSON(w, http.StatusOK, out)
}

// deltaItems lists changes in (Since, Upto]: instances inside the window,
// and @removed entries for deletions and events that left the window. A
// full sync lists only live instances.
func (s *Server) deltaItems(c *calendar, t deltaToken, utc bool) []map[string]any {
	removed := func(id string) map[string]any {
		return map[string]any{"@odata.type": "#microsoft.graph.event", "id": id, "@removed": map[string]any{"reason": "deleted"}}
	}
	var items []map[string]any
	for _, e := range s.sortedEvents(c) {
		if e.version <= t.Since || e.version > t.Upto {
			continue
		}
		if e.Recurrence == nil {
			in := e.Start.Before(t.End) && e.End.After(t.Start)
			switch {
			case !e.deleted && in:
				items = append(items, s.eventJSON(e, e.Start, e.End, "singleInstance", "", utc, ""))
			case t.Inc:
				items = append(items, removed(e.ID))
			}
			continue
		}
		for _, at := range expand(e, t.Start, t.End) {
			id := e.ID + ".occ." + at.UTC().Format("20060102T150405Z")
			if e.deleted {
				if t.Inc {
					items = append(items, removed(id))
				}
				continue
			}
			item := s.eventJSON(e, at, at.Add(e.End.Sub(e.Start)), "occurrence", e.ID, utc, "")
			item["id"] = id
			items = append(items, item)
		}
	}
	return items
}

func (s *Server) subscriptions(w http.ResponseWriter, r *http.Request, rest []string, body []byte) {
	var in struct {
		ChangeType               string `json:"changeType"`
		NotificationURL          string `json:"notificationUrl"`
		LifecycleNotificationURL string `json:"lifecycleNotificationUrl"`
		Resource                 string `json:"resource"`
		ExpirationDateTime       string `json:"expirationDateTime"`
		ClientState              string `json:"clientState"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &in); err != nil {
			graphError(w, http.StatusBadRequest, "InvalidRequest", "Could not process subscription creation payload.")
			return
		}
	}
	expires, expErr := time.Parse(time.RFC3339Nano, in.ExpirationDateTime)
	checkExpiry := func() bool {
		if expErr != nil || !expires.After(s.clock) || expires.Sub(s.clock) > maxSubscription {
			graphError(w, http.StatusBadRequest, "ExtensionError", "Operation: Create; Exception: [Status Code: BadRequest; Reason: Subscription expiration can only be 10080 minutes in the future.]")
			return false
		}
		return true
	}
	switch {
	case len(rest) == 0 && r.Method == http.MethodPost:
		res := strings.Split(strings.TrimPrefix(in.Resource, "/"), "/")
		var cal *calendar
		if len(res) == 5 && strings.EqualFold(res[0], "users") && res[2] == "calendars" && res[4] == "events" {
			if u := s.findUser(res[1]); u != nil {
				for _, c := range u.cals {
					if c.id == res[3] {
						cal = c
					}
				}
			}
		}
		switch {
		case cal == nil:
			graphError(w, http.StatusBadRequest, "InvalidRequest", "Resource '"+in.Resource+"' is not supported.")
			return
		case in.ChangeType == "" || strings.Trim(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(in.ChangeType, "created", ""), "updated", ""), "deleted", ""), ",") != "":
			graphError(w, http.StatusBadRequest, "InvalidRequest", "ChangeType '"+in.ChangeType+"' is not supported.")
			return
		case !strings.HasPrefix(in.NotificationURL, "https://"):
			graphError(w, http.StatusBadRequest, "InvalidRequest", "The Uri scheme 'http' is not supported. Use 'https'.")
			return
		case len(in.ClientState) > 128:
			graphError(w, http.StatusBadRequest, "InvalidRequest", "clientState must be 128 characters or less.")
			return
		case !checkExpiry():
			return
		}
		// Graph checks each URL with a validationToken POST before it
		// creates the subscription. The lock is released for the call.
		client := s.notifyClient
		s.mu.Unlock()
		ok := validate(r.Context(), client, in.NotificationURL) && (in.LifecycleNotificationURL == "" || validate(r.Context(), client, in.LifecycleNotificationURL))
		s.mu.Lock()
		if !ok {
			graphError(w, http.StatusBadRequest, "InvalidRequest", "Subscription validation request failed. Notification endpoint must respond with 200 OK to validation request.")
			return
		}
		sub := &subscription{id: s.newUUID(), resource: in.Resource, changeType: in.ChangeType, notificationURL: in.NotificationURL, lifecycleURL: in.LifecycleNotificationURL, clientState: in.ClientState, expires: expires.UTC()}
		s.subs[sub.id] = sub
		writeJSON(w, http.StatusCreated, s.subJSON(sub))
	case len(rest) == 1:
		sub := s.subs[rest[0]]
		if sub == nil {
			graphError(w, http.StatusNotFound, "ResourceNotFound", "The object was not found.")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, s.subJSON(sub))
		case http.MethodPatch:
			if !checkExpiry() {
				return
			}
			sub.expires = expires.UTC()
			writeJSON(w, http.StatusOK, s.subJSON(sub))
		case http.MethodDelete:
			delete(s.subs, sub.id)
			w.WriteHeader(http.StatusNoContent)
		default:
			graphError(w, http.StatusMethodNotAllowed, "InvalidRequest", "The OData request is not supported.")
		}
	default:
		graphError(w, http.StatusBadRequest, "BadRequest", "Unsupported segment type.")
	}
}

func (s *Server) newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func (s *Server) subJSON(sub *subscription) map[string]any {
	out := map[string]any{
		"@odata.context":            graphRoot + "/$metadata#subscriptions/$entity",
		"id":                        sub.id,
		"resource":                  sub.resource,
		"applicationId":             s.clientID,
		"changeType":                sub.changeType,
		"clientState":               sub.clientState,
		"notificationUrl":           sub.notificationURL,
		"expirationDateTime":        sub.expires.Format("2006-01-02T15:04:05.0000000Z"),
		"creatorId":                 "00000000-0000-4000-8000-0000000000ee",
		"latestSupportedTlsVersion": "v1_2",
	}
	if sub.lifecycleURL != "" {
		out["lifecycleNotificationUrl"] = sub.lifecycleURL
	}
	return out
}

// validate sends Graph's handshake: POST url?validationToken=... as
// text/plain, and expects 200 with the token echoed as text/plain.
func validate(ctx context.Context, client *http.Client, target string) bool {
	if client == nil {
		return false
	}
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	token := "Validation: Testing client application reachability for subscription Request-Id: " + hex.EncodeToString(b)
	u, err := url.Parse(target)
	if err != nil {
		return false
	}
	q := u.Query()
	q.Set("validationToken", token)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode == http.StatusOK && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") && string(got) == token
}
