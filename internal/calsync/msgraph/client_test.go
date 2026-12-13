package msgraph_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph/msgraphfake"
)

const (
	jordan = "jordan.testwell@example.test"
	riley  = "riley.placeholder@example.test"
)

func newClient(t *testing.T, f *msgraphfake.Server, mutate ...func(*msgraph.Config)) *msgraph.Client {
	t.Helper()
	cfg := msgraph.Config{
		TenantID: msgraphfake.TenantID, ClientID: msgraphfake.ClientID, ClientSecret: msgraphfake.ClientSecret,
		HTTPClient: f.Client(), Now: f.Now,
	}
	for _, m := range mutate {
		m(&cfg)
	}
	c, err := msgraph.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func kindOf(err error) msgraph.Kind {
	var e *msgraph.Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

func TestFakeClientRefusesOutsideHosts(t *testing.T) {
	f := msgraphfake.New(t)
	for _, u := range []string{"https://example.com/", "https://graph.microsoft.com.example.com/v1.0/users", "http://graph.microsoft.com/v1.0/users"} {
		if _, err := f.Client().Get(u); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("%s reached: %v", u, err)
		}
	}
}

func TestTokenIsCachedAndFetchedAgainAfterExpiry(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	for range 3 {
		if _, err := c.ListCalendars(ctx, jordan); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.TokenRequests(); n != 1 {
		t.Fatalf("token requests %d, want 1 cached", n)
	}
	f.Advance(59 * time.Minute)
	if _, err := c.ListCalendars(ctx, jordan); err != nil || f.TokenRequests() != 1 {
		t.Fatalf("token still good: %v %d", err, f.TokenRequests())
	}
	f.Advance(time.Minute)
	if _, err := c.ListCalendars(ctx, jordan); err != nil {
		t.Fatal(err)
	}
	if n := f.TokenRequests(); n != 2 {
		t.Fatalf("expired token not replaced: %d", n)
	}
	// A token Graph rejects before its expiry (secret rotated) is replaced
	// once and the call goes through.
	f.RevokeTokens()
	if _, err := c.ListCalendars(ctx, jordan); err != nil {
		t.Fatal(err)
	}
	if n := f.TokenRequests(); n != 3 {
		t.Fatalf("revoked token not replaced: %d", n)
	}
	for _, r := range f.Requests() {
		if r.Host == msgraphfake.LoginHost {
			if !strings.Contains(r.Body, "grant_type=client_credentials") || !strings.Contains(r.Body, "scope=https%3A%2F%2Fgraph.microsoft.com%2F.default") || r.Path != "/"+msgraphfake.TenantID+"/oauth2/v2.0/token" {
				t.Fatalf("token request %+v", r)
			}
		}
	}
}

func TestAPersistent401IsAnAuthErrorAfterOneRetry(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	f.Fail(msgraphfake.Fault{Host: msgraphfake.GraphHost, Status: 401, Code: "InvalidAuthenticationToken", Message: "Access token validation failure."})
	_, err := c.ListCalendars(context.Background(), jordan)
	if !errors.Is(err, msgraph.ErrAuth) {
		t.Fatalf("want auth error, got %v", err)
	}
	graph := 0
	for _, r := range f.Requests() {
		if r.Host == msgraphfake.GraphHost {
			graph++
		}
	}
	if graph != 2 || f.TokenRequests() != 2 {
		t.Fatalf("graph %d token %d, want one retry with a new token", graph, f.TokenRequests())
	}
}

func TestTokenErrorsArePlain(t *testing.T) {
	f := msgraphfake.New(t)
	ctx := context.Background()
	cases := []struct {
		name string
		cfg  func(*msgraph.Config)
		pre  func()
		want string
		code string
	}{
		{"wrong secret", func(c *msgraph.Config) { c.ClientSecret = "synthetic-wrong-secret" }, nil, "didn't accept the client secret", "AADSTS7000215"},
		{"wrong tenant", func(c *msgraph.Config) { c.TenantID = "00000000-0000-4000-8000-000000000bad" }, nil, "couldn't find that tenant id", "AADSTS90002"},
		{"wrong client", func(c *msgraph.Config) { c.ClientID = "00000000-0000-4000-8000-000000000bad" }, nil, "couldn't find that client id", "AADSTS700016"},
		{"expired secret", nil, func() { f.SetSecretExpired(true) }, "client secret has expired", "AADSTS7000222"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.pre != nil {
				tc.pre()
				defer f.SetSecretExpired(false)
			}
			var muts []func(*msgraph.Config)
			if tc.cfg != nil {
				muts = append(muts, tc.cfg)
			}
			_, err := newClient(t, f, muts...).ListCalendars(ctx, jordan)
			var e *msgraph.Error
			if !errors.As(err, &e) || e.Kind != msgraph.KindAuth || e.Code != tc.code || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Microsoft said: AADSTS") {
				t.Fatalf("got %#v %v", e, err)
			}
			if strings.Contains(err.Error(), "secret-") || strings.Contains(err.Error(), msgraphfake.ClientSecret) {
				t.Fatal("error holds a secret")
			}
		})
	}
}

