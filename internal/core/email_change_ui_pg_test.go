package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// TestEmailChangeOnMyProfile drives the Change email forms on My profile: a wrong
// current password is refused, the token goes to the new address, the email holds until
// the token is pasted, a bad or foreign token is refused, the old address gets a notice,
// and both steps publish the same events as the API.
func TestEmailChangeOnMyProfile(t *testing.T) {
	x := newExt(t)
	const next = "sam.screen@firm.example"
	const old, pw = "sam@firm.example", "synthetic-password-Sam Staff"
	page := x.staff.must(http.StatusOK, "GET", "/me/profile", nil).body
	for _, want := range []string{`action="/me/email-change"`, `action="/me/email-change/confirm"`, "Change email", `id="ec-cur" name="current_password"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("My profile is missing %q", want)
		}
	}
	if strings.Contains(page, "can't change your email") {
		t.Fatal("My profile still says it can't change the email")
	}
	before := str(t, x.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "email")
	errOf := func(r resp) string {
		u, err := url.Parse(r.loc)
		if err != nil {
			t.Fatal(err)
		}
		return u.Query().Get("error")
	}
	post := func(c *client, path string, v url.Values) resp {
		v.Set("csrf", c.csrf)
		return c.must(http.StatusSeeOther, "POST", path, v)
	}

	if r := x.staff.do("POST", "/me/email-change", url.Values{"email": {next}, "current_password": {pw}}, "X-CSRF-Token", ""); r.code != http.StatusForbidden {
		t.Fatalf("no CSRF field: %d %s %s", r.code, r.loc, r.body)
	}
	for _, wrong := range []string{"", "not-the-password"} {
		if msg := errOf(post(x.staff, "/me/email-change", url.Values{"email": {next}, "current_password": {wrong}})); msg != "the current password is not correct" {
			t.Fatalf("password %q: %q", wrong, msg)
		}
	}
	if len(x.smtp.to(next)) != 0 {
		t.Fatal("a token went out without the current password")
	}
	if msg := errOf(post(x.staff, "/me/email-change", url.Values{"email": {adminEmail}, "current_password": {pw}})); !strings.Contains(msg, "another user") {
		t.Fatalf("another user's address: %q", msg)
	}
	asked := post(x.staff, "/me/email-change", url.Values{"email": {"Sam.Screen@firm.example"}, "current_password": {pw}})
	if msg := errOf(asked); msg != "" {
		t.Fatalf("request refused: %s", msg)
	}
	if !strings.Contains(asked.loc, "notice=") {
		t.Fatalf("no notice after the request: %s", asked.loc)
	}
	if got := str(t, x.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "email"); got != before {
		t.Fatalf("email changed before confirmation: %s", got)
	}
	var token string
	for _, m := range x.smtp.to(next) {
		if tok := regexp.MustCompile(`Confirmation token: (\S+)`).FindStringSubmatch(m.Data); tok != nil {
			token = tok[1]
		}
		if !strings.Contains(m.Data, "My profile") {
			t.Fatalf("the mail doesn't point to My profile: %s", m.Data)
		}
	}
	if token == "" {
		t.Fatalf("no verification mail reached %s", next)
	}
	if msg := errOf(post(x.staff, "/me/email-change/confirm", url.Values{"token": {""}})); !strings.Contains(msg, "paste the token") {
		t.Fatalf("empty token: %q", msg)
	}
	if msg := errOf(post(x.staff, "/me/email-change/confirm", url.Values{"token": {"forged.token"}})); msg == "" {
		t.Fatal("a forged token was accepted")
	}
	if msg := errOf(post(x.atty, "/me/email-change/confirm", url.Values{"token": {token}})); !strings.Contains(msg, "another user") {
		t.Fatalf("another user's token: %q", msg)
	}
	done := post(x.staff, "/me/email-change/confirm", url.Values{"token": {" " + token + " "}})
	if msg := errOf(done); msg != "" {
		t.Fatalf("confirm refused: %s", msg)
	}
	if got := str(t, x.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "email"); got != next {
		t.Fatalf("email after confirm: %s", got)
	}
	notices := 0
	for _, m := range x.smtp.to(old) {
		if strings.Contains(m.Data, "Your Togavsu email changed") {
			notices++
			if !strings.Contains(m.Data, next) || !strings.Contains(m.Data, "contact your Togavsu admin") {
				t.Fatalf("the old address's notice: %s", m.Data)
			}
		}
	}
	if notices != 1 {
		t.Fatalf("the old address got %d change notices", notices)
	}
	if msg := errOf(post(x.staff, "/me/email-change/confirm", url.Values{"token": {token}})); msg == "" {
		t.Fatal("the token worked twice")
	}
	if actionCount(t, x.app, "user.email_change_requested") != 1 || actionCount(t, x.app, "user.updated") == 0 {
		t.Fatal("the screen didn't publish the email change events")
	}
}
