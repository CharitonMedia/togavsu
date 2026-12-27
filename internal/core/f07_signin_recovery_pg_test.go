package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

const (
	f07PublicResetNotice = "If that email has an account, reset instructions were sent when mail is available. If you do not receive a message, ask an administrator."
	f07WeakPassword      = "aaaaaaaaaaaa"
	f07StrongPassword    = "correct-horse-battery"
	f07BackupPass        = "synthetic-backup-passphrase"
)

func TestF07SetupWarnsWeakCredentialsAndShowsMFA(t *testing.T) {
	_, srv := start(t, testDSN(t))
	anon := newClient(t, srv.URL)

	page := anon.must(http.StatusOK, "GET", "/setup", nil)
	if !strings.Contains(page.body, "at least 12 characters") {
		t.Fatalf("setup page hid the password rule: %s", page.body)
	}
	if !strings.Contains(page.body, "Two-factor is optional") {
		t.Fatalf("setup page hid optional MFA status: %s", page.body)
	}

	code := testkit.SetupCode(t)
	weak := anon.do("POST", "/setup", url.Values{
		"setup_code": {code}, "firm_name": {"Synthetic Firm LLP"}, "time_zone": {"America/Chicago"},
		"admin_name": {"Ada Admin"}, "admin_email": {"ada@firm.example"},
		"password": {f07WeakPassword}, "backup_passphrase": {f07BackupPass},
	})
	if weak.code < 400 || !strings.Contains(strings.ToLower(weak.body), "weak") {
		t.Fatalf("weak setup password was accepted or not warned: %d %s", weak.code, weak.body)
	}
	if r := anon.must(http.StatusOK, "GET", "/api/v1/setup", nil); r.json["ready"] != false {
		t.Fatalf("weak setup marked the install ready: %s", r.body)
	}

	ok := anon.do("POST", "/setup", url.Values{
		"setup_code": {code}, "firm_name": {"Synthetic Firm LLP"}, "time_zone": {"America/Chicago"},
		"admin_name": {"Ada Admin"}, "admin_email": {"ada@firm.example"},
		"password": {f07StrongPassword}, "backup_passphrase": {f07BackupPass},
	})
	if ok.code != http.StatusOK || !strings.Contains(ok.body, "optional") {
		t.Fatalf("strong setup did not offer optional enrollment: %d %s", ok.code, ok.body)
	}
	if !strings.Contains(ok.body, "Skip two-factor") {
		t.Fatalf("optional enrollment hid the skip action: %s", ok.body)
	}
}

func TestF07RequiredEnrollmentHasNoSkipAndNoPrematureReady(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	requireTOTPFor(t, admin, domain.RoleStaff)
	staff, _ := enrollUser(t, app, srv.URL, admin, "Nia Staff", "nia@firm.example", domain.RoleStaff)

	login := newClient(t, srv.URL).must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{
		"email": "nia@firm.example", "password": testkit.UserPassword("Nia Staff"),
	})
	if str(t, login.json, "status") != "totp_required" || str(t, login.json, "next") != "totp" {
		t.Fatalf("enrolled staff next step: %s", login.body)
	}
	if _, ok := login.json["csrf_token"]; ok {
		t.Fatalf("totp_required opened a session: %s", login.body)
	}

	admin.must(http.StatusCreated, "POST", "/api/v1/users", map[string]any{
		"name": "Omar Staff", "email": "omar@firm.example", "roles": []string{"staff"}, "password": "synthetic-password-omar",
	})
	need := newClient(t, srv.URL).must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{
		"email": "omar@firm.example", "password": "synthetic-password-omar",
	})
	if str(t, need.json, "status") != "enrollment_required" || str(t, need.json, "next") != "enroll" {
		t.Fatalf("required enrollment was not the next step: %s", need.body)
	}
	if _, ok := need.json["csrf_token"]; ok {
		t.Fatalf("enrollment_required opened a session: %s", need.body)
	}

	page := newClient(t, srv.URL).do("POST", "/login", url.Values{"email": {"omar@firm.example"}, "password": {"synthetic-password-omar"}})
	if page.code != http.StatusOK || strings.Contains(page.body, "Skip two-factor") {
		t.Fatalf("required enrollment offered skip: %d %s", page.code, page.body)
	}
	if !strings.Contains(page.body, "required") {
		t.Fatalf("required enrollment page hid MFA status: %s", page.body)
	}
	_ = staff
}