func TestConfigChecks(t *testing.T) {
	base := msgraph.Config{TenantID: "t", ClientID: "c", ClientSecret: "s"}
	for _, tc := range []struct {
		tenant string
		kind   msgraph.Kind
	}{
		{"consumers", msgraph.KindPersonalAccount},
		{"9188040d-6c67-4c5b-b112-36a304b66dad", msgraph.KindPersonalAccount},
		{"common", msgraph.KindConfig},
		{"organizations", msgraph.KindConfig},
		{"", msgraph.KindConfig},
		{"x/../y", msgraph.KindConfig},
	} {
		cfg := base
		cfg.TenantID = tc.tenant
		if _, err := msgraph.New(cfg); kindOf(err) != tc.kind {
			t.Fatalf("%q: %v", tc.tenant, err)
		}
	}
	cfg := base
	cfg.ClientSecret = ""
	if _, err := msgraph.New(cfg); kindOf(err) != msgraph.KindConfig {
		t.Fatal(err)
	}
}

func TestPersonalMicrosoftAccountsGetAClearError(t *testing.T) {
	f := msgraphfake.New(t)
	f.AddUserWithoutMailbox("avery.sample@example.test")
	c := newClient(t, f)
	ctx := context.Background()
	for _, u := range []string{"avery.sample@outlook.com", "avery.sample@hotmail.co.uk", "avery.sample@live.fr", "avery.sample@outlook.com.au", "avery.sample@example.test"} {
		_, err := c.ListCalendars(ctx, u)
		if !errors.Is(err, msgraph.ErrPersonalAccount) || !strings.Contains(err.Error(), "Personal Microsoft accounts") || !strings.Contains(err.Error(), "iCal feed") {
			t.Fatalf("%s: %v", u, err)
		}
	}
	// A firm's own host that starts with "outlook." isn't a personal domain.
	if _, err := c.ListCalendars(ctx, "avery.sample@outlook.example.test"); !errors.Is(err, msgraph.ErrUserNotFound) {
		t.Fatalf("firm domain: %v", err)
	}
	for _, r := range f.Requests() {
		if strings.Contains(r.Path, "outlook.com") || strings.Contains(r.Path, "hotmail") || strings.Contains(r.Path, "live.fr") {
			t.Fatalf("personal account reached Graph: %s", r.Path)
		}
	}
}

func TestListCalendarsFollowsNextLink(t *testing.T) {
	f := msgraphfake.New(t)
	f.SetPageSize(2)
	f.AddCalendar(jordan, "Court dates")
	f.AddCalendar(jordan, "Example Law LLC")
	f.AddCalendar(jordan, "Travel")
	cals, err := newClient(t, f).ListCalendars(context.Background(), jordan)
	if err != nil {
		t.Fatal(err)
	}
	if len(cals) != 4 || cals[0].Name != "Calendar" || !cals[0].IsDefaultCalendar || cals[3].Name != "Travel" || cals[1].Owner.Address != jordan {
		t.Fatalf("calendars %+v", cals)
	}
}

func TestGraphErrorsMapToPlainMessages(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	if _, err := c.ListCalendars(ctx, "nobody@example.test"); !errors.Is(err, msgraph.ErrUserNotFound) || !strings.Contains(err.Error(), "couldn't find that user") {
		t.Fatalf("unknown user: %v", err)
	}
	if _, err := c.GetEvent(ctx, jordan, "AAMkADmissing", "AAMkADnone"); !errors.Is(err, msgraph.ErrNotFound) {
		t.Fatalf("unknown calendar: %v", err)
	}
	f.SetConsented(false)
	_, err := c.ListCalendars(ctx, jordan)
	if !errors.Is(err, msgraph.ErrPermission) || !strings.Contains(err.Error(), "Calendars.ReadWrite") || !strings.Contains(err.Error(), "Microsoft said: Access is denied") {
		t.Fatalf("no consent: %v", err)
	}
	f.SetConsented(true)
	f.Fail(msgraphfake.Fault{Host: msgraphfake.GraphHost, Status: 429, Code: "ApplicationThrottled", Message: "Application is over its MailboxConcurrency limit.", RetryAfter: "30", Times: 1})
	_, err = c.ListCalendars(ctx, jordan)
	var e *msgraph.Error
	if !errors.As(err, &e) || e.Kind != msgraph.KindThrottled || e.RetryAfter != 30*time.Second {
		t.Fatalf("throttle: %#v", err)
	}
	f.Fail(msgraphfake.Fault{Host: msgraphfake.GraphHost, Status: 500, Code: "generalException", Message: "General exception while processing.", Times: 1})
	if _, err = c.ListCalendars(ctx, jordan); kindOf(err) != msgraph.KindProvider || !strings.Contains(err.Error(), "General exception") {
		t.Fatalf("500: %v", err)
	}
}

