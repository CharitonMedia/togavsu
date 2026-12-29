package core

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPGPasuChatNamesSearchAndTrash(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"refresh-model"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"refresh-model","choices":[{"message":{"content":"MARIGOLD reply"}}]}`))
	}))
	defer server.Close()
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	conn := pasuChatRefreshModels(t, d, server)
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic list peer", "chat-list-peer@firm.example", domain.RoleStaff)
	const base = "/api/v1/pasu/chat/conversations"

	// What a new chat starts with is known before one exists, and asking makes none.
	start := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/start", nil).json
	if _, ok := start["blocked"].(bool); !ok {
		t.Fatalf("start says nothing of the model: %v", start)
	}
	d.staff.must(http.StatusNotFound, "GET", "/api/v1/pasu/chat/start?matter_id=nothing-here", nil)
	d.acct.must(http.StatusForbidden, "GET", "/api/v1/pasu/chat/start", nil)
	if got := pasuChatListIDs(t, d.staff, base); len(got) != 0 {
		t.Fatalf("asking for the start made %v", got)
	}

	id := str(t, d.staff.must(http.StatusCreated, "POST", base, map[string]any{}).json, "id")
	thread := base + "/" + id
	d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{
		"text": "How long does probate\ntake in Missouri?", "connection_id": conn.ID, "connection_revision": 1, "model": "refresh-model",
	})
	view := pasuChatWaitBody(t, d.staff, thread, "MARIGOLD reply")
	if view["title"] != "How long does probate take in Missouri?" {
		t.Fatalf("the chat is named %v", view["title"])
	}
	reply := view["messages"].([]any)[1].(map[string]any)
	if reply["model_name"] == "" || reply["model_name"] == nil || reply["connection_name"] == nil {
		t.Fatalf("the reply doesn't name its model: %v", reply)
	}

	// A new name, with the version the page read; a longer one than the list holds is refused.
	named := d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": view["version"], "title": "  Probate   timing "}).json
	if named["title"] != "Probate timing" || named["updated_at"] != view["updated_at"] {
		t.Fatalf("renaming gave %v at %v, was %v", named["title"], named["updated_at"], view["updated_at"])
	}
	d.staff.must(http.StatusConflict, "PATCH", thread, map[string]any{"version": view["version"], "title": "Stale"})
	for _, title := range []string{" ", strings.Repeat("a", domain.PasuChatTitleMaxChars+1)} {
		if code := d.staff.do("PATCH", thread, map[string]any{"version": named["version"], "title": title}).code; code != http.StatusBadRequest && code != http.StatusUnprocessableEntity {
			t.Fatalf("a name of %d characters answered %d", len(title), code)
		}
	}

	// A search reads names and what was said, on both sides, and never a stranger's chat.
	found := func(c *client, q string) bool {
		return containsID(pasuChatListIDs(t, c, base+"?q="+url.QueryEscape(q)), id)
	}
	for q, want := range map[string]bool{"probate TIMING": true, "missouri probate": true, "marigold": true, "probate zebra": false} {
		if found(d.staff, q) != want {
			t.Errorf("searching for %q finds the chat: %v, want %v", q, !want, want)
		}
	}
	if found(peer, "marigold") {
		t.Fatal("a search found a colleague's private chat")
	}

	// In the trash a chat is out of every reach but its owner's Restore.
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": named["version"], "visibility": "shared"})
	d.staff.must(http.StatusCreated, "POST", thread+"/shares", map[string]any{"user_id": string(peerID)})
	peer.must(http.StatusForbidden, "DELETE", thread, nil)
	peer.must(http.StatusOK, "GET", thread, nil)
	d.staff.must(http.StatusOK, "DELETE", thread, nil)
	for _, c := range []*client{d.staff, peer, d.admin} {
		c.must(http.StatusNotFound, "GET", thread, nil)
		if containsID(pasuChatListIDs(t, c, base), id) || found(c, "marigold") {
			t.Fatal("a deleted chat is still listed")
		}
	}
	if !containsID(pasuChatListIDs(t, d.staff, base+"?trashed=true"), id) || containsID(pasuChatListIDs(t, peer, base+"?trashed=true"), id) || containsID(pasuChatListIDs(t, d.admin, base+"?trashed=true"), id) {
		t.Fatal("the trash isn't its owner's alone")
	}
	d.staff.must(http.StatusNotFound, "POST", thread+"/messages", map[string]any{
		"text": "Too late", "connection_id": conn.ID, "connection_revision": 1, "model": "refresh-model",
	})
	peer.must(http.StatusNotFound, "POST", thread+"/restore", nil)
	d.staff.must(http.StatusOK, "POST", thread+"/restore", nil)
	if back := d.staff.must(http.StatusOK, "GET", thread, nil); !strings.Contains(back.body, "MARIGOLD reply") || back.json["title"] != "Probate timing" {
		t.Fatalf("restoring lost something: %.400s", back.body)
	}
	peer.must(http.StatusOK, "GET", thread, nil)
}
