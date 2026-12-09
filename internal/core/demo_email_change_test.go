//go:build demo

package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/demo"
)

// TestPublicDemoEmailChangeLockedUpFront: the accounts behind the demo sign-in buttons
// get the demo-locked message at the request step, on My profile (before the password
// is checked) and on the API, so no token goes out for a change confirm would refuse.
func TestPublicDemoEmailChangeLockedUpFront(t *testing.T) {
	a := sampleApp(t)
	setupSample(t, a)
	if _, err := a.LoadSampleFirm(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := demoRequest(a, "POST", "/demo/sign-in/Staff", "", nil, "")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("demo sign-in: %d %s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	var csrf string
	for _, c := range cookies {
		if c.Name != sessionCookie {
			csrf = c.Value
		}
	}
	form := url.Values{"csrf": {csrf}, "email": {"visitor@fictional.example.test"}, "current_password": {"a guess"}}
	r := httptest.NewRequest("POST", "/me/email-change", strings.NewReader(form.Encode()))
	r.RemoteAddr = "8.8.8.8:51000"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		r.AddCookie(c)
	}
	page := httptest.NewRecorder()
	a.Handler().ServeHTTP(page, r)
	loc, err := url.Parse(page.Header().Get("Location"))
	if page.Code != http.StatusSeeOther || err != nil {
		t.Fatalf("My profile request: %d %s", page.Code, page.Body.String())
	}
	if msg := loc.Query().Get("error"); !strings.Contains(msg, demo.Locked) {
		t.Fatalf("My profile request: %q", msg)
	}
	api := demoRequest(a, "POST", "/api/v1/me/email-change", `{"email":"visitor@fictional.example.test"}`, cookies, csrf)
	if api.Code != http.StatusForbidden || !strings.Contains(api.Body.String(), demo.Locked) {
		t.Fatalf("API request: %d %s", api.Code, api.Body.String())
	}
	if actionCount(t, a, "user.email_change_requested") != 0 {
		t.Fatal("a demo button account's email change request went through")
	}
}