// CAL-12: the client secret goes only to the token endpoint in the form
// body, the access token only to Graph in the Authorization header, and
// neither shows up in an error, a printed config or a log line.
func TestCAL12SecretAndTokenStayOutOfEverythingElse(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)
	var errs []error
	ev, err := c.CreateEvent(ctx, jordan, cal, msgraph.EventInput{TogavsuID: "evt-1", Subject: "Hearing", Start: f.Now(), End: f.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.SyncDelta(ctx, jordan, cal, msgraph.WindowAround(f.Now(), 30, 365), "", msgraph.DeltaOptions{})
	errs = append(errs, err)
	f.Fail(msgraphfake.Fault{Method: "PATCH", Status: 400, Code: "ErrorInvalidRequest", Message: "Bad request.", Times: 1})
	_, err = c.PatchEvent(ctx, jordan, cal, ev.ID, msgraph.EventInput{Subject: "x", Start: f.Now(), End: f.Now()})
	errs = append(errs, err)
	_, err = newClient(t, f, func(c *msgraph.Config) { c.ClientSecret = "synthetic-wrong-secret" }).ListCalendars(ctx, jordan)
	errs = append(errs, err)

	var tokens []string
	for _, r := range f.Requests() {
		if a := r.Header.Get("Authorization"); a != "" {
			tokens = append(tokens, strings.TrimPrefix(a, "Bearer "))
		}
	}
	if len(tokens) == 0 {
		t.Fatal("no tokens seen")
	}
	for _, r := range f.Requests() {
		inBody := strings.Contains(r.Body, msgraphfake.ClientSecret)
		if inBody != (r.Host == msgraphfake.LoginHost && !strings.Contains(r.Body, "wrong")) {
			t.Fatalf("secret in %s %s body=%v", r.Host, r.Path, inBody)
		}
		where := r.Path + "?" + r.RawQuery + r.Body
		for _, tok := range tokens {
			if strings.Contains(where, tok) {
				t.Fatalf("token in %s %s", r.Host, r.Path)
			}
		}
		if r.Host == msgraphfake.LoginHost && r.Header.Get("Authorization") != "" {
			t.Fatal("bearer token sent to the login host")
		}
	}
	var logs bytes.Buffer
	cfg := msgraph.Config{TenantID: msgraphfake.TenantID, ClientID: msgraphfake.ClientID, ClientSecret: msgraphfake.ClientSecret}
	slog.New(slog.NewTextHandler(&logs, nil)).Info("config", "cfg", cfg)
	slog.New(slog.NewTextHandler(&logs, nil)).Info("client", "c", c)
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("client", "c", c)
	holder := struct{ C *msgraph.Client }{c}
	printed := fmt.Sprintf("%v %+v %#v %s %v %+v %#v %+v", cfg, cfg, cfg, cfg, c, c, c, holder) + logs.String()
	for _, err := range errs {
		if err != nil {
			printed += err.Error()
		}
	}
	for _, s := range append(tokens, msgraphfake.ClientSecret, "synthetic-wrong-secret") {
		if strings.Contains(printed, s) {
			t.Fatalf("leaked %q in %s", s, printed)
		}
	}
}

func TestPagingLinksOutsideGraphAreRefused(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	for _, link := range []string{
		"https://graph.example.test/v1.0/users/x/calendars/y/calendarView/delta?$deltatoken=a",
		"http://graph.microsoft.com/v1.0/users/x/calendarView/delta?$deltatoken=a",
		"https://user@graph.microsoft.com/v1.0/users/x/calendarView/delta?$deltatoken=a",
		"https://graph.microsoft.com/beta/users/x/calendarView/delta?$deltatoken=a",
	} {
		if _, err := c.Delta(context.Background(), jordan, "cal", msgraph.Window{}, link, msgraph.DeltaOptions{}); kindOf(err) != msgraph.KindBadLink {
			t.Fatalf("%s: %v", link, err)
		}
	}
	if len(f.Requests()) != 0 {
		t.Fatal("a refused link was requested")
	}
}

func TestNetworkFailureIsPlain(t *testing.T) {
	c, err := msgraph.New(msgraph.Config{
		TenantID: msgraphfake.TenantID, ClientID: msgraphfake.ClientID, ClientSecret: msgraphfake.ClientSecret,
		HTTPClient: &http.Client{Transport: refuseAll{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListCalendars(context.Background(), jordan); kindOf(err) != msgraph.KindNetwork || !strings.Contains(err.Error(), "couldn't reach Microsoft") {
		t.Fatal(err)
	}
}

type refuseAll struct{}

func (refuseAll) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("test transport refuses " + r.URL.Host)
}

// A caller waiting while another caller fetches a token gives up when its
// own context ends.
func TestTokenWaitHonoursContext(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})
	f := msgraphfake.New(t)
	inner := f.Client().Transport
	hold := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == msgraphfake.LoginHost {
			close(entered)
			<-release
		}
		return inner.RoundTrip(r)
	})}
	c := newClient(t, f, func(cfg *msgraph.Config) { cfg.HTTPClient = hold })
	first := make(chan error, 1)
	go func() {
		_, err := c.ListCalendars(context.Background(), jordan)
		first <- err
	}()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.ListCalendars(ctx, jordan); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting caller: %v", err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if f.TokenRequests() != 1 {
		t.Fatal(f.TokenRequests())
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
