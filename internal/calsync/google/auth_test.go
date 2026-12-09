package google_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/google"
)

var ctx = context.Background()

func TestSignInUsesJWTBearerWithCalendarScopeAndCachesToken(t *testing.T) {
	e := newEnv(t)
	if _, err := e.c.AddCalendar(ctx, firmCal); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := e.c.ListCalendars(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.fake.Count("token"); n != 1 {
		t.Fatalf("token requests = %d, want 1 (cached)", n)
	}
	claims := e.fake.Claims()
	if len(claims) != 1 {
		t.Fatalf("claims = %v", claims)
	}
	cl := claims[0]
	if cl["iss"] != saEmail || cl["scope"] != google.CalendarScope || cl["aud"] != google.TokenURL {
		t.Fatalf("claims = %v", cl)
	}
	if _, ok := cl["sub"]; ok {
		t.Fatal("sub set without delegation")
	}
	if cl["exp"].(float64)-cl["iat"].(float64) != 3600 || int64(cl["iat"].(float64)) != start.Unix() {
		t.Fatalf("iat/exp = %v/%v", cl["iat"], cl["exp"])
	}
	if e.c.ServiceAccountEmail() != saEmail || e.c.ServiceAccountClientID() == "" {
		t.Fatal("service account email or client id missing")
	}
}

func TestTokenExpiryAndRevocationSignInAgain(t *testing.T) {
	e := newEnv(t)
	e.fake.SetTokenLifetime(60)
	if _, err := e.c.ListCalendars(ctx); err != nil {
		t.Fatal(err)
	}
	e.fake.Advance(59 * time.Second)
	if _, err := e.c.ListCalendars(ctx); err != nil || e.fake.Count("token") != 1 {
		t.Fatalf("token reused before expiry: err=%v count=%d", err, e.fake.Count("token"))
	}
	e.fake.Advance(2 * time.Second)
	if _, err := e.c.ListCalendars(ctx); err != nil || e.fake.Count("token") != 2 {
		t.Fatalf("expired token not replaced: err=%v count=%d", err, e.fake.Count("token"))
	}
	// Google revokes tokens early: the 401 drops the cached token and the call is sent once more.
	e.fake.ExpireTokens()
	if _, err := e.c.ListCalendars(ctx); err != nil {
		t.Fatalf("revoked token not replaced: %v", err)
	}
	if e.fake.Count("token") != 3 || e.fake.Count("calendarList.list") != 5 {
		t.Fatalf("token=%d list=%d", e.fake.Count("token"), e.fake.Count("calendarList.list"))
	}
}

func TestA401AfterAFreshTokenIsReported(t *testing.T) {
	e := newEnv(t)
	e.fake.SetTokenLifetime(0) // every token Google issues is already expired
	_, err := e.c.ListCalendars(ctx)
	if kindOf(t, err) != google.KindAuth {
		t.Fatalf("err = %v", err)
	}
	if e.fake.Count("calendarList.list") > 2 {
		t.Fatal("client kept retrying")
	}
}

func TestConcurrentCallsShareOneToken(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.c.ListCalendars(ctx)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := e.fake.Count("token"); n != 1 {
		t.Fatalf("token requests = %d", n)
	}
}

func TestDomainWideDelegationSetsSubAndReachesUserCalendar(t *testing.T) {
	e := newEnv(t)
	e.fake.AllowDelegation(saEmail)
	asRiley := e.c.As(riley)
	if asRiley.Subject() != riley || e.c.Subject() != "" {
		t.Fatal("As changed the wrong client")
	}
	cals, err := asRiley.ListCalendars(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cals) != 1 || cals[0].ID != riley || !cals[0].Primary || !cals[0].Writable() {
		t.Fatalf("riley's calendars = %+v", cals)
	}
	if _, err := asRiley.InsertEvent(ctx, riley, timed("Client meeting", start, 30)); err != nil {
		t.Fatal(err)
	}
	claims := e.fake.Claims()
	if claims[len(claims)-1]["sub"] != riley {
		t.Fatalf("sub = %v", claims[len(claims)-1]["sub"])
	}
	// The service account and each user keep their own token in the shared cache.
	if _, err := e.c.ListCalendars(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := asRiley.ListCalendars(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.As(jordan).ListCalendars(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.fake.Count("token"); n != 3 {
		t.Fatalf("token requests = %d, want one each for riley, the service account and jordan", n)
	}
	for _, r := range e.fake.Requests() {
		if r.Op == "events.insert" && r.Principal != riley {
			t.Fatalf("insert ran as %q", r.Principal)
		}
	}
}

func TestDelegationNotAllowedIsAPlainError(t *testing.T) {
	e := newEnv(t)
	_, err := e.c.As(riley).ListCalendars(ctx)
	if kindOf(t, err) != google.KindDelegation {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), riley) || !strings.Contains(err.Error(), "domain-wide delegation") {
		t.Fatalf("message = %q", err.Error())
	}
	e.fake.AllowDelegation(saEmail)
	_, err = e.c.As("nobody@examplelaw.test").ListCalendars(ctx)
	if kindOf(t, err) != google.KindDelegation {
		t.Fatalf("unknown user err = %v", err)
	}
}

func TestBadKeysAreRefusedWithoutQuotingThem(t *testing.T) {
	var kf map[string]string
	e := newEnv(t)
	if err := json.Unmarshal(e.key, &kf); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"not json":      []byte("-----BEGIN PRIVATE KEY----- nope"),
		"wrong type":    mustJSON(t, with(kf, "type", "authorized_user")),
		"no pem":        mustJSON(t, with(kf, "private_key", "not a key")),
		"no email":      mustJSON(t, with(kf, "client_email", "")),
		"truncated pem": mustJSON(t, with(kf, "private_key", kf["private_key"][:120]+"\n-----END PRIVATE KEY-----\n")),
	}
	for name, raw := range cases {
		_, err := google.New(google.Config{Key: raw})
		if err == nil || kindOf(t, err) != google.KindKey {
			t.Fatalf("%s: err = %v", name, err)
		}
		if strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), "nope") {
			t.Fatalf("%s: error quotes the key: %q", name, err)
		}
	}
	// A key id Google doesn't know fails the signature check: an auth error, not a crash.
	c, err := google.New(google.Config{Key: mustJSON(t, with(kf, "private_key_id", "revoked")), HTTP: e.fake.Client(), BaseURL: e.fake.BaseURL(), TokenURL: e.fake.TokenURL(), Now: e.fake.Now})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListCalendars(ctx)
	if kindOf(t, err) != google.KindAuth || !strings.Contains(err.Error(), "Invalid JWT Signature") {
		t.Fatalf("err = %v", err)
	}
	// A clock far off from Google's makes the assertion's times unacceptable.
	c, _ = google.New(google.Config{Key: e.key, HTTP: e.fake.Client(), BaseURL: e.fake.BaseURL(), TokenURL: e.fake.TokenURL(), Now: func() time.Time { return start.Add(-3 * time.Hour) }})
	if _, err = c.ListCalendars(ctx); kindOf(t, err) != google.KindAuth {
		t.Fatalf("skewed clock err = %v", err)
	}
}

