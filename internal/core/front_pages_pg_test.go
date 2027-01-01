package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestClientsMeetTheFirm walks what a client meets before the portal: the invitation with
// the firm's own note, signing in, choosing a password, and a forgotten one. Every page
// and email is the firm's, and none names Togavsu or asks the client to copy a token.
func TestClientsMeetTheFirm(t *testing.T) {
	f := newFin(t)
	const note = "Our client portal has moved, and your old password no longer works."
	for key, v := range map[string]string{"firm.name": "Example Law LLC", "firm.phone": "+15735550100", "firm.email": "attorney@firm.example", "firm.client_email": "office@firm.example", "client_access.invitation_note": note} {
		f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": v})
	}
	const email = "moved@client.example"
	_, contact := f.matter("Moved Estate", email, nil)
	f.staff.must(http.StatusOK, "POST", "/api/v1/client-access", map[string]any{"contact_id": contact})
	firmOnly := func(what, text string) string {
		t.Helper()
		// A refused entry's answer is shown under a policy that takes no inline styles.
		if strings.Contains(text, "<style") || strings.Contains(text, "style=") {
			t.Errorf("%s has inline styles", what)
		}
		if strings.Contains(text, "attorney@firm.example") {
			t.Errorf("%s has the firm email, not the one for clients", what)
		}
		if !strings.Contains(text, "Example Law LLC") || strings.Contains(text, "Togavsu") || strings.Contains(text, "/api/") {
			t.Errorf("%s isn't the firm's: %s", what, text)
		}
		return text
	}
	mail := func() string {
		t.Helper()
		got := f.smtp.to(email)
		if len(got) == 0 {
			t.Fatal("no mail")
		}
		return got[len(got)-1].Data
	}
	invite := firmOnly("the invitation", mail())
	for _, want := range []string{note, "https://firm.example/login", "Email: " + email, "call (573) 555-0100 or email office@firm.example"} {
		if !strings.Contains(invite, want) {
			t.Errorf("the invitation lacks %q: %s", want, invite)
		}
	}
	temp := regexp.MustCompile(`Temporary password: (\S+)`).FindStringSubmatch(invite)[1]

	c := newClient(t, f.srv.URL)
	signIn := firmOnly("sign-in", c.must(http.StatusOK, "GET", "/login", nil).body)
	if !strings.Contains(signIn, "Sign in to your client portal") || !strings.Contains(signIn, "Work at the firm?") || !strings.Contains(signIn, `href="tel:&#43;15735550100"`) {
		t.Errorf("sign-in page: %s", signIn)
	}
	old := c.do("POST", "/login", url.Values{"email": {email}, "password": {"the password they used before"}})
	if old.code != http.StatusUnauthorized || !strings.Contains(firmOnly("an old password", old.body), "Use the temporary password we emailed you") {
		t.Errorf("an old password: %d %s", old.code, old.body)
	}
	if r := c.do("POST", "/login", url.Values{"email": {email}, "password": {temp}}); r.loc != "/portal/security" {
		t.Fatalf("the temporary password leads to %q", r.loc)
	}
	firmOnly("the first password", c.must(http.StatusOK, "GET", "/portal/security", nil).body)

	forgot := newClient(t, f.srv.URL)
	firmOnly("forgot", forgot.must(http.StatusOK, "GET", "/recover", nil).body)
	firmOnly("forgot, sent", forgot.do("POST", "/recover", url.Values{"email": {email}}).body)
	f.app.waitRecovery()
	reset := firmOnly("the reset email", mail())
	link := regexp.MustCompile(`https://firm\.example(/recover/confirm\?token=(\S+))`).FindStringSubmatch(reset)
	if link == nil || !strings.Contains(reset, "Subject: Reset your Example Law LLC password") || !strings.Contains(reset, "within 15 minutes") {
		t.Fatalf("the reset email: %s", reset)
	}
	page := forgot.must(http.StatusOK, "GET", link[1], nil)
	if !strings.Contains(firmOnly("the reset page", page.body), `type="hidden" name="token" value="`+link[2]+`"`) {
		t.Errorf("the link doesn't fill in its token: %s", page.body)
	}
	form := func(a, b string) url.Values {
		return url.Values{"token": {link[2]}, "new_password": {a}, "confirm_password": {b}}
	}
	if r := forgot.do("POST", "/recover/confirm", form("a few words to remember", "other words to remember")); r.code != http.StatusBadRequest || !strings.Contains(r.body, "match") {
		t.Errorf("two different passwords: %d %s", r.code, r.body)
	}
	if r := forgot.do("POST", "/recover/confirm", form("a few words to remember", "a few words to remember")); r.code != http.StatusSeeOther || r.loc != "/login?reset=1" {
		t.Fatalf("a new password: %d %q %s", r.code, r.loc, r.body)
	}
	if r := forgot.must(http.StatusOK, "GET", "/login?reset=1", nil); !strings.Contains(r.body, "Your password is changed.") {
		t.Errorf("after a reset: %s", r.body)
	}
	if r := forgot.do("POST", "/recover/confirm", form("a few words to remember", "a few words to remember")); r.code != http.StatusUnauthorized || !strings.Contains(r.body, "Send me a new link") {
		t.Errorf("the link a second time: %d %s", r.code, r.body)
	}
	if r := forgot.do("POST", "/login", url.Values{"email": {email}, "password": {"a few words to remember"}}); r.loc != "/portal" {
		t.Errorf("signing in with the new password leads to %q", r.loc)
	}
}

// TestFirmEmailFor keeps the help email for clients out of the firm's papers.
func TestFirmEmailFor(t *testing.T) {
	set := map[string]string{"firm.email": "attorney@firm.example", "firm.client_email": "office@firm.example"}
	get := func(key string) string { return set[key] }
	client, staff := []domain.Role{domain.RoleClient}, []domain.Role{domain.RoleStaff}
	for _, x := range []struct {
		who  string
		p    domain.Principal
		want string
	}{
		{"a client", domain.Principal{Roles: client}, "office@firm.example"},
		{"the portal for a client", domain.Principal{Roles: client, ModuleID: "client-portal"}, "office@firm.example"},
		{"the portal's preview for staff", domain.Principal{Roles: staff, ModuleID: "client-portal"}, "office@firm.example"},
		{"intake's public pages", domain.Principal{Roles: staff, ModuleID: "intake"}, "office@firm.example"},
		{"staff", domain.Principal{Roles: staff}, "attorney@firm.example"},
		{"documents", domain.Principal{Roles: staff, ModuleID: "documents"}, "attorney@firm.example"},
		{"discovery", domain.Principal{Roles: staff, ModuleID: "discovery"}, "attorney@firm.example"},
	} {
		if got := firmEmailFor(x.p, get); got != x.want {
			t.Errorf("%s gets %s", x.who, got)
		}
	}
	delete(set, "firm.client_email")
	if got := firmEmailFor(domain.Principal{Roles: client}, get); got != "attorney@firm.example" {
		t.Errorf("with no help email set a client gets %s", got)
	}
}

func TestInWords(t *testing.T) {
	for d, want := range map[time.Duration]string{15 * time.Minute: "15 minutes", time.Minute: "1 minute", time.Hour: "1 hour", 90 * time.Minute: "90 minutes", 2 * time.Hour: "2 hours"} {
		if got := inWords(d); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
}
