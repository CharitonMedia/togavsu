package core

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

var temporaryRe = regexp.MustCompile(`id="temporary-secret">([^<]+)<`)

const samEmail = "sam@firm.example"

// helpWith posts the "Help them sign in" panel as c.
func helpWith(c *client, id, what, password string) resp {
	c.t.Helper()
	return c.do("POST", "/admin/users/"+id+"/sign-in-help", url.Values{"csrf": {c.csrf}, "what": {what}, "password": {password}})
}

func signInPage(t *testing.T, base, email, password string) (*client, resp) {
	t.Helper()
	c := newClient(t, base)
	return c, c.do("POST", "/login", url.Values{"email": {email}, "password": {password}})
}

// sentBack reports the error a form was sent back with.
func sentBack(t *testing.T, r resp) string {
	t.Helper()
	u, err := url.Parse(r.loc)
	if err != nil || r.code != http.StatusSeeOther {
		t.Fatalf("not sent back: %d %q %.300s", r.code, r.loc, r.body)
	}
	return u.Query().Get("error")
}

// An admin gives a locked-out person a temporary password: it opens nothing until they
// choose their own, on a page and in the API alike.
func TestPGTemporaryPasswordForStaff(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	base, own := d.srv.URL, testkit.UserPassword("Sam Staff")
	page := "/admin/users/" + d.staffID
	for range 5 {
		signInPage(t, base, samEmail, "synthetic-wrong-password")
	}
	if _, r := signInPage(t, base, samEmail, own); !strings.Contains(r.body, "locked") {
		t.Fatalf("five wrong passwords did not lock the account: %d %.300s", r.code, r.body)
	}
	if body := d.admin.must(http.StatusOK, "GET", page, nil).body; !strings.Contains(body, "Locked out") || !strings.Contains(body, `value="unlock"`) {
		t.Fatal("the user page does not show the lock")
	}

	// Only an admin, only with their own password, and never on themselves.
	if r := helpWith(d.staff, d.attyID, "temporary_password", own); r.code != http.StatusForbidden {
		t.Fatalf("staff set a temporary password: %d", r.code)
	}
	if msg := sentBack(t, helpWith(d.admin, d.staffID, "temporary_password", "synthetic-wrong-password")); msg != "your password is not correct" {
		t.Fatalf("wrong admin password: %q", msg)
	}
	if msg := sentBack(t, helpWith(d.admin, d.adminID, "temporary_password", testkit.AdminPassword)); !strings.Contains(msg, "My profile") {
		t.Fatalf("an admin helped themselves: %q", msg)
	}
	d.staff.must(http.StatusOK, "GET", "/api/v1/me", nil) // nothing changed so far

	issued := d.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "sam's agent", "owner_user_id": d.staffID, "scopes": []string{"matters:read"}})
	agent := newClient(t, base)
	agent.bearer = str(t, issued.json, "secret")
	agent.must(http.StatusOK, "GET", "/api/v1/matters", nil)
	before, err := d.app.Users.Get(context.Background(), domain.ID(d.staffID))
	if err != nil {
		t.Fatal(err)
	}

	r := helpWith(d.admin, d.staffID, "temporary_password", testkit.AdminPassword)
	m := temporaryRe.FindStringSubmatch(r.body)
	if r.code != http.StatusOK || m == nil {
		t.Fatalf("no temporary password on the page: %d %.600s", r.code, r.body)
	}
	temp := html.UnescapeString(m[1])
	if strings.Contains(d.admin.must(http.StatusOK, "GET", page, nil).body, temp) {
		t.Fatal("the temporary password shows a second time")
	}
	if got := d.staff.do("GET", "/api/v1/me", nil); got.code != http.StatusUnauthorized {
		t.Fatalf("an old session survived: %d", got.code)
	}
	if _, old := signInPage(t, base, samEmail, own); old.code == http.StatusSeeOther {
		t.Fatal("the old password still works")
	}

	// An edit that read the user a moment earlier doesn't take the hold off.
	if err := d.app.Users.(dashboard.UserWriter).Update(context.Background(), before); err != nil {
		t.Fatal(err)
	}
	if got := agent.do("GET", "/api/v1/matters", nil); got.code != http.StatusForbidden || got.json["code"] != codePasswordChange {
		t.Errorf("their API token before the change: %d %.200s", got.code, got.body)
	}
	if got := agent.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); got.code != http.StatusForbidden {
		t.Errorf("their API token on /mcp before the change: %d", got.code)
	}

	sam, in := signInPage(t, base, samEmail, temp)
	if in.code != http.StatusSeeOther || in.loc != changePasswordPath {
		t.Fatalf("sign-in with a temporary password: %d %q", in.code, in.loc)
	}
	for _, path := range []string{"/home", "/", "/admin", "/me/profile", "/me/settings", "/help", "/calendar", "/practice/matters", "/pasu", "/files", "/portal", "/ui/pictures/" + d.staffID} {
		if got := sam.do("GET", path, nil); got.code != http.StatusSeeOther || got.loc != changePasswordPath {
			t.Errorf("GET %s before the change: %d %q", path, got.code, got.loc)
		}
	}
	for _, path := range []string{"/api/v1/me", "/api/v1/matters", "/api/v1/me/layout", "/api/v1/notifications", "/api/v1/help/search?q=trust", "/api/v1/widgets/my-open-matters"} {
		if got := sam.do("GET", path, nil); got.code != http.StatusForbidden || got.json["code"] != codePasswordChange {
			t.Errorf("GET %s before the change: %d %.200s", path, got.code, got.body)
		}
	}
	csrf := func() string {
		body := sam.must(http.StatusOK, "GET", changePasswordPath, nil).body
		_, after, _ := strings.Cut(body, `name="csrf" value="`)
		v, _, _ := strings.Cut(after, `"`)
		return html.UnescapeString(v)
	}()
	if got := sam.do("POST", "/me/profile", url.Values{"csrf": {csrf}, "name": {"Changed Early"}}); got.code != http.StatusForbidden {
		t.Errorf("a form was saved before the change: %d %q", got.code, got.loc)
	}
	change := func(next, again string) resp {
		return sam.do("POST", changePasswordPath, url.Values{"csrf": {csrf}, "current_password": {temp}, "new_password": {next}, "confirm_password": {again}})
	}
	if got := change("synthetic-changed-password", "synthetic-other-password"); got.code != http.StatusBadRequest {
		t.Errorf("two different new passwords: %d", got.code)
	}
	if got := change(temp, temp); got.code == http.StatusSeeOther {
		t.Error("the temporary password was kept as the new one")
	}
	if got := change("synthetic-changed-password", "synthetic-changed-password"); got.code != http.StatusSeeOther || got.loc != "/home" {
		t.Fatalf("change password: %d %q %.300s", got.code, got.loc, got.body)
	}
	if got := sam.must(http.StatusOK, "GET", "/api/v1/me", nil); str(t, got.json, "name") != "Sam Staff" {
		t.Errorf("name %q", got.json["name"])
	}
	if got := sam.do("GET", changePasswordPath, nil); got.loc != "/home" {
		t.Errorf("the change page after the change: %d %q", got.code, got.loc)
	}

	agent.must(http.StatusOK, "GET", "/api/v1/matters", nil)

	d.app.waitRecovery()
	if n := mailedWith(d.smtp, samEmail, "set a temporary password"); n != 1 {
		t.Errorf("%d mails to the person, want 1", n)
	}
	if mailedWith(d.smtp, samEmail, temp) != 0 {
		t.Error("the mail holds the temporary password")
	}
	rows, err := d.app.Audit.Rows(context.Background(), audit.RowQuery{Entity: "user", EntityID: domain.ID(d.staffID)})
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := d.app.Audit.Rows(context.Background(), audit.RowQuery{Entity: "password"})
	if err != nil || len(secrets) == 0 {
		t.Fatalf("%d password rows, %v", len(secrets), err)
	}
	rows = append(rows, secrets...)
	byAdmin := false
	for _, row := range rows {
		if strings.Contains(row.OldValue+row.NewValue+row.Reason, temp) {
			t.Fatal("the audit log holds the temporary password")
		}
		byAdmin = byAdmin || row.Field == "must_change_password" && row.NewValue == "true" && string(row.ActorID) == d.adminID
	}
	if !byAdmin {
		t.Error("the audit log does not say which admin did it")
	}
}

