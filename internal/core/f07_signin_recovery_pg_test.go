package core

import (
	"context"
	"crypto/ed25519"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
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
	app.waitRecovery()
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
	app.waitRecovery()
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

func TestPGF07RecoveryPublicTimingAndErrors(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	_, _ = enrollUser(t, app, srv.URL, admin, "Nia Staff", "nia@firm.example", domain.RoleStaff)
	anon := newClient(t, srv.URL)

	relay := newFakeSMTP(t)
	relay.setDelay(700 * time.Millisecond)
	for k, v := range map[string]any{"mail.smtp_host": "127.0.0.1", "mail.smtp_port": relay.port(), "mail.smtp_from": "system@firm.example", "mail.smtp_starttls": false} {
		admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}

	htmlUnknown, htmlUnknownFor := timeDo(anon, "POST", "/recover", url.Values{"email": {"nobody@firm.example"}})
	htmlKnown, htmlKnownFor := timeDo(anon, "POST", "/recover", url.Values{"email": {"nia@firm.example"}})
	if htmlUnknown.code != http.StatusOK || htmlKnown.code != http.StatusOK || htmlUnknown.body != htmlKnown.body {
		t.Fatalf("HTML recovery answers differed: unknown %d %s known %d %s", htmlUnknown.code, htmlUnknown.body, htmlKnown.code, htmlKnown.body)
	}
	if !strings.Contains(htmlKnown.body, f07PublicResetNotice) {
		t.Fatalf("HTML recovery hid the public notice: %s", htmlKnown.body)
	}
	assertCloseTiming(t, "HTML recovery", htmlUnknownFor, htmlKnownFor, 700*time.Millisecond)

	apiUnknown, apiUnknownFor := timeDo(anon, "POST", "/api/v1/auth/password-resets", map[string]any{"email": "nobody@firm.example"})
	apiKnown, apiKnownFor := timeDo(anon, "POST", "/api/v1/auth/password-resets", map[string]any{"email": "nia@firm.example"})
	if apiUnknown.code != http.StatusAccepted || apiKnown.code != http.StatusAccepted || apiUnknown.body != apiKnown.body {
		t.Fatalf("JSON recovery answers differed: unknown %d %s known %d %s", apiUnknown.code, apiUnknown.body, apiKnown.code, apiKnown.body)
	}
	assertCloseTiming(t, "JSON recovery", apiUnknownFor, apiKnownFor, 700*time.Millisecond)
	app.waitRecovery()

	if _, err := app.Pool.Exec(`ALTER TABLE sessions ADD CONSTRAINT f07_block_reset_challenge CHECK (false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	errHTMLUnknown := anon.do("POST", "/recover", url.Values{"email": {"nobody@firm.example"}})
	errHTMLKnown := anon.do("POST", "/recover", url.Values{"email": {"nia@firm.example"}})
	if errHTMLUnknown.code != http.StatusOK || errHTMLKnown.code != http.StatusOK || errHTMLUnknown.body != errHTMLKnown.body {
		t.Fatalf("token-creation error changed HTML recovery: unknown %d %s known %d %s", errHTMLUnknown.code, errHTMLUnknown.body, errHTMLKnown.code, errHTMLKnown.body)
	}
	errAPIUnknown := anon.do("POST", "/api/v1/auth/password-resets", map[string]any{"email": "nobody@firm.example"})
	errAPIKnown := anon.do("POST", "/api/v1/auth/password-resets", map[string]any{"email": "nia@firm.example"})
	if errAPIUnknown.code != http.StatusAccepted || errAPIKnown.code != http.StatusAccepted || errAPIUnknown.body != errAPIKnown.body {
		t.Fatalf("token-creation error changed JSON recovery: unknown %d %s known %d %s", errAPIUnknown.code, errAPIUnknown.body, errAPIKnown.code, errAPIKnown.body)
	}

	relay.setReject(true)
	failUnknown := anon.do("POST", "/recover", url.Values{"email": {"nobody@firm.example"}})
	failKnown := anon.do("POST", "/recover", url.Values{"email": {"nia@firm.example"}})
	if failUnknown.code != http.StatusOK || failKnown.code != http.StatusOK || failUnknown.body != failKnown.body {
		t.Fatalf("failed delivery changed HTML recovery: unknown %d %s known %d %s", failUnknown.code, failUnknown.body, failKnown.code, failKnown.body)
	}
}

func TestPGF07CloseDuringSilentRecoveryMail(t *testing.T) {
	dsn := testDSN(t)
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	closed := false
	t.Cleanup(func() {
		srv.Close()
		if !closed {
			_ = app.Close()
		}
	})
	admin := firstRun(t, srv.URL)
	_, _ = enrollUser(t, app, srv.URL, admin, "Nia Staff", "nia@firm.example", domain.RoleStaff)
	anon := newClient(t, srv.URL)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{}, 1)
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c) // never greets, never reads
			mu.Unlock()
			select {
			case accepted <- struct{}{}:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})

	port := ln.Addr().(*net.TCPAddr).Port
	for k, v := range map[string]any{
		"mail.smtp_host": "127.0.0.1", "mail.smtp_port": port, "mail.smtp_from": "system@firm.example",
		"mail.smtp_starttls": false, "mail.smtp_timeout_seconds": 600,
	} {
		admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}

	anon.must(http.StatusAccepted, "POST", "/api/v1/auth/password-resets", map[string]any{"email": "nia@firm.example"})
	select {
	case <-accepted:
	case <-time.After(10 * time.Second):
		t.Fatal("recovery never connected to the silent mail server")
	}

	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- app.Close() }()
	select {
	case err := <-done:
		closed = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close waited on a recovery send to a mail server that never greets")
	}
	if took := time.Since(start); took >= time.Second {
		t.Fatalf("Close took %v with a stalled recovery send", took)
	}
}

// An enabled email module that never accepts the connection can use the whole
// mail.smtp_timeout_seconds budget. SMTP fallback must still get a fresh budget
// and deliver the password-reset mail.
func TestPGF07ModuleTimeoutFallsBackToHealthySMTP(t *testing.T) {
	x := newExt(t)
	installMailRouter(t, x, func(w http.ResponseWriter, r *http.Request) {
		t.Error("module received a password-reset POST that should have stayed unreached")
		w.WriteHeader(http.StatusAccepted)
	})
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_timeout_seconds", map[string]any{"value": 1})

	x.app.sysMail.HTTP = &http.Client{
		Timeout: time.Second,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}),
	}

	anon := newClient(t, x.srv.URL)
	anon.must(http.StatusAccepted, "POST", "/api/v1/auth/password-resets", map[string]any{"email": "sam@firm.example"})
	x.app.waitRecovery()

	msgs := x.smtp.to("sam@firm.example")
	if len(msgs) == 0 {
		t.Fatal("module timeout left password-reset mail undelivered; SMTP fallback did not run")
	}
	if !strings.Contains(msgs[len(msgs)-1].Data, "Reset token:") {
		t.Fatalf("SMTP fallback mail was not a password reset: %s", msgs[len(msgs)-1].Data)
	}
	if last := x.app.recoveryMail.get(); last != "sent" {
		t.Fatalf("recovery mail status = %q, want sent", last)
	}
}

func TestPGF07AdminMailPortRange(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": "127.0.0.1"})
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_from", map[string]any{"value": "system@firm.example"})
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_port", map[string]any{"value": 587})

	assertMail := func(port, want string) {
		t.Helper()
		if _, err := app.Pool.Exec(`UPDATE settings SET value = $1 WHERE key = 'mail.smtp_port'`, port); err != nil {
			t.Fatal(err)
		}
		page := admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
		if !strings.Contains(page.body, want) {
			t.Fatalf("port %s: want %q in %s", port, want, page.body)
		}
	}
	for _, port := range []string{"0", "-1", "65536"} {
		assertMail(port, "Password reset mail cannot be sent")
	}
	for _, port := range []string{"1", "587", "65535"} {
		assertMail(port, "Password reset mail can be sent")
	}
}

func TestPGF07AdminMailRouteStatus(t *testing.T) {
	_, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)

	neither := admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
	if !strings.Contains(neither.body, "Password reset mail cannot be sent") {
		t.Fatalf("unconfigured mail was reported ready: %s", neither.body)
	}

	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": "127.0.0.1"})
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_from", map[string]any{"value": "system@firm.example"})
	missingPort := admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
	if !strings.Contains(missingPort.body, "Password reset mail cannot be sent") {
		t.Fatalf("SMTP without a port was reported ready: %s", missingPort.body)
	}

	relay := newFakeSMTP(t)
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_port", map[string]any{"value": relay.port()})
	ready := admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
	if !strings.Contains(ready.body, "Password reset mail can be sent") {
		t.Fatalf("complete SMTP settings were reported unconfigured: %s", ready.body)
	}
}

func TestPGF07AdminMailModuleRouteStatus(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("mail-router", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/system-mail" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))

	for _, key := range []string{"mail.smtp_host", "mail.smtp_port", "mail.smtp_from"} {
		x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": ""})
	}
	cleared := x.admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
	if !strings.Contains(cleared.body, "Password reset mail cannot be sent") {
		t.Fatalf("cleared SMTP was reported ready: %s", cleared.body)
	}

	pkg := x.build(func(f map[string][]byte) {
		m := string(f[modules.ManifestFile])
		m = strings.Replace(m, "id: matter-clock", "id: mail-router", 1)
		m = strings.Replace(m, "name: Matter Clock", "name: Mail Router", 1)
		m = strings.Replace(m, "  events: /events\n", "  events: /events\n  system_mail: /system-mail\n", 1)
		m = strings.Replace(m, "permissions:\n", "permissions:\n  - scope: mail:system\n    reason: Deliver system mail.\n    required: false\n", 1)
		f[modules.ManifestFile] = []byte(m)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("mail-router")
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.route_through_email_module", map[string]any{"value": true})

	moduleOnly := x.admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil)
	if !strings.Contains(moduleOnly.body, "Password reset mail can be sent") {
		t.Fatalf("enabled mail module without SMTP was reported unconfigured: %s", moduleOnly.body)
	}
}

func timeDo(c *client, method, path string, body any) (resp, time.Duration) {
	c.t.Helper()
	start := time.Now()
	r := c.do(method, path, body)
	return r, time.Since(start)
}

func assertCloseTiming(t *testing.T, what string, unknown, known, delivery time.Duration) {
	t.Helper()
	if unknown >= delivery/2 || known >= delivery/2 {
		t.Fatalf("%s waited on delivery: unknown %s known %s", what, unknown, known)
	}
	delta := known - unknown
	if delta < 0 {
		delta = -delta
	}
	if delta >= delivery/2 {
		t.Fatalf("%s timing revealed the account: unknown %s known %s", what, unknown, known)
	}
}