func TestTokenEndpointFailures(t *testing.T) {
	e := newEnv(t)
	e.fake.FailNetwork("token")
	_, err := e.c.ListCalendars(ctx)
	if kindOf(t, err) != google.KindNetwork {
		t.Fatalf("err = %v", err)
	}
	e.fake.Fail("token", 503, "temporarily_unavailable", "Try again")
	if _, err = e.c.ListCalendars(ctx); kindOf(t, err) != google.KindServer {
		t.Fatalf("err = %v", err)
	}
	if _, err = e.c.ListCalendars(ctx); err != nil {
		t.Fatalf("recovered call: %v", err)
	}
}

func TestOnlyTheFakeHostIsReachable(t *testing.T) {
	e := newEnv(t)
	// Google's real addresses, with the fake's host-locked transport: refused, never sent.
	c, err := google.New(google.Config{Key: e.key, HTTP: e.fake.Client(), Now: e.fake.Now})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListCalendars(ctx)
	if kindOf(t, err) != google.KindNetwork || !strings.Contains(errors.Unwrap(err).Error(), "refused") {
		t.Fatalf("err = %v / %v", err, errors.Unwrap(err))
	}
	if e.fake.Count("token") != 0 {
		t.Fatal("request reached the fake")
	}
}

func with(m map[string]string, k, v string) map[string]string {
	out := map[string]string{}
	for a, b := range m {
		out[a] = b
	}
	out[k] = v
	return out
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// blockToken holds every token request until release is closed.
type blockToken struct {
	next    http.RoundTripper
	entered chan struct{}
	release chan struct{}
}

func (b blockToken) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/token") {
		b.entered <- struct{}{}
		<-b.release
	}
	return b.next.RoundTrip(r)
}

// A slow sign-in for one caller doesn't hold others past their own context, and the
// sign-in still runs only once.
func TestWaitingForASignInRespectsContext(t *testing.T) {
	e := newEnv(t)
	bt := blockToken{next: e.fake.Client().Transport, entered: make(chan struct{}, 1), release: make(chan struct{})}
	c, err := google.New(google.Config{Key: e.key, HTTP: &http.Client{Transport: bt}, BaseURL: e.fake.BaseURL(), TokenURL: e.fake.TokenURL(), Now: e.fake.Now})
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() { _, err := c.ListCalendars(ctx); first <- err }()
	<-bt.entered
	waitCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.ListCalendars(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting caller err = %v", err)
	}
	close(bt.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListCalendars(ctx); err != nil || e.fake.Count("token") != 1 {
		t.Fatalf("err=%v tokens=%d", err, e.fake.Count("token"))
	}
}