func mailedWith(f *fakeSMTP, to, words string) int {
	n := 0
	for _, m := range f.to(to) {
		if strings.Contains(strings.ReplaceAll(m.Data, "=\r\n", ""), words) {
			n++
		}
	}
	return n
}

// Unlocking keeps the person's own password, and the next wrong ones count from zero.
func TestPGUnlockStaff(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	base, own := d.srv.URL, testkit.UserPassword("Sam Staff")
	for range 5 {
		signInPage(t, base, samEmail, "synthetic-wrong-password")
	}
	if r := helpWith(d.admin, d.staffID, "unlock", testkit.AdminPassword); sentBack(t, r) != "" {
		t.Fatalf("unlock: %q", r.loc)
	}
	d.staff.must(http.StatusOK, "GET", "/api/v1/me", nil) // still signed in
	for range 4 {
		if _, r := signInPage(t, base, samEmail, "synthetic-wrong-password"); strings.Contains(r.body, "locked") {
			t.Fatal("old failures still count after the unlock")
		}
	}
	if _, r := signInPage(t, base, samEmail, own); r.code != http.StatusSeeOther || r.loc != "/home" {
		t.Fatalf("sign-in after the unlock: %d %q", r.code, r.loc)
	}
	for range 5 {
		signInPage(t, base, samEmail, "synthetic-wrong-password")
	}
	if _, r := signInPage(t, base, samEmail, own); !strings.Contains(r.body, "locked") {
		t.Fatal("the account no longer locks after an unlock")
	}
}

