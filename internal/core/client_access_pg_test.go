package core

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestCORE14ClientAccess covers grant, get, temporary password, deactivate/reactivate,
// password_change_required, non-client refusal, and no password in grant response or audit.
func TestCORE14ClientAccess(t *testing.T) {
	f := newFin(t)
	matter, contact := f.matter("Portal Estate", "portal.client@example.com", nil)

	if r := f.staff.do("GET", "/api/v1/client-access?contact_id="+contact, nil); r.code != http.StatusNotFound {
		t.Fatalf("missing access: %d %s", r.code, r.body)
	}

	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.name", map[string]any{"value": "Example Law LLC"})
	grant := f.staff.must(http.StatusOK, "POST", "/api/v1/client-access", map[string]any{
		"contact_id": contact,
	})
	userID := str(t, grant.json, "user_id")
	if grant.json["created"] != true || str(t, grant.json, "email") != "portal.client@example.com" {
		t.Fatalf("grant: %s", grant.body)
	}
	mailStatus := str(t, grant.json, "mail_status")
	if mailStatus != "sent" {
		t.Fatalf("mail_status: want sent got %s body=%s", mailStatus, grant.body)
	}
	if strings.Contains(grant.body, "temporary_password") {
		t.Fatalf("grant leaked password: %s", grant.body)
	}
	const signInURL = "https://firm.example/login"
	msgs := f.smtp.to("portal.client@example.com")
	if len(msgs) == 0 {
		t.Fatal("no client-access mail delivered")
	}
	mailBody := msgs[len(msgs)-1].Data
	if !strings.Contains(mailBody, signInURL) {
		t.Fatalf("client-access mail missing sign-in URL %q: %s", signInURL, mailBody)
	}
	if !strings.Contains(mailBody, "Example Law LLC client portal") {
		t.Fatalf("client-access mail doesn't name the firm: %s", mailBody)
	}
	if !strings.Contains(mailBody, "Temporary password:") {
		t.Fatalf("client-access mail missing temporary password line: %s", mailBody)
	}
	const note = "Our client portal has moved, and your old password no longer works."
	if strings.Contains(mailBody, note) || strings.Contains(mailBody, "Togavsu") {
		t.Fatalf("client-access mail has words the firm didn't set, or names Togavsu: %s", mailBody)
	}
	tempFromMail := ""
	for _, line := range strings.Split(mailBody, "\n") {
		if strings.HasPrefix(line, "Temporary password: ") {
			tempFromMail = strings.TrimPrefix(line, "Temporary password: ")
			tempFromMail = strings.TrimSpace(tempFromMail)
			break
		}
	}
	if len([]rune(tempFromMail)) < 12 {
		t.Fatalf("could not parse temporary password from mail: %q", tempFromMail)
	}
	audit := f.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?limit=200", nil)
	if strings.Contains(audit.body, tempFromMail) {
		t.Fatal("temporary password reached the audit log")
	}
	events := f.admin.must(http.StatusOK, "GET", "/api/v1/events?limit=200", nil)
	if strings.Contains(events.body, tempFromMail) {
		t.Fatal("temporary password reached core.events")
	}

	got := f.staff.must(http.StatusOK, "GET", "/api/v1/client-access?contact_id="+contact, nil)
	if str(t, got.json, "user_id") != userID || got.json["active"] != true || got.json["must_change_password"] != true {
		t.Fatalf("get: %s", got.body)
	}
	if _, ok := got.json["granted_at"]; !ok {
		t.Fatalf("granted_at missing: %s", got.body)
	}

	if r := f.acct.do("GET", "/api/v1/client-access?contact_id="+contact, nil); r.code != http.StatusForbidden {
		t.Fatalf("accountant get: %d", r.code)
	}
	cli, _ := enrollUser(t, f.app, f.srv.URL, f.admin, "Other Client", "other.client@example.com", domain.RoleClient)
	if r := cli.do("POST", "/api/v1/client-access", map[string]any{"contact_id": contact}); r.code != http.StatusForbidden {
		t.Fatalf("client grant: %d", r.code)
	}

	temp := f.admin.must(http.StatusOK, "POST", "/api/v1/client-access/"+userID+"/temporary-password", nil)
	pw := str(t, temp.json, "temporary_password")
	if len([]rune(pw)) < 12 {
		t.Fatalf("temp password too short: %q", pw)
	}

	portal := newClient(t, f.srv.URL)
	login := portal.must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{
		"email": "portal.client@example.com", "password": pw,
	})
	if str(t, login.json, "status") != "authenticated" {
		t.Fatalf("login: %s", login.body)
	}
	portal.csrf = str(t, login.json, "csrf_token")
	if r := portal.do("GET", "/api/v1/me", nil); r.code != http.StatusForbidden || r.json["code"] != "password_change_required" {
		t.Fatalf("me while must_change: %d %s", r.code, r.body)
	}
	if r := portal.do("GET", "/api/v1/matters", nil); r.code != http.StatusForbidden || r.json["code"] != "password_change_required" {
		t.Fatalf("matters while must_change: %d %s", r.code, r.body)
	}
	if r := portal.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); r.code != http.StatusForbidden || r.json["code"] != "password_change_required" {
		t.Fatalf("mcp while must_change: %d %s", r.code, r.body)
	}
	if r := portal.do("GET", "/practice/matters", nil); r.code != http.StatusSeeOther || !strings.Contains(r.loc, "/portal/security") {
		t.Fatalf("non-portal page while must_change: %d loc=%q body=%s", r.code, r.loc, r.body)
	}
	// The security page carries the restore notice, and its read stays open while the
	// password must change; every other API call stays closed.
	if r := portal.do("GET", "/api/v1/restore-notice", nil); r.code == http.StatusForbidden {
		t.Fatalf("restore notice while must_change: %d %s", r.code, r.body)
	}
	if r := portal.do("GET", "/portal/security", nil); r.code != http.StatusOK || !strings.Contains(r.body, `id="restore-notice"`) || !strings.Contains(r.body, "/ui/static/restore-notice.js") {
		t.Fatalf("security page without the restore notice: %d %s", r.code, r.body)
	}
	portal.must(http.StatusNoContent, "POST", "/api/v1/me/password", map[string]any{
		"current_password": pw, "new_password": "synthetic-changed-password",
	})
	me := portal.must(http.StatusOK, "GET", "/api/v1/me", nil)
	if str(t, me.json, "email") != "portal.client@example.com" {
		t.Fatalf("after change: %s", me.body)
	}
	again := f.staff.must(http.StatusOK, "GET", "/api/v1/client-access?contact_id="+contact, nil)
	if again.json["must_change_password"] != false {
		t.Fatalf("flag not cleared: %s", again.body)
	}

	f.staff.must(http.StatusOK, "POST", "/api/v1/client-access/"+userID+"/deactivate", nil)
	off := f.staff.must(http.StatusOK, "GET", "/api/v1/client-access?contact_id="+contact, nil)
	if off.json["active"] != false {
		t.Fatalf("deactivated: %s", off.body)
	}
	f.staff.must(http.StatusOK, "POST", "/api/v1/client-access/"+userID+"/reactivate", nil)
	on := f.staff.must(http.StatusOK, "GET", "/api/v1/client-access?contact_id="+contact, nil)
	if on.json["active"] != true {
		t.Fatalf("reactivated: %s", on.body)
	}

	staffContact := f.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Sam", "family_name": "Staffish",
	})
	staffContactID := str(t, staffContact.json, "id")
	f.admin.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": matter, "contact_id": staffContactID, "role": "client", "primary": false,
	})
	_, staffUserID := enrollUser(t, f.app, f.srv.URL, f.admin, "Staff Dual", "staff.dual@example.com", domain.RoleStaff, domain.RoleClient)
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/users/"+string(staffUserID), map[string]any{"linked_contact_id": staffContactID})
	if r := f.staff.do("GET", "/api/v1/client-access?contact_id="+staffContactID, nil); r.code != http.StatusConflict {
		t.Fatalf("non-client-only: %d %s", r.code, r.body)
	}

	orphan := f.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Orphan", "family_name": "Party",
	})
	if r := f.staff.do("POST", "/api/v1/client-access", map[string]any{"contact_id": str(t, orphan.json, "id")}); r.code != http.StatusNotFound {
		t.Fatalf("orphan contact: %d %s", r.code, r.body)
	}

	re := f.staff.must(http.StatusOK, "POST", "/api/v1/client-access", map[string]any{"contact_id": contact})
	if re.json["created"] != false || str(t, re.json, "user_id") != userID {
		t.Fatalf("re-grant: %s", re.body)
	}
}