func TestF07TemporaryPasswordRequiresChangeBeforeReady(t *testing.T) {
	f := newFin(t)
	_, contact := f.matter("F07 Portal", "f07.client@example.com", nil)
	grant := f.staff.must(http.StatusOK, "POST", "/api/v1/client-access", map[string]any{"contact_id": contact})
	userID := str(t, grant.json, "user_id")
	temp := f.admin.must(http.StatusOK, "POST", "/api/v1/client-access/"+userID+"/temporary-password", nil)
	pw := str(t, temp.json, "temporary_password")

	portal := newClient(t, f.srv.URL)
	login := portal.must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{
		"email": "f07.client@example.com", "password": pw,
	})
	if str(t, login.json, "status") != "authenticated" {
		t.Fatalf("temporary password login: %s", login.body)
	}
	if login.json["must_change_password"] != true || str(t, login.json, "next") != "change_password" {
		t.Fatalf("temporary password login looked ready: %s", login.body)
	}
	portal.csrf = str(t, login.json, "csrf_token")

	html := newClient(t, f.srv.URL)
	step := html.do("POST", "/login", url.Values{"email": {"f07.client@example.com"}, "password": {pw}})
	if step.code != http.StatusSeeOther || step.loc != "/portal/security" {
		t.Fatalf("temporary password sign-in next action: %d loc=%q", step.code, step.loc)
	}
	page := html.must(http.StatusOK, "GET", "/portal/security", nil)
	if !strings.Contains(page.body, "Change your password") || strings.Contains(page.body, "Back to portal") {
		t.Fatalf("security page did not require the password change: %s", page.body)
	}
	if strings.Contains(page.body, "/portal/security/totp") {
		t.Fatalf("two-factor was offered before the temporary password was changed: %s", page.body)
	}

	portal.must(http.StatusNoContent, "POST", "/api/v1/me/password", map[string]any{
		"current_password": pw, "new_password": "synthetic-changed-password",
	})
	again := newClient(t, f.srv.URL).must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{
		"email": "f07.client@example.com", "password": "synthetic-changed-password",
	})
	if again.json["must_change_password"] != false || str(t, again.json, "next") != "ready" {
		t.Fatalf("changed password still not ready: %s", again.body)
	}
	ready := wrapClient(testkit.SignIn(t, f.srv.URL, "f07.client@example.com", "synthetic-changed-password"))
	sec := ready.must(http.StatusOK, "GET", "/portal/security", nil)
	if !strings.Contains(sec.body, "Back to portal") {
		t.Fatalf("ready client lost the portal link: %s", sec.body)
	}
}