// Turning two-factor off lets someone with a lost phone in with their password alone, and
// a role that requires two-factor makes them set it up again.
func TestPGRemoveTwoFactorForStaff(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	base, own := d.srv.URL, testkit.UserPassword("Sam Staff")
	if msg := sentBack(t, helpWith(d.admin, d.staffID, "remove_two_factor", testkit.AdminPassword)); !strings.Contains(msg, "isn't on") {
		t.Fatalf("two-factor was never on: %q", msg)
	}
	reset := d.staff.must(http.StatusOK, "POST", "/api/v1/me/totp/reset", map[string]any{"current_password": own})
	secret := str(t, reset.json, "secret")
	d.staff.must(http.StatusOK, "POST", "/api/v1/me/totp/reset/confirm", map[string]any{"enrollment_token": str(t, reset.json, "enrollment_token"), "code": testkit.TOTP(t, secret, time.Now())})
	d.staff.must(http.StatusOK, "POST", "/api/v1/me/recovery-codes", map[string]any{"current_password": own})
	if _, r := signInPage(t, base, samEmail, own); !strings.Contains(r.body, "Authenticator code") {
		t.Fatalf("two-factor is not on: %d %.300s", r.code, r.body)
	}
	if r := helpWith(d.admin, d.staffID, "remove_two_factor", testkit.AdminPassword); sentBack(t, r) != "" {
		t.Fatalf("remove two-factor: %q", r.loc)
	}
	if got := d.staff.do("GET", "/api/v1/me", nil); got.code != http.StatusUnauthorized {
		t.Fatalf("an old session survived: %d", got.code)
	}
	if _, r := signInPage(t, base, samEmail, own); r.code != http.StatusSeeOther || r.loc != "/home" {
		t.Fatalf("sign-in after two-factor came off: %d %q", r.code, r.loc)
	}

	// Required again: the enrollment starts with a new secret. The lost phone's code and
	// the old recovery codes finish nothing.
	requireTOTPFor(t, d.admin, domain.RoleStaff)
	need := newClient(t, base).must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{"email": samEmail, "password": own})
	if str(t, need.json, "status") != "enrollment_required" {
		t.Fatalf("a required role signed in without two-factor: %s", need.body)
	}
	if _, err := d.app.Identity.ConfirmEnrollment(context.Background(), str(t, need.json, "enrollment_token"), testkit.TOTP(t, secret, time.Now().Add(30*time.Second))); err == nil {
		t.Fatal("the lost phone's code confirmed the new enrollment")
	}
	var all, live int
	if err := d.app.Pool.QueryRowContext(context.Background(), `SELECT count(*), count(*) FILTER (WHERE coalesce(used_at, 0) = 0) FROM recovery_codes WHERE user_id = $1`, d.staffID).Scan(&all, &live); err != nil || all == 0 || live != 0 {
		t.Fatalf("recovery codes: %d made, %d still work, %v", all, live, err)
	}
}
