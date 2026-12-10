package google_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/calsync/google"
)

func TestErrorsMapToPlainMessages(t *testing.T) {
	e := newEnv(t)
	made, err := e.c.InsertEvent(ctx, firmCal, timed("Call", start, 30))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		status       int
		reason, msg  string
		kind         google.Kind
		plainContain string
	}{
		{429, "rateLimitExceeded", "Rate Limit Exceeded", google.KindRateLimit, "limiting requests"},
		{403, "userRateLimitExceeded", "User Rate Limit Exceeded", google.KindRateLimit, "limiting requests"},
		{403, "quotaExceeded", "Calendar usage limits exceeded.", google.KindRateLimit, "limiting requests"},
		{500, "backendError", "Backend Error", google.KindServer, "on its side"},
		{503, "backendError", "Backend Error", google.KindServer, "on its side"},
		{404, "notFound", "Not Found", google.KindNotFound, "can't find"},
		{400, "invalid", "Invalid value", google.KindInvalid, "turned down"},
		{409, "duplicate", "The requested identifier already exists.", google.KindConflict, "already has"},
		{403, "accessNotConfigured", "Access Not Configured. Calendar API has not been used in project 1 before or it is disabled.", google.KindAPIOff, "isn't turned on"},
		{403, "insufficientPermissions", "Insufficient Permission", google.KindScope, "calendar scope"},
		{412, "conditionNotMet", "Precondition Failed", google.KindPrecondition, "changed in Google Calendar"},
	}
	for _, tc := range cases {
		e.fake.Fail("events.get", tc.status, tc.reason, tc.msg)
		_, err := e.c.GetEvent(ctx, firmCal, made.ID)
		ge, ok := err.(*google.Error)
		if !ok || ge.Kind != tc.kind || ge.HTTPStatus != tc.status || ge.Reason != tc.reason || ge.Op != "events.get" {
			t.Fatalf("%d %s: err = %#v", tc.status, tc.reason, err)
		}
		if !strings.Contains(ge.Plain(), tc.plainContain) || !strings.HasSuffix(ge.Error(), "Google said: "+tc.msg) {
			t.Fatalf("%d %s: message = %q", tc.status, tc.reason, ge.Error())
		}
	}
	e.fake.FailNetwork("events.get")
	_, err = e.c.GetEvent(ctx, firmCal, made.ID)
	if kindOf(t, err) != google.KindNetwork || !strings.Contains(err.Error(), "couldn't reach Google") {
		t.Fatalf("network = %v", err)
	}
}

// Every message a person can see reads plainly: no em dashes, no double hyphens, no
// exclamation marks, none of the words the owner rejects.
func TestPlainMessagesFollowTheWritingRules(t *testing.T) {
	kinds := []google.Kind{google.KindAuth, google.KindDelegation, google.KindForbidden, google.KindNotFound, google.KindGone,
		google.KindFullSync, google.KindRateLimit, google.KindPrecondition, google.KindConflict, google.KindInvalid, google.KindServer,
		google.KindNetwork, google.KindKey, google.KindAPIOff, google.KindScope, google.KindNotification, google.KindTest, "other"}
	banned := []string{"—", "--", "!", "actually", "seamless", "robust", "leverage", "empower", "streamline", "delve", "navigate", "crucial", "vital", "elevate"}
	texts := []string{google.TestTitle}
	for _, k := range kinds {
		texts = append(texts, (&google.Error{Kind: k}).Plain())
	}
	for _, s := range texts {
		if s == "" {
			t.Fatal("empty message")
		}
		for _, b := range banned {
			if strings.Contains(strings.ToLower(s), b) {
				t.Fatalf("%q contains %q", s, b)
			}
		}
	}
}

