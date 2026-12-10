package msgraph_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph/msgraphfake"
)

type inbox struct {
	mu     sync.Mutex
	states map[string]string
	got    []msgraph.Notification
}

func (b *inbox) lookup(_ context.Context, id string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.states[id]
	return s, ok
}

func (b *inbox) deliver(_ context.Context, n []msgraph.Notification) {
	b.mu.Lock()
	b.got = append(b.got, n...)
	b.mu.Unlock()
}

func (b *inbox) received() []msgraph.Notification {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]msgraph.Notification(nil), b.got...)
}

func TestSubscriptionCreateRenewDeleteAndNotifications(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)
	box := &inbox{states: map[string]string{}}
	ts := httptest.NewTLSServer(msgraph.NotificationHandler(box.lookup, box.deliver))
	defer ts.Close()
	f.SetNotifyClient(ts.Client())

	state, err := msgraph.NewClientState()
	if err != nil || len(state) < 32 {
		t.Fatal(err)
	}
	sub, err := c.CreateSubscription(ctx, msgraph.SubscriptionInput{
		UserID: jordan, CalendarID: cal, NotificationURL: ts.URL + "/calendar/notify", LifecycleNotificationURL: ts.URL + "/calendar/lifecycle",
		ClientState: state, Expires: f.Now().Add(72 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if sub.ID == "" || sub.ChangeType != "created,updated,deleted" || sub.Resource != "users/"+jordan+"/calendars/"+cal+"/events" || !sub.Expires.Equal(f.Now().Add(72*time.Hour)) {
		t.Fatalf("subscription %+v", sub)
	}
	box.mu.Lock()
	box.states[sub.ID] = state
	box.mu.Unlock()

	// A change notice with the right clientState reaches deliver.
	if code, err := f.Notify(ctx, sub.ID, "updated", "AAMkADevent1"); err != nil || code != http.StatusAccepted {
		t.Fatalf("notify %d %v", code, err)
	}
	got := box.received()
	if len(got) != 1 || got[0].EventID != "AAMkADevent1" || got[0].ChangeType != "updated" || got[0].SubscriptionID != sub.ID || got[0].TenantID != msgraphfake.TenantID {
		t.Fatalf("delivered %+v", got)
	}

	// A notice with a wrong or unknown clientState never reaches deliver.
	for _, body := range []string{
		`{"value":[{"subscriptionId":"` + sub.ID + `","clientState":"guess","changeType":"deleted","resourceData":{"id":"x"}}]}`,
		`{"value":[{"subscriptionId":"` + sub.ID + `","changeType":"deleted","resourceData":{"id":"x"}}]}`,
		`{"value":[{"subscriptionId":"unknown","clientState":"` + state + `","changeType":"deleted","resourceData":{"id":"x"}}]}`,
	} {
		resp, err := ts.Client().Post(ts.URL+"/calendar/notify", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	if n := len(box.received()); n != 1 {
		t.Fatalf("forged notices delivered: %d", n)
	}

	// Renew within Graph's limit, then past it.
	renewed, err := c.RenewSubscription(ctx, sub.ID, f.Now().Add(msgraph.EventSubscriptionLimit()))
	if err != nil || !renewed.Expires.Equal(f.Now().Add(msgraph.EventSubscriptionLimit())) || !f.SubscriptionExpiry(sub.ID).Equal(renewed.Expires) {
		t.Fatalf("renew %+v %v", renewed, err)
	}
	before := len(f.Requests())
	for _, at := range []time.Time{f.Now().Add(msgraph.EventSubscriptionLimit() + time.Minute), f.Now(), {}} {
		if _, err := c.RenewSubscription(ctx, sub.ID, at); kindOf(err) != msgraph.KindConfig {
			t.Fatalf("renew to %v: %v", at, err)
		}
	}
	if len(f.Requests()) != before {
		t.Fatal("a bad expiry reached Graph")
	}

	if err := c.DeleteSubscription(ctx, sub.ID); err != nil || len(f.Subscriptions()) != 0 {
		t.Fatalf("delete %v", err)
	}
	if err := c.DeleteSubscription(ctx, sub.ID); err != nil {
		t.Fatalf("delete again: %v", err)
	}
	if _, err := c.RenewSubscription(ctx, sub.ID, f.Now().Add(time.Hour)); !errors.Is(err, msgraph.ErrNotFound) {
		t.Fatalf("renew gone: %v", err)
	}
}

func TestSubscriptionValidationFailures(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)
	in := msgraph.SubscriptionInput{UserID: jordan, CalendarID: cal, ClientState: "synthetic-state", Expires: f.Now().Add(time.Hour)}

	// An endpoint that doesn't echo the token fails Graph's handshake.
	bad := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("wrong"))
	}))
	defer bad.Close()
	f.SetNotifyClient(bad.Client())
	in.NotificationURL = bad.URL + "/notify"
	_, err := c.CreateSubscription(ctx, in)
	if !errors.Is(err, msgraph.ErrValidation) || !strings.Contains(err.Error(), "couldn't reach Togavsu's notification address") {
		t.Fatalf("validation: %v", err)
	}
	if len(f.Subscriptions()) != 0 {
		t.Fatal("subscription made without a handshake")
	}

	for _, tc := range []msgraph.SubscriptionInput{
		{UserID: jordan, CalendarID: cal, NotificationURL: "http://example.test/notify", ClientState: "s", Expires: f.Now().Add(time.Hour)},
		{UserID: jordan, CalendarID: cal, NotificationURL: "https://example.test/notify", ClientState: "", Expires: f.Now().Add(time.Hour)},
		{UserID: jordan, CalendarID: cal, NotificationURL: "https://example.test/notify", ClientState: strings.Repeat("s", 129), Expires: f.Now().Add(time.Hour)},
		{UserID: jordan, CalendarID: cal, NotificationURL: "https://example.test/notify", ClientState: "s"},
	} {
		if _, err := c.CreateSubscription(ctx, tc); kindOf(err) != msgraph.KindConfig {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	if _, err := c.RenewSubscription(ctx, "", f.Now()); kindOf(err) != msgraph.KindConfig {
		t.Fatal(err)
	}
}

func TestNotificationHandlerHandshakeEchoesToken(t *testing.T) {
	h := msgraph.NotificationHandler(func(context.Context, string) (string, bool) { return "", false }, nil)
	token := "Validation: Testing client application reachability for subscription Request-Id: 1a2b"
	req := httptest.NewRequest(http.MethodPost, "/calendar/notify?validationToken="+url.QueryEscape(token), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != token || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/calendar/notify", strings.NewReader("not json")))
	if rec.Code != http.StatusBadRequest {
		t.Fatal(rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/calendar/notify", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatal(rec.Code)
	}
}

func TestLifecycleNoticeIsReadWhenClientStateMatches(t *testing.T) {
	body := `{"value":[{"subscriptionId":"sub-1","clientState":"synthetic-state","lifecycleEvent":"reauthorizationRequired","resource":"users/x/calendars/y/events","tenantId":"t"}]}`
	req := httptest.NewRequest(http.MethodPost, "/calendar/lifecycle", strings.NewReader(body))
	notes, err := msgraph.ReadNotifications(req, func(_ context.Context, id string) (string, bool) { return "synthetic-state", id == "sub-1" })
	if err != nil || len(notes) != 1 || notes[0].LifecycleEvent != "reauthorizationRequired" {
		t.Fatalf("%+v %v", notes, err)
	}
}
