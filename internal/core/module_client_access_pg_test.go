package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// Real core, signed installs, synthetic Postgres, API and MCP. No coretest stand-in.
// AC-029 P6, P7 and F9 through F14.
func TestModuleClientInvitations(t *testing.T) {
	x := newExt(t)
	x.trustKey("Synthetic intake key", x.priv.Public().(ed25519.PublicKey))
	install := func(id string, grantScope, publicGrant bool) *client {
		t.Helper()
		x.rt.Serve(id, func(m testkit.Module) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(r.Header.Get(modules.PublicStepHeader)))
			})
		})
		scopes := "  - scope: public_pages:serve\n    reason: Intake page.\n  - scope: contacts:write\n    reason: New clients.\n"
		if grantScope {
			scopes += "  - scope: client_access:write\n    reason: Invite new clients.\n"
		}
		operations := "public_pages:\n  - path: /intake\npublic_operations:\n  - createContact\n"
		if publicGrant {
			operations += "  - grantClientAccess\n"
		}
		pkg := x.build(func(files map[string][]byte) {
			files[modules.ManifestFile] = patchManifest(files[modules.ManifestFile], id, "Synthetic intake", scopes, operations)
		})
		if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
			t.Fatal(problem)
		}
		x.approveOnTab(id)
		bot := newClient(t, x.srv.URL)
		bot.bearer = x.rt.Last(id).Secrets["togavsu_api_token"]
		return bot
	}
	service := install("portal-intake", true, true)
	other := install("other-intake", true, true)
	unlisted := install("unlisted-intake", true, false)
	noScope := install("no-invite-scope", false, true)
	step := func(id string) *client {
		t.Helper()
		anon := newClient(t, x.srv.URL)
		r := anon.must(http.StatusOK, "GET", "/p/"+id+"/intake", nil)
		// The workflow persists across page loads in this browser.
		again := anon.must(http.StatusOK, "GET", "/p/"+id+"/intake", nil)
		if r.body != again.body {
			t.Fatal("public page lost its workflow")
		}
		bot := newClient(t, x.srv.URL)
		bot.bearer = r.body
		return bot
	}
	public := step("portal-intake")
	anotherWorkflow := step("portal-intake")
	makeContact := func(creator *client, email string) string {
		t.Helper()
		c := creator.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
			"kind": "person", "given_name": "Avery", "family_name": "Sample",
			// Neither of these claims is creation proof.
			"created_module_id": "portal-intake", "created_workflow_id": "claimed",
		})
		id := str(t, c.json, "id")
		if email != "" {
			x.admin.must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{
				"contact_id": id, "email": email, "primary": true,
			})
		}
		return id
	}
	call := func(bot *client, mcp bool, body any) resp {
		t.Helper()
		if !mcp {
			return bot.do("POST", "/api/v1/client-access", body)
		}
		r := bot.must(http.StatusOK, "POST", "/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
				"name": "grantClientAccess", "arguments": map[string]any{"body": body},
			},
		})
		result, ok := r.json["result"].(map[string]any)
		if !ok {
			t.Fatalf("MCP: %s", r.body)
		}
		obj, ok := result["structuredContent"].(map[string]any)
		if !ok {
			t.Fatalf("MCP content: %s", r.body)
		}
		data, _ := json.Marshal(obj)
		status := http.StatusOK
		if code, _ := obj["code"].(string); code != "" {
			status = map[string]int{"scope_denied": 403, "not_found": 404, "conflict": 409, "validation": 400}[code]
		}
		return resp{code: status, body: string(data), json: obj}
	}
	// Snapshot durable security state for every refused call, including sessions.
	security := func() string {
		t.Helper()
		var state string
		err := x.app.Pool.QueryRowContext(context.Background(), `SELECT json_build_array(
   (SELECT json_agg(u ORDER BY id) FROM core.users u),
   (SELECT json_agg(p ORDER BY id) FROM core.password_credentials p),
   (SELECT json_agg(s ORDER BY id) FROM core.sessions s))::text`).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	refuse := func(bot *client, mcp bool, id, code string, status int) {
		t.Helper()
		before := security()
		r := call(bot, mcp, map[string]any{"contact_id": id, "email": "override@example.com"})
		if r.code != status || r.json["code"] != code {
			t.Fatalf("refusal want %d %s: %d %s", status, code, r.code, r.body)
		}
		if after := security(); after != before {
			t.Fatal("refusal changed accounts, passwords or sessions")
		}
	}
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.name", map[string]any{"value": "Sample Law Co"})
	for _, mcp := range []bool{false, true} {
		for _, bot := range []*client{service, public} {
			email := fmt.Sprintf("invite-%t-%t@example.com", mcp, bot == public)
			id := makeContact(public, email)
			r := call(bot, mcp, map[string]any{"contact_id": id, "email": "override@example.com"})
			if r.code != 200 || r.json["created"] != true || r.json["email"] != email || r.json["mail_status"] != "sent" {
				t.Fatalf("grant: %d %s", r.code, r.body)
			}
			uid := str(t, r.json, "user_id")
			user, err := x.app.Identity.GetUser(context.Background(), domain.ID(uid))
			if err != nil || user.Roles != `["client"]` || !user.MustChangePassword {
				t.Fatalf("user: %+v %v", user, err)
			}
			messages := x.smtp.to(email)
			if len(messages) != 1 || len(x.smtp.to("override@example.com")) != 0 {
				t.Fatal("wrong mail recipient or count")
			}
			mail := messages[0].Data
			for _, want := range []string{"Sample Law Co", "https://firm.example/login", "Sign-in email: " + email, "then change it"} {
				if !strings.Contains(mail, want) {
					t.Fatalf("mail missing %q", want)
				}
			}
			password := ""
			for _, line := range strings.Split(mail, "\n") {
				if strings.HasPrefix(line, "Temporary password: ") {
					password = strings.TrimSpace(strings.TrimPrefix(line, "Temporary password: "))
				}
			}
			if len(password) < 12 {
				t.Fatal("missing temporary password")
			}
			for _, source := range []string{r.body, x.admin.must(200, "GET", "/api/v1/audit?entity=user", nil).body, x.admin.must(200, "GET", "/api/v1/events", nil).body} {
				for _, secret := range []string{password, "temporary_password", "https://firm.example/login"} {
					if strings.Contains(source, secret) {
						t.Fatal("credential leaked outside core mail")
					}
				}
			}
			portal := newClient(t, x.srv.URL)
			login := portal.must(200, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": password})
			portal.csrf = str(t, login.json, "csrf_token")
			portal.must(403, "GET", "/api/v1/me", nil)
			refuse(bot, mcp, id, "conflict", 409)
			if len(x.smtp.to(email)) != 1 {
				t.Fatal("repeated grant sent mail")
			}
			// A refused retry keeps the live session and the original password.
			portal.must(200, "POST", "/api/v1/me/password", map[string]string{"current_password": password, "new_password": "new-synthetic-client-password"})
			portal.must(200, "GET", "/api/v1/me", nil)
			x.staff.must(200, "POST", "/api/v1/client-access/"+uid+"/deactivate", nil)
			refuse(bot, mcp, id, "conflict", 409)
			if len(x.smtp.to(email)) != 1 {
				t.Fatal("inactive refusal sent mail")
			}
		}
		eligible := makeContact(public, fmt.Sprintf("eligible-%t@example.com", mcp))
		refuse(other, mcp, eligible, "not_found", 404)
		refuse(anotherWorkflow, mcp, eligible, "not_found", 404)
		refuse(service, mcp, makeContact(x.staff, ""), "not_found", 404)
		refuse(service, mcp, makeContact(service, ""), "not_found", 404)
		refuse(service, mcp, string(domain.SystemUserID), "not_found", 404)
		refuse(service, mcp, "", "validation", 400)
		refuse(service, mcp, "bad-id", "validation", 400)
		refuse(service, mcp, makeContact(public, ""), "validation", 400)
		refuse(noScope, mcp, eligible, "scope_denied", 403)
		refuse(step("no-invite-scope"), mcp, eligible, "scope_denied", 403)
		refuse(step("unlisted-intake"), mcp, makeContact(step("unlisted-intake"), "unlisted@example.com"), "scope_denied", 403)
		// A service token does not need a public_operations entry.
		own := makeContact(step("unlisted-intake"), fmt.Sprintf("own-%t@example.com", mcp))
		if r := call(unlisted, mcp, map[string]any{"contact_id": own}); r.code != 200 {
			t.Fatalf("unlisted service: %s", r.body)
		}
		used := makeContact(public, "sam@firm.example")
		refuse(service, mcp, used, "conflict", 409)
	}
	// Parallel API/MCP calls may create only once. A loser cannot refresh the winner.
	concurrentEmail := "concurrent-invite@example.com"
	concurrent := makeContact(public, concurrentEmail)
	start := make(chan struct{})
	results := make(chan resp, 2)
	var wg sync.WaitGroup
	for _, mcp := range []bool{false, true} {
		wg.Add(1)
		go func(mcp bool) {
			defer wg.Done()
			<-start
			results <- call(service, mcp, map[string]any{"contact_id": concurrent})
		}(mcp)
	}
	close(start)
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	for r := range results {
		if r.code == 200 {
			successes++
		} else if r.code == 409 {
			conflicts++
		} else {
			t.Fatalf("concurrent: %d %s", r.code, r.body)
		}
	}
	if successes != 1 || conflicts != 1 || len(x.smtp.to(concurrentEmail)) != 1 {
		t.Fatalf("concurrent results: %d %d", successes, conflicts)
	}
	// Other client access operations remain delegated-staff only, even if listed.
	for _, bot := range []*client{service, public} {
		for _, route := range []struct{ method, path string }{{"GET", "/api/v1/client-access?contact_id=" + concurrent}, {"POST", "/api/v1/client-access/" + string(domain.SystemUserID) + "/temporary-password"}, {"POST", "/api/v1/client-access/" + string(domain.SystemUserID) + "/deactivate"}, {"POST", "/api/v1/client-access/" + string(domain.SystemUserID) + "/reactivate"}} {
			r := bot.do(route.method, route.path, nil)
			if r.code != 403 || r.json["code"] != "scope_denied" {
				t.Fatalf("other operation: %d %s", r.code, r.body)
			}
		}
	}
	// Mail outcome never claims a successful delivery when mail is disabled or fails.
	x.admin.must(200, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": ""})
	skipped := makeContact(public, "skipped-invite@example.com")
	if r := call(service, false, map[string]any{"contact_id": skipped}); r.json["mail_status"] != "skipped" {
		t.Fatalf("mail skipped: %s", r.body)
	}
	x.admin.must(200, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": "127.0.0.1"})
	x.admin.must(200, "PATCH", "/api/v1/settings/mail.smtp_port", map[string]any{"value": "1"})
	failed := makeContact(public, "failed-invite@example.com")
	if r := call(public, true, map[string]any{"contact_id": failed}); r.json["mail_status"] != "failed" {
		t.Fatalf("mail failed: %s", r.body)
	}
}