// CAL-12: the key, the signed assertion and access tokens appear in no error, formatted
// value or Calendar API request.
func TestNoKeyOrTokenLeaks(t *testing.T) {
	e := newEnv(t)
	var kf map[string]string
	if err := json.Unmarshal(e.key, &kf); err != nil {
		t.Fatal(err)
	}
	pemBody := strings.Split(kf["private_key"], "\n")[1]
	var seen []string
	// Collect every error and formatted value this package can produce in a run.
	collect := func(v ...any) {
		for _, x := range v {
			if x != nil {
				seen = append(seen, fmt.Sprint(x), fmt.Sprintf("%+v", x), fmt.Sprintf("%#v", x))
			}
		}
	}
	collect(e.c, e.c.As(riley))
	_, err := e.c.As(riley).ListCalendars(ctx)
	collect(err)
	e.fake.ExpireTokens()
	_, err = e.c.InsertEvent(ctx, riley, timed("x", start, 30))
	collect(err)
	e.fake.Fail("token", 400, "invalid_grant", "Invalid JWT Signature.")
	e.fake.ExpireTokens()
	_, err = e.c.ListCalendars(ctx)
	collect(err)
	ch, _ := google.NewChannel()
	open, err := e.c.Watch(ctx, firmCal, publicAt, ch)
	collect(err, open, ch)
	seen = append(seen, fmt.Sprintf("%d %s %q %x", ch, ch, ch, ch))
	res, err := e.c.TestConnection(ctx, riley)
	collect(err, res)
	_, err = google.New(google.Config{Key: []byte(strings.Replace(string(e.key), "service_account", "x", 1))})
	collect(err)

	check := func(texts []string, secrets ...string) {
		t.Helper()
		for _, s := range texts {
			for _, secret := range secrets {
				if secret != "" && strings.Contains(s, secret) {
					t.Fatalf("%q leaked in %q", secret[:4], s)
				}
			}
		}
	}
	check(seen, pemBody, "PRIVATE KEY", "ya29.", "eyJ", ch.Token)
	// Calendar API calls carry the access token only in the Authorization header. The watch
	// body carries the channel token, which Google must have, so it isn't checked for that.
	var sent []string
	for _, r := range e.fake.Requests() {
		if r.Op == "token" && len(r.Body) != 0 {
			t.Fatal("fake recorded a token request body")
		}
		if r.Op != "token" {
			sent = append(sent, r.Path, r.Query.Encode(), string(r.Body))
		}
	}
	check(sent, pemBody, "PRIVATE KEY", "ya29.", "eyJ")
}

// Errors the client makes itself, with nothing sent to Google, never say "Google said"
// and never read as Google turning the request down.
func TestLocalErrorsNeverQuoteGoogle(t *testing.T) {
	e := newEnv(t)
	ch, err := google.NewChannel()
	if err != nil {
		t.Fatal(err)
	}
	_, watchErr := e.c.Watch(ctx, firmCal, "http://togavsu.examplelaw.test/push", ch)
	_, listErr := e.c.ListEvents(ctx, firmCal, google.ListOptions{SyncToken: "x", TimeMin: start})
	_, timeErr := (*google.EventTime)(nil).TimeIn(zone)
	for name, err := range map[string]error{"watch": watchErr, "list": listErr, "time": timeErr} {
		ge, ok := err.(*google.Error)
		if !ok || !ge.Local || ge.Kind != google.KindInvalid {
			t.Fatalf("%s: %#v", name, err)
		}
		for _, text := range []string{ge.Error(), ge.Plain()} {
			if strings.Contains(text, "Google said") || strings.Contains(text, "turned down") || text == "" {
				t.Fatalf("%s reads as Google's answer: %q", name, text)
			}
		}
	}
	if !strings.Contains(watchErr.Error(), "https") || !strings.Contains(listErr.Error(), "nothing was sent to Google") {
		t.Fatalf("watch %q list %q", watchErr, listErr)
	}
	if e.fake.Count("events.watch") != 0 || e.fake.Count("events.list") != 0 || e.fake.Count("token") != 0 {
		t.Fatal("a local error sent a request")
	}
}