func TestF07RecoveryPublicMessagesAndAdminMailStatus(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	_, _ = enrollUser(t, app, srv.URL, admin, "Nia Staff", "nia@firm.example", domain.RoleStaff)
	anon := newClient(t, srv.URL)

	login := anon.must(http.StatusOK, "GET", "/login", nil)
	if !strings.Contains(login.body, `href="/recover"`) {
		t.Fatalf("sign-in page hid account recovery: %s", login.body)
	}
	form := anon.must(http.StatusOK, "GET", "/recover", nil)
	if !strings.Contains(form.body, `action="/recover"`) {
		t.Fatalf("recovery form: %s", form.body)
	}

	known := anon.do("POST", "/recover", url.Values{"email": {"nia@firm.example"}})
	unknown := anon.do("POST", "/recover", url.Values{"email": {"nobody@firm.example"}})
	if known.code != http.StatusOK || unknown.code != http.StatusOK {
		t.Fatalf("recovery posts: known %d unknown %d", known.code, unknown.code)
	}
	if !strings.Contains(known.body, f07PublicResetNotice) || known.body != unknown.body {
		t.Fatalf("public recovery messages differed or leaked: known=%s unknown=%s", known.body, unknown.body)
	}
	if strings.Contains(known.body, "nia@firm.example") || strings.Contains(known.body, "Reset token:") {
		t.Fatalf("public recovery leaked a sensitive value: %s", known.body)
	}

	apiKnown := anon.must(http.StatusAccepted, "POST", "/api/v1/auth/password-resets", map[string]any{"email": "nia@firm.example"})
	apiUnknown := anon.must(http.StatusAccepted, "POST", "/api/v1/auth/password-resets", map[string]any{"email": "nobody@firm.example"})
	if apiKnown.body != apiUnknown.body {
		t.Fatalf("API recovery answers differed: %s vs %s", apiKnown.body, apiUnknown.body)
	}

	sec := admin.must(http.StatusOK, "GET", "/admin?tab=security", nil)
	if !strings.Contains(sec.body, "Two-factor is optional") {
		t.Fatalf("security tab hid MFA status: %s", sec.body)
	}
	mail := admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
	if !strings.Contains(mail.body, "Password reset mail cannot be sent") {
		t.Fatalf("mail tab hid unconfigured delivery: %s", mail.body)
	}
	if strings.Contains(mail.body, "Reset token") {
		t.Fatalf("admin mail status leaked a token: %s", mail.body)
	}

	relay := newFakeSMTP(t)
	for k, v := range map[string]any{"mail.smtp_host": "127.0.0.1", "mail.smtp_port": relay.port(), "mail.smtp_from": "system@firm.example", "mail.smtp_starttls": false} {
		admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	anon.must(http.StatusAccepted, "POST", "/api/v1/auth/password-resets", map[string]any{"email": "nia@firm.example"})
	relay.mu.Lock()
	var body string
	for _, m := range relay.msgs {
		if len(m.To) == 1 && m.To[0] == "nia@firm.example" {
			body = m.Data
		}
	}
	relay.mu.Unlock()
	tok := regexp.MustCompile(`Reset token: (\S+)`).FindStringSubmatch(body)
	if tok == nil {
		t.Fatalf("successful delivery left no reset mail")
	}
	sent := admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
	if !strings.Contains(sent.body, "Last password reset mail: sent") {
		t.Fatalf("admin mail tab hid successful delivery: %s", sent.body)
	}
	if strings.Contains(sent.body, tok[1]) {
		t.Fatal("admin mail status leaked the reset token")
	}

	relay.setReject(true)
	failPublic := anon.do("POST", "/recover", url.Values{"email": {"nia@firm.example"}})
	if failPublic.code != http.StatusOK || !strings.Contains(failPublic.body, f07PublicResetNotice) {
		t.Fatalf("failed delivery changed the public recovery message: %d %s", failPublic.code, failPublic.body)
	}
	failed := admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
	if !strings.Contains(failed.body, "Last password reset mail: failed") {
		t.Fatalf("admin mail tab hid failed delivery: %s", failed.body)
	}

	confirmPage := anon.must(http.StatusOK, "GET", "/recover/confirm", nil)
	if !strings.Contains(confirmPage.body, `action="/recover/confirm"`) {
		t.Fatalf("reset confirm page: %s", confirmPage.body)
	}
	weak := anon.do("POST", "/recover/confirm", url.Values{"token": {tok[1]}, "new_password": {f07WeakPassword}})
	if weak.code < 400 || !strings.Contains(strings.ToLower(weak.body), "weak") {
		t.Fatalf("weak reset password was accepted or not warned: %d %s", weak.code, weak.body)
	}
	stillOld := newClient(t, srv.URL).must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{
		"email": "nia@firm.example", "password": testkit.UserPassword("Nia Staff"),
	})
	if str(t, stillOld.json, "next") != "ready" {
		t.Fatalf("failed weak reset changed the stored password: %s", stillOld.body)
	}

	reset := anon.do("POST", "/recover/confirm", url.Values{"token": {tok[1]}, "new_password": {"synthetic-reset-password-nia"}})
	if reset.code != http.StatusSeeOther || reset.loc != "/login" {
		t.Fatalf("reset confirm next action: %d loc=%q %s", reset.code, reset.loc, reset.body)
	}
	done := newClient(t, srv.URL).must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{
		"email": "nia@firm.example", "password": "synthetic-reset-password-nia",
	})
	if str(t, done.json, "next") != "ready" {
		t.Fatalf("reset password login was not ready: %s", done.body)
	}
}
