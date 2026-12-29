package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func pasuChatRefreshModels(t *testing.T, d *docs, server *httptest.Server) pasuConnectionView {
	t.Helper()
	conn := pasuConnectionView{
		ID: "chat-refresh-local", Revision: 1, Provider: inference.Local, EndpointID: "refresh-endpoint",
		BaseURL: server.URL + "/v1", AccountID: "refresh-account", Mode: "local", Enabled: true, HasCredential: false,
	}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{
		"expected_revision": 1, "revision": 2, "connections": []pasuConnectionView{conn},
		"approvals": []inference.Approval{{
			Revision: 1, Route: inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: "refresh-model", Operation: inference.Chat},
			Approved: true, AllowGeneral: true,
		}},
	})
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil)
	return conn
}

func pasuChatWaitBody(t *testing.T, c *client, path, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var view map[string]any
	for time.Now().Before(deadline) {
		view = c.must(http.StatusOK, "GET", path, nil).json
		msgs, _ := view["messages"].([]any)
		for _, raw := range msgs {
			m := raw.(map[string]any)
			if str(t, m, "body") == want && (m["role"] == "user" || m["state"] == "complete") {
				return view
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("conversation %s never stored %q: %v", path, want, view)
	return nil
}

// pasuChatWaitMessage waits until one answer is over.
func pasuChatWaitMessage(t *testing.T, c *client, thread, id string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		for _, raw := range c.must(http.StatusOK, "GET", thread, nil).json["messages"].([]any) {
			if m := raw.(map[string]any); m["id"] == id && m["state"] != "pending" {
				return m
			}
		}
	}
	t.Fatalf("the answer %s was never over", id)
	return nil
}

func pasuChatListIDs(t *testing.T, c *client, path string) []string {
	t.Helper()
	resp := c.must(http.StatusOK, "GET", path, nil).json
	var ids []string
	for _, raw := range resp["conversations"].([]any) {
		ids = append(ids, str(t, raw.(map[string]any), "id"))
	}
	return ids
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func TestPGPasuChatRefreshClearsRevokedRecipientAccess(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"refresh-model"}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"model":"refresh-model","choices":[{"message":{"content":"synthetic refresh reply"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	conn := pasuChatRefreshModels(t, d, server)
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic chat recipient", "chat-refresh-peer@firm.example", domain.RoleStaff)
	outsider, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic chat outsider", "chat-refresh-out@firm.example", domain.RoleStaff)

	own := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	ownID := str(t, own, "id")
	d.staff.must(http.StatusOK, "PATCH", "/api/v1/pasu/chat/conversations/"+ownID, map[string]any{
		"version": own["version"], "draft_text": "OWNER_ORIGINAL_DRAFT",
	})

	recipientOwn := peer.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	recipientOwnID := str(t, recipientOwn, "id")
	peer.must(http.StatusOK, "PATCH", "/api/v1/pasu/chat/conversations/"+recipientOwnID, map[string]any{
		"version": recipientOwn["version"], "draft_text": "UNRELATED_DRAFT",
	})

	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	id := str(t, created, "id")
	thread := "/api/v1/pasu/chat/conversations/" + id
	d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{
		"text": "SUNFLOWER", "connection_id": conn.ID, "connection_revision": 1, "model": "refresh-model",
	})
	pasuChatWaitBody(t, d.staff, thread, "SUNFLOWER")

	shared := d.staff.must(http.StatusOK, "GET", thread, nil).json
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": shared["version"], "visibility": "shared"})
	share := d.staff.must(http.StatusCreated, "POST", thread+"/shares", map[string]any{"user_id": string(peerID)}).json
	shareID := str(t, share, "id")

	peerView := peer.must(http.StatusOK, "GET", thread, nil).json
	if !strings.Contains(peer.must(http.StatusOK, "GET", thread, nil).body, "SUNFLOWER") {
		t.Fatalf("recipient did not receive the shared SUNFLOWER transcript: %v", peerView)
	}
	if !containsID(pasuChatListIDs(t, peer, "/api/v1/pasu/chat/conversations"), id) {
		t.Fatal("shared conversation missing from recipient list")
	}
	page := peer.must(http.StatusOK, "GET", "/pasu?view=chat", nil).body
	if !strings.Contains(page, "data-chat-refresh") || !strings.Contains(page, "Refresh list") {
		t.Fatal("recipient chat page did not render the refresh control")
	}
	d.admin.must(http.StatusOK, "GET", thread, nil)
	outsider.must(http.StatusNotFound, "GET", thread, nil)
	d.acct.must(http.StatusForbidden, "GET", "/api/v1/pasu/chat/conversations", nil)

	d.staff.must(http.StatusOK, "DELETE", "/api/v1/pasu/chat/shares/"+shareID, nil)

	peer.must(http.StatusNotFound, "GET", thread, nil)
	if containsID(pasuChatListIDs(t, peer, "/api/v1/pasu/chat/conversations"), id) {
		t.Fatal("revoked conversation remained in the recipient list")
	}
	if strings.Contains(peer.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations", nil).body, "SUNFLOWER") {
		t.Fatal("revoked SUNFLOWER transcript remained in the recipient list payload")
	}
	if !strings.Contains(peer.must(http.StatusOK, "GET", "/pasu?view=chat", nil).body, "data-pasu-chat") {
		t.Fatal("recipient chat page disappeared after revocation")
	}
	if !containsID(pasuChatListIDs(t, peer, "/api/v1/pasu/chat/conversations"), recipientOwnID) {
		t.Fatal("recipient lost their unrelated conversation after revocation")
	}
	kept := peer.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations/"+recipientOwnID, nil).json
	if kept["draft"].(map[string]any)["text"] != "UNRELATED_DRAFT" {
		t.Fatalf("unrelated recipient draft was not preserved: %v", kept["draft"])
	}

	owner := d.staff.must(http.StatusOK, "GET", thread, nil).json
	if str(t, owner, "id") != id || !strings.Contains(d.staff.must(http.StatusOK, "GET", thread, nil).body, "SUNFLOWER") {
		t.Fatal("owner lost the original conversation after revoking the recipient")
	}
	original := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations/"+ownID, nil).json
	if original["draft"].(map[string]any)["text"] != "OWNER_ORIGINAL_DRAFT" {
		t.Fatalf("owner original draft changed: %v", original["draft"])
	}
	d.admin.must(http.StatusOK, "GET", thread, nil)
	if !containsID(pasuChatListIDs(t, d.admin, "/api/v1/pasu/chat/conversations"), id) {
		t.Fatal("admin oversight lost the still-shared conversation")
	}

	reshare := d.staff.must(http.StatusCreated, "POST", thread+"/shares", map[string]any{"user_id": string(peerID)}).json
	if str(t, reshare, "user_id") != string(peerID) {
		t.Fatalf("re-share did not restore the recipient: %v", reshare)
	}
	if !strings.Contains(peer.must(http.StatusOK, "GET", thread, nil).body, "SUNFLOWER") {
		t.Fatal("deliberate re-sharing did not restore the recipient transcript")
	}
	if !containsID(pasuChatListIDs(t, peer, "/api/v1/pasu/chat/conversations"), id) {
		t.Fatal("re-shared conversation missing from recipient list")
	}
}

func TestPGPasuChatRefreshPaginationKeepsAuthorizedSelection(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic page recipient", "chat-page-peer@firm.example", domain.RoleStaff)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.max_page_size", map[string]any{"value": 1})

	older := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	olderID := str(t, older, "id")
	d.staff.must(http.StatusOK, "PATCH", "/api/v1/pasu/chat/conversations/"+olderID, map[string]any{
		"version": older["version"], "visibility": "shared",
	})
	d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations/"+olderID+"/shares", map[string]any{"user_id": string(peerID)})

	newer := peer.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	newerID := str(t, newer, "id")

	first := peer.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations?limit=1", nil).json
	rows := first["conversations"].([]any)
	if len(rows) != 1 {
		t.Fatalf("page size 1 returned %d rows", len(rows))
	}
	if str(t, rows[0].(map[string]any), "id") != newerID {
		t.Fatalf("newest conversation was not first: %v", rows)
	}
	page := first["page"].(map[string]any)
	if page["next_cursor"] == nil {
		t.Fatal("expected a second page for the still-shared older conversation")
	}
	peer.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations/"+olderID, nil)
	second := peer.must(http.StatusOK, "GET", fmt.Sprintf("/api/v1/pasu/chat/conversations?limit=1&before=%.0f&cursor=%s",
		page["next_before"].(float64), page["next_cursor"].(string)), nil).json
	if str(t, second["conversations"].([]any)[0].(map[string]any), "id") != olderID {
		t.Fatalf("second page missed the still-shared conversation: %v", second)
	}

	d.staff.must(http.StatusOK, "PATCH", "/api/v1/pasu/chat/conversations/"+olderID, map[string]any{
		"version": d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations/"+olderID, nil).json["version"], "visibility": "private",
	})
	peer.must(http.StatusNotFound, "GET", "/api/v1/pasu/chat/conversations/"+olderID, nil)
	if containsID(pasuChatListIDs(t, peer, "/api/v1/pasu/chat/conversations?limit=1"), olderID) {
		t.Fatal("privatized conversation remained on the recipient's first page")
	}
	peer.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations/"+newerID, nil)
}

func pasuChatBrowserCookies(t *testing.T, c *client, base string) []map[string]string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	var cookies []map[string]string
	for _, ck := range c.http.Jar.Cookies(u) {
		cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
	}
	if len(cookies) == 0 {
		t.Fatal("no session cookies for browser context")
	}
	return cookies
}

func TestPGPasuChatRefreshBrowserClearsRevokedConversation(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	if os.Getenv("CHROME") == "" || os.Getenv("PLAYWRIGHT_MODULE") == "" {
		t.Skip("CHROME and PLAYWRIGHT_MODULE are required for the two-context browser check")
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"refresh-model"}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"model":"refresh-model","choices":[{"message":{"content":"synthetic refresh reply"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	conn := pasuChatRefreshModels(t, d, server)
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic browser recipient", "chat-refresh-browser@firm.example", domain.RoleStaff)

	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	id := str(t, created, "id")
	thread := "/api/v1/pasu/chat/conversations/" + id
	d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{
		"text": "SUNFLOWER", "connection_id": conn.ID, "connection_revision": 1, "model": "refresh-model",
	})
	pasuChatWaitBody(t, d.staff, thread, "SUNFLOWER")
	shared := d.staff.must(http.StatusOK, "GET", thread, nil).json
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": shared["version"], "visibility": "shared"})
	d.staff.must(http.StatusCreated, "POST", thread+"/shares", map[string]any{"user_id": string(peerID)})
	if !strings.Contains(peer.must(http.StatusOK, "GET", thread, nil).body, "SUNFLOWER") {
		t.Fatal("recipient did not receive the shared SUNFLOWER transcript")
	}

	out := t.TempDir()
	plan := map[string]any{
		"base":             d.srv.URL,
		"conversationId":   id,
		"ownerCookies":     pasuChatBrowserCookies(t, d.staff, d.srv.URL),
		"recipientCookies": pasuChatBrowserCookies(t, peer, d.srv.URL),
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(out, "plan.json")
	if err := os.WriteFile(planPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	root := moduleRoot(t)
	cmd := exec.Command("node",
		nodeVisiblePath(filepath.Join(root, "internal", "core", "testdata", "pasu-chat-refresh-browser.mjs")),
		nodeVisiblePath(planPath),
		nodeVisiblePath(out),
	)
	cmd.Dir = root
	cmd.Env = os.Environ()
	browserOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Pasu chat two-context browser: %v\n%s", err, browserOut)
	}
	t.Logf("Pasu chat two-context browser: %s", browserOut)

	peer.must(http.StatusNotFound, "GET", thread, nil)
	if containsID(pasuChatListIDs(t, peer, "/api/v1/pasu/chat/conversations"), id) {
		t.Fatal("revoked conversation remained in the recipient list")
	}
	if !strings.Contains(d.staff.must(http.StatusOK, "GET", thread, nil).body, "SUNFLOWER") {
		t.Fatal("owner lost the original conversation after revoking the recipient")
	}
}
