package core

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A client chooses their own password on the one-use address their booking page was given,
// is signed in with it, and goes where the page asked, inside the portal only.
func TestClientChoosesFirstPasswordOnPostgres(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	grant := func(email string) (string, string) {
		t.Helper()
		matter, _ := x.matter("First password "+email, "", nil)
		c := x.staff.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Avery", "family_name": "Sample"})
		contact := str(t, c.json, "id")
		x.staff.must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{"contact_id": contact, "email": email, "primary": true})
		x.admin.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": matter, "contact_id": contact, "role": "client"})
		r := x.staff.must(http.StatusOK, "POST", "/api/v1/client-access", map[string]any{"contact_id": contact})
		if _, ok := r.json["choose_password_path"]; ok {
			t.Fatal("a staff grant answered with the client's own link")
		}
		user := str(t, r.json, "user_id")
		token, err := x.app.Identity.OfferFirstPassword(ctx, domain.ID(user))
		if err != nil {
			t.Fatal(err)
		}
		return user, token
	}
	user, token := grant("first@example.com")
	browser := newClient(t, x.srv.URL)
	page := browser.must(http.StatusOK, "GET", firstPasswordPath+"?"+url.Values{"token": {token}, "next": {"/portal/intake/questionnaire?a=b"}}.Encode(), nil)
	for _, want := range []string{token, `value="/portal/intake/questionnaire?a=b"`, "Choose a password"} {
		if !strings.Contains(page.body, want) {
			t.Fatalf("the page lacks %q", want)
		}
	}
	form := func(token, a, b, next string) url.Values {
		return url.Values{"token": {token}, "next": {next}, "new_password": {a}, "confirm_password": {b}}
	}
	const chosen = "a few synthetic words"
	if r := browser.do("POST", firstPasswordPath, form(token, chosen, "other words here", "")); r.code != http.StatusBadRequest || !strings.Contains(r.body, "match") {
		t.Fatalf("two passwords: %d", r.code)
	}
	if r := browser.do("POST", firstPasswordPath, form(token, "short", "short", "")); r.code != http.StatusBadRequest {
		t.Fatalf("a short password: %d", r.code)
	}
	if r := browser.do("POST", firstPasswordPath, form(token, chosen, chosen, "/portal/intake/questionnaire?a=b")); r.code != http.StatusSeeOther || r.loc != "/portal/intake/questionnaire?a=b" {
		t.Fatalf("chosen: %d %q %s", r.code, r.loc, r.body)
	}
	if me := browser.must(http.StatusOK, "GET", "/api/v1/me", nil); str(t, me.json, "id") != user {
		t.Fatalf("signed in as %s", me.body)
	}
	// The address works once, and nobody with a password of their own gets another.
	if r := newClient(t, x.srv.URL).do("POST", firstPasswordPath, form(token, "another set of words", "another set of words", "")); r.code == http.StatusSeeOther {
		t.Fatal("the link worked twice")
	}
	if _, err := x.app.Identity.OfferFirstPassword(ctx, domain.ID(user)); err == nil {
		t.Fatal("offered a first password to someone who has one")
	}
	_, token = grant("second@example.com")
	for _, next := range []string{"https://elsewhere.example/portal/", "//elsewhere.example/portal/x", "/portal/../admin", "/admin", "javascript:alert(1)", ""} {
		if got := portalPath(next); got != "/portal" {
			t.Fatalf("%q leads to %q", next, got)
		}
	}
	// Someone already signed in on this browser is told that going on signs them out.
	if r := x.staff.must(http.StatusOK, "GET", firstPasswordPath+"?token="+url.QueryEscape(token), nil); !strings.Contains(r.body, "This browser is signed in as") {
		t.Fatal("staff aren't told the page changes who is signed in")
	}
}
