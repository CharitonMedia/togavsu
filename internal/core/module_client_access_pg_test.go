package core

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// Real core, signed installs, synthetic Postgres, API and MCP. No coretest stand-in.
// AC-029 P6, P7 and F9 through F14.
func TestModuleClientInvitations(t *testing.T) {
	baseTime := time.Now().UTC()
	var clockOffset atomic.Int64
	now := func() time.Time { return baseTime.Add(time.Duration(clockOffset.Load())) }
	x := newExt(t, func(c *Config) { c.Now = now })
	x.trustKey("Synthetic intake key", x.priv.Public().(ed25519.PublicKey))
	install := func(id string, grantScope, publicGrant bool) *client {
		t.Helper()
		x.rt.Serve(id, func(m testkit.Module) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(r.Header.Get(modules.PublicStepHeader)))
			})
		})
		scopes := "  - scope: contacts:read\n    reason: Read intake contacts.\n  - scope: client_access:read\n    reason: Check staff access.\n  - scope: public_pages:serve\n    reason: Intake page.\n  - scope: contacts:write\n    reason: New clients.\n"
		if grantScope {
			scopes += "  - scope: client_access:write\n    reason: Invite new clients.\n"
		}
		operations := "public_pages:\n  - path: /intake\npublic_operations:\n  - createContact\n"
		if publicGrant {
			operations += "  - grantClientAccess\n  - getClientAccess\n  - resetClientAccessPassword\n  - deactivateClientAccess\n  - reactivateClientAccess\n"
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
		workflow, err := x.app.Modules.PublicWorkflow(r.body, id)
		if err != nil {
			t.Fatal(err)
		}
		if next, err := x.app.Modules.PublicWorkflow(again.body, id); err != nil || next != workflow {
			t.Fatalf("public page lost its workflow: %q %v", next, err)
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
		})
		id := str(t, c.json, "id")
		if email != "" {
			x.admin.must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{
				"contact_id": id, "email": email, "primary": true,
			})
		}
		return id
	}
	// Forged creation-provenance fields on POST /api/v1/contacts are refused as unknown fields.
	if spoof := public.do("POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Avery", "family_name": "Spoof",
		"created_module_id": "portal-intake", "created_workflow_id": "claimed",
	}); spoof.code != http.StatusBadRequest {
		t.Fatalf("spoofed creation provenance fields: %d %s", spoof.code, spoof.body)
	}
	mcpCall := func(bot *client, name string, args map[string]any, headers ...string) resp {
		t.Helper()
		r := bot.do("POST", "/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
				"name": name, "arguments": args,
			},
		}, headers...)
		result, ok := r.json["result"].(map[string]any)
		if r.code != http.StatusOK || !ok {
			t.Fatalf("MCP: %s", r.body)
		}
		obj, ok := result["structuredContent"].(map[string]any)
		if !ok {
			t.Fatalf("MCP content: %s", r.body)
		}
		status := http.StatusOK
		if code, _ := obj["code"].(string); code != "" {
			status = map[string]int{"scope_denied": 403, "not_found": 404, "conflict": 409, "validation": 400}[code]
		}
		return resp{code: status, body: r.body, json: obj}
	}
	call := func(bot *client, mcp bool, body any, headers ...string) resp {
		t.Helper()
		if !mcp {
			return bot.do("POST", "/api/v1/client-access", body, headers...)
		}
		return mcpCall(bot, "grantClientAccess", map[string]any{"body": body}, headers...)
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
	refuse := func(bot *client, mcp bool, id, code string, status int, headers ...string) {
		t.Helper()
		before := security()
		mailBefore := len(x.smtp.messages())
		r := call(bot, mcp, map[string]any{"contact_id": id, "email": "override@example.com"}, headers...)
		if r.code != status || r.json["code"] != code {
			t.Fatalf("refusal want %d %s: %d %s", status, code, r.code, r.body)
		}
		if after := security(); after != before {
			t.Fatal("refusal changed accounts, passwords or sessions")
		}
		if len(x.smtp.messages()) != mailBefore {
			t.Fatal("refusal sent mail")
		}
	}
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.name", map[string]any{"value": "Sample Law Co"})
	for _, mcp := range []bool{false, true} {
		for _, bot := range []*client{service, public} {
			email := fmt.Sprintf("invite-%t-%t@example.com", mcp, bot == public)
			id := makeContact(public, email)
			matter, _ := x.matter("Portal intake", "", nil)
			x.admin.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
				"matter_id": matter, "contact_id": id, "role": "client",
			})
			r := call(bot, mcp, map[string]any{"contact_id": id, "email": "override@example.com"})
			if r.code != 200 || r.json["created"] != true || r.json["email"] != email || r.json["mail_status"] != "sent" {
				t.Fatalf("grant: %d %s", r.code, r.body)
			}
			// Only the visitor on the public page gets the address to choose a password.
			if link, _ := r.json["choose_password_path"].(string); strings.HasPrefix(link, firstPasswordPath+"?token=") != (bot == public) {
				t.Fatalf("the link to choose a password: %q", link)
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
			for _, want := range []string{"Sample Law Co", "https://firm.example/login", "Email: " + email, "choose your own password the first time"} {
				if !strings.Contains(mail, want) {
					t.Fatalf("mail missing %q", want)
				}
			}
			password := invitationPassword(t, mail)
			for _, source := range []string{r.body, x.admin.must(200, "GET", "/api/v1/audit-log?limit=200", nil).body, x.admin.must(200, "GET", "/api/v1/events?limit=200", nil).body} {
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
			portal.must(http.StatusNoContent, "POST", "/api/v1/me/password", map[string]string{"current_password": password, "new_password": "new-synthetic-client-password"})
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
		staffCreated := makeContact(x.staff, "")
		serviceCreated := makeContact(service, "")
		noEmail := makeContact(public, "")
		for _, bot := range []*client{service, public} {
			refuse(bot, mcp, staffCreated, "not_found", 404)
			refuse(bot, mcp, serviceCreated, "not_found", 404)
			refuse(bot, mcp, string(domain.SystemUserID), "not_found", 404)
			refuse(bot, mcp, "", "validation", 400)
			refuse(bot, mcp, "bad-id", "validation", 400)
			refuse(bot, mcp, noEmail, "validation", 400)
		}
		refuse(step("other-intake"), mcp, eligible, "not_found", 404)
		refuse(noScope, mcp, eligible, "scope_denied", 403)
		refuse(step("no-invite-scope"), mcp, eligible, "scope_denied", 403)
		unlistedPublic := step("unlisted-intake")
		unlistedContact := makeContact(unlistedPublic, fmt.Sprintf("unlisted-%t@example.com", mcp))
		refuse(unlistedPublic, mcp, unlistedContact, "scope_denied", 403)
		t.Run(fmt.Sprintf("unlisted public step header MCP=%t", mcp), func(t *testing.T) {
			refuse(unlisted, mcp, unlistedContact, "scope_denied", 403, modules.PublicStepHeader, unlistedPublic.bearer)
		})
		// A service token does not need a public_operations entry.
		own := makeContact(step("unlisted-intake"), fmt.Sprintf("own-%t@example.com", mcp))
		if r := call(unlisted, mcp, map[string]any{"contact_id": own}); r.code != 200 {
			t.Fatalf("unlisted service: %s", r.body)
		}
		used := makeContact(public, "sam@firm.example")
		for _, bot := range []*client{service, public} {
			refuse(bot, mcp, used, "conflict", 409)
		}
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
	u, found, err := x.app.Identity.UserByContact(context.Background(), domain.ID(concurrent))
	if err != nil || !found {
		t.Fatalf("concurrent user: %v", err)
	}
	var accounts int
	if err := x.app.Pool.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM core.users WHERE contact_id=$1`, concurrent).Scan(&accounts); err != nil || accounts != 1 {
		t.Fatalf("concurrent account count: %d %v", accounts, err)
	}
	// The losing request cannot invalidate the password mailed by the winning request.
	concurrentPortal := newClient(t, x.srv.URL)
	concurrentPassword := invitationPassword(t, x.smtp.to(concurrentEmail)[0].Data)
	concurrentPortal.must(200, "POST", "/api/v1/auth/login", map[string]string{"email": concurrentEmail, "password": concurrentPassword})
	concurrentPortal.must(403, "GET", "/api/v1/me", nil)
	// All four operations have scopes and are explicitly listed as public operations.
	// Service/public calls still cannot read credentials or mutate an existing account.
	for _, bot := range []*client{service, public} {
		for _, route := range []struct {
			method, path, name string
			args               map[string]any
		}{
			{"GET", "/api/v1/client-access?contact_id=" + concurrent, "getClientAccess", map[string]any{"query": map[string]any{"contact_id": concurrent}}},
			{"POST", "/api/v1/client-access/" + string(u.ID) + "/temporary-password", "resetClientAccessPassword", map[string]any{"path": map[string]string{"user_id": string(u.ID)}}},
			{"POST", "/api/v1/client-access/" + string(u.ID) + "/deactivate", "deactivateClientAccess", map[string]any{"path": map[string]string{"user_id": string(u.ID)}}},
			{"POST", "/api/v1/client-access/" + string(u.ID) + "/reactivate", "reactivateClientAccess", map[string]any{"path": map[string]string{"user_id": string(u.ID)}}},
		} {
			for _, mcp := range []bool{false, true} {
				before, mailBefore := security(), len(x.smtp.messages())
				var r resp
				if mcp {
					r = mcpCall(bot, route.name, route.args)
				} else {
					r = bot.do(route.method, route.path, nil)
				}
				if r.code != 403 || r.json["code"] != "scope_denied" {
					t.Fatalf("%s MCP=%t: %d %s", route.name, mcp, r.code, r.body)
				}
				if security() != before || len(x.smtp.messages()) != mailBefore {
					t.Fatal("refused operation changed security state or sent mail")
				}
			}
		}
	}
	// Delegated staff keep the existing creation, email override and refresh behavior.
	ct := x.staff.must(http.StatusCreated, "POST", "/api/v1/modules/portal-intake/context-tokens", map[string]any{})
	viewer := str(t, ct.json, "token")
	serviceCalls := func() int {
		t.Helper()
		return x.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity = 'service_call' AND field = 'operation' AND new_value = 'grantClientAccess' AND reason LIKE '%module=portal-intake%'`)
	}
	for _, mcp := range []bool{false, true} {
		_, contact := x.matter("Staff portal client", fmt.Sprintf("on-file-%t@example.com", mcp), nil)
		email := fmt.Sprintf("staff-override-%t@example.com", mcp)
		beforeGrant := serviceCalls()
		grant := call(service, mcp, map[string]any{"contact_id": contact, "email": email}, modules.ContextHeader, viewer)
		if grant.code != 200 || grant.json["created"] != true || grant.json["email"] != email || grant.json["mail_status"] != "sent" {
			t.Fatalf("delegated creation: %d %s", grant.code, grant.body)
		}
		if calls := serviceCalls() - beforeGrant; calls != 1 {
			t.Fatalf("delegated creation MCP=%t wrote %d service_call rows, want 1", mcp, calls)
		}
		uid := str(t, grant.json, "user_id")
		messages := x.smtp.to(email)
		if len(messages) != 1 {
			t.Fatal("delegated creation did not use the email override")
		}
		password := invitationPassword(t, messages[0].Data)
		portal := newClient(t, x.srv.URL)
		login := portal.must(200, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": password})
		portal.csrf = str(t, login.json, "csrf_token")
		portal.must(http.StatusNoContent, "POST", "/api/v1/me/password", map[string]string{"current_password": password, "new_password": "synthetic-staff-client-password"})
		portal.must(200, "GET", "/api/v1/me", nil)
		beforeRefresh := serviceCalls()
		refresh := call(service, mcp, map[string]any{"contact_id": contact}, modules.ContextHeader, viewer)
		if refresh.code != 200 || refresh.json["created"] != false || refresh.json["user_id"] != uid || refresh.json["mail_status"] != "sent" {
			t.Fatalf("delegated refresh: %d %s", refresh.code, refresh.body)
		}
		if calls := serviceCalls() - beforeRefresh; calls != 1 {
			t.Fatalf("delegated refresh MCP=%t wrote %d service_call rows, want 1", mcp, calls)
		}
		portal.must(http.StatusUnauthorized, "GET", "/api/v1/me", nil)
		messages = x.smtp.to(email)
		if len(messages) != 2 {
			t.Fatal("delegated refresh did not send a second invitation")
		}
		freshPassword := invitationPassword(t, messages[1].Data)
		if password == freshPassword {
			t.Fatal("delegated refresh reused the password")
		}
		login = portal.must(200, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": freshPassword})
		portal.csrf = str(t, login.json, "csrf_token")
		portal.must(http.StatusForbidden, "GET", "/api/v1/me", nil)
	}
	// Contact creation over MCP carries the same verified workflow into the grant.
	mcpContact := mcpCall(public, "createContact", map[string]any{"body": map[string]any{"kind": "person", "given_name": "MCP", "family_name": "Client"}})
	contact := str(t, mcpContact.json, "id")
	x.admin.must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{"contact_id": contact, "email": "mcp-created@example.com", "primary": true})
	if r := call(public, true, map[string]any{"contact_id": contact}); r.code != 200 || r.json["created"] != true {
		t.Fatalf("MCP-created contact: %d %s", r.code, r.body)
	}
	// Mail outcome never claims a successful delivery when mail is disabled or fails.
	x.admin.must(200, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": ""})
	skipped := makeContact(public, "skipped-invite@example.com")
	if r := call(service, false, map[string]any{"contact_id": skipped}); r.code != 200 || r.json["created"] != true || r.json["mail_status"] != "skipped" || len(x.smtp.to("skipped-invite@example.com")) != 0 {
		t.Fatalf("mail skipped: %s", r.body)
	}
	x.admin.must(200, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": "127.0.0.1"})
	x.smtp.setReject(true)
	failed := makeContact(public, "failed-invite@example.com")
	if r := call(public, true, map[string]any{"contact_id": failed}); r.code != 200 || r.json["created"] != true || r.json["mail_status"] != "failed" || len(x.smtp.to("failed-invite@example.com")) != 0 {
		t.Fatalf("mail failed: %s", r.body)
	}

	x.smtp.setReject(false)
	t.Run("page credentials renew within the same workflow", func(t *testing.T) {
		anon := newClient(t, x.srv.URL)
		pagePath := "/p/portal-intake/intake"
		first := anon.must(http.StatusOK, "GET", pagePath, nil).body
		workflow, err := x.app.Modules.PublicWorkflow(first, "portal-intake")
		if err != nil {
			t.Fatal(err)
		}
		bot := newClient(t, x.srv.URL)
		bot.bearer = first
		contacts := []string{
			makeContact(bot, "renewed-api@example.com"),
			makeContact(bot, "renewed-mcp@example.com"),
		}
		// Each visit is within the current cookie's lifetime, but the second
		// visit is well past the original credential's 30-minute expiry.
		for _, minute := range []int{29, 58} {
			clockOffset.Store(int64(time.Duration(minute) * time.Minute))
			page := anon.must(http.StatusOK, "GET", pagePath, nil)
			claims, err := modules.VerifyStepToken(x.app.Modules.PublicStepKey(), page.body, now())
			if err != nil || claims.ModuleID != "portal-intake" || claims.Nonce != workflow || claims.ExpiresAt != now().Add(30*time.Minute).Unix() {
				t.Fatalf("page at minute %d did not renew its credential in the same workflow: %+v %v", minute, claims, err)
			}
			bot.bearer = page.body
			clockOffset.Store(int64(time.Duration(minute+2) * time.Minute))
			// A browser call still works after the preceding page's token expired.
			bot.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
				"kind": "person", "given_name": "Later", "family_name": "Page",
			})
		}
		if _, err := x.app.Modules.PublicWorkflow(first, "portal-intake"); err == nil {
			t.Fatal("original page credential is still valid after 60 minutes")
		}
		for i, mcp := range []bool{false, true} {
			if r := call(bot, mcp, map[string]any{"contact_id": contacts[i]}); r.code != 200 || r.json["created"] != true || r.json["mail_status"] != "sent" {
				t.Fatalf("invite early contact after 60 minutes MCP=%t: %d %s", mcp, r.code, r.body)
			}
		}
		// An absent, invalid, expired or different module's cookie starts a
		// separate workflow. It cannot carry the earlier contact's provenance.
		wrongModule, err := modules.IssueStepToken(x.app.Modules.PublicStepKey(), "other-intake", 30*time.Minute, now())
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ name, token string }{
			{"absent", ""}, {"invalid", "x" + bot.bearer}, {"expired", first}, {"wrong module", wrongModule},
		} {
			t.Run(tc.name+" cookie", func(t *testing.T) {
				browser := newClient(t, x.srv.URL)
				pageURL, err := url.Parse(x.srv.URL + pagePath)
				if err != nil {
					t.Fatal(err)
				}
				if tc.token != "" {
					browser.http.Jar.SetCookies(pageURL, []*http.Cookie{{Name: "togavsu_public_workflow", Value: tc.token, Path: "/p/portal-intake"}})
				}
				page := browser.must(http.StatusOK, "GET", pagePath, nil)
				next, err := x.app.Modules.PublicWorkflow(page.body, "portal-intake")
				if err != nil || next == workflow || next == "" {
					t.Fatalf("invalid cookie preserved workflow: %q %v", next, err)
				}
				if tc.token == wrongModule {
					other, err := x.app.Modules.PublicWorkflow(wrongModule, "other-intake")
					if err != nil || next == other {
						t.Fatal("another module's workflow was re-signed for this module")
					}
				}
				visitor := newClient(t, x.srv.URL)
				visitor.bearer = page.body
				for _, mcp := range []bool{false, true} {
					refuse(visitor, mcp, contacts[0], "not_found", 404)
				}
			})
		}
	})
}

func invitationPassword(t *testing.T, mail string) string {
	t.Helper()
	for _, line := range strings.Split(mail, "\n") {
		if strings.HasPrefix(line, "Temporary password: ") {
			password := strings.TrimSpace(strings.TrimPrefix(line, "Temporary password: "))
			if len(password) >= 12 {
				return password
			}
		}
	}
	t.Fatal("missing temporary password in core mail")
	return ""
}
