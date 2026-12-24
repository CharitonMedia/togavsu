package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func TestPasuChatFilingRequiresReadAndFileWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scopes []string
		ok     bool
	}{
		{"chat write only", []string{"pasu_chat:write"}, false},
		{"chat and file write only", []string{"pasu_chat:write", "files:write"}, false},
		{"chat write and read only", []string{"pasu_chat:write", "pasu_chat:read"}, false},
		{"both operations permitted", []string{"pasu_chat:read", "pasu_chat:write", "files:write"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ok := pasuChatFilingScopes(domain.Principal{Source: domain.SourceAPIToken, Scopes: tc.scopes}) == nil; ok != tc.ok {
				t.Fatalf("access granted = %v, want %v", ok, tc.ok)
			}
		})
	}
}

func TestPasuChatFilingIdentityTracksTranscriptAndFolder(t *testing.T) {
	folder := domain.ID("selected-folder")
	if pasuChatDestinationID(&folder, "other-folder") || pasuChatDestinationID(nil, folder) || !pasuChatDestinationID(&folder, folder) {
		t.Fatal("a moved or differently filed transcript matched the selected folder")
	}
	record := pasuChatRecord{ID: "test-conversation", CreatedAt: 100, UpdatedAt: 200}
	messages := []pasuChatMessageView{{Role: "user", Body: "first", State: "complete"}}
	first := pasuChatTranscript(record, messages)
	record.DraftText = "unpublished"
	record.Visibility = "shared"
	record.UpdatedAt = 300
	if pasuChatTranscript(record, messages) != first {
		t.Fatal("draft or visibility altered the filed transcript")
	}
	messages[0].Body = "changed"
	if pasuChatTranscript(record, messages) == first {
		t.Fatal("changed message did not change the transcript")
	}
}

func TestPGPasuChatFilesIntoSelectedMatterFolder(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic chat filing", "", nil)
	folders := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+matter, nil))
	if len(folders) == 0 {
		t.Fatal("expected default folders for a new synthetic matter")
	}
	folder := str(t, folders[len(folders)-1], "id")
	const convs = "/api/v1/pasu/chat/conversations"
	created := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{"matter_id": matter}).json
	id := str(t, created, "id")
	thread := convs + "/" + id
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": created["version"], "draft_text": "Synthetic unsent draft"})
	reopened := d.staff.must(http.StatusOK, "GET", thread, nil).json
	if reopened["draft"].(map[string]any)["text"] != "Synthetic unsent draft" {
		t.Fatal("saved draft did not reopen")
	}
	d.admin.must(http.StatusNotFound, "GET", thread, nil)
	dest := map[string]any{"destination": "matter", "matter_id": matter, "folder_id": folder}
	first := d.staff.must(http.StatusOK, "POST", thread+"/filing", dest).json
	filing := first["filing"].(map[string]any)
	file := str(t, filing, "file_id")
	placed := d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+file, nil).json
	if placed["folder_id"] != folder || placed["matter_id"] != matter || placed["shared_with_client"] == true {
		t.Fatalf("file was not private and in the selected folder: %v", placed)
	}
	current := d.staff.must(http.StatusOK, "GET", thread, nil).json
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": current["version"], "draft_text": "Edited only the draft"})
	repeat := d.staff.must(http.StatusOK, "POST", thread+"/filing", dest).json
	same := repeat["filing"].(map[string]any)
	if repeat["created"] != false || same["file_id"] != file || same["version_id"] != filing["version_id"] {
		t.Fatalf("repeat filing created a new file or version: %v", repeat)
	}
}

func TestPGPasuChatOfficeFilingPreservesAudienceAndRevocation(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic peer", "chat-peer@firm.example", domain.RoleStaff)
	outsider, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic outsider", "chat-out@firm.example", domain.RoleStaff)
	const convs = "/api/v1/pasu/chat/conversations"
	created := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{}).json
	id := str(t, created, "id")
	thread := convs + "/" + id

	filed := d.staff.must(http.StatusOK, "POST", thread+"/filing", map[string]any{"destination": "office"}).json
	fileID := str(t, filed["filing"].(map[string]any), "file_id")

	// Private office transcript: owner reads it; admin, peer, and outsider cannot discover or read it.
	d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+fileID, nil)
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/files/"+fileID, nil)
	peer.must(http.StatusNotFound, "GET", "/api/v1/files/"+fileID, nil)
	outsider.must(http.StatusNotFound, "GET", "/api/v1/files/"+fileID, nil)
	if strings.Contains(outsider.must(http.StatusOK, "GET", "/api/v1/files?library=true", nil).body, fileID) {
		t.Fatal("outsider discovered private chat office transcript in library list")
	}
	if strings.Contains(d.admin.must(http.StatusOK, "GET", "/api/v1/files?library=true", nil).body, fileID) {
		t.Fatal("admin discovered private chat office transcript in library list")
	}
	// Firm-wide activity feed and admin audit log must not expose private office transcript events, files, or conversation IDs.
	for name, who := range map[string]*client{"admin": d.admin, "peer": peer, "outsider": outsider} {
		evBody := who.must(http.StatusOK, "GET", "/api/v1/events", nil).body
		if strings.Contains(evBody, fileID) || strings.Contains(evBody, id) {
			t.Fatalf("%s discovered private chat office transcript in /api/v1/events", name)
		}
	}
	for _, auditPath := range []string{"/api/v1/audit-log?limit=200", "/api/v1/audit-log?entity_type=file"} {
		auditBody := d.admin.must(http.StatusOK, "GET", auditPath, nil).body
		if strings.Contains(auditBody, fileID) || strings.Contains(auditBody, id) {
			t.Fatalf("admin discovered private chat office transcript or conversation id in %s", auditPath)
		}
	}
	if !strings.Contains(d.staff.must(http.StatusOK, "GET", "/api/v1/events", nil).body, fileID) {
		t.Fatal("owner did not see their own chat office transcript filing event")
	}

	// Mark shared and add peer: peer and admin oversight can read (read-only); outsider stays denied.
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": created["version"], "visibility": "shared"})
	share := d.staff.must(http.StatusCreated, "POST", thread+"/shares", map[string]any{"user_id": string(peerID)}).json
	shareID := str(t, share, "id")
	peer.must(http.StatusOK, "GET", "/api/v1/files/"+fileID, nil)
	d.admin.must(http.StatusOK, "GET", "/api/v1/files/"+fileID, nil)
	if !strings.Contains(d.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=file", nil).body, fileID) {
		t.Fatal("admin oversight did not see shared chat office transcript in /api/v1/audit-log")
	}
	outsider.must(http.StatusNotFound, "GET", "/api/v1/files/"+fileID, nil)
	if strings.Contains(outsider.must(http.StatusOK, "GET", "/api/v1/events", nil).body, fileID) {
		t.Fatal("outsider discovered shared chat office transcript in /api/v1/events")
	}
	// Shared reader and oversight admin cannot mutate the owner's transcript.
	peer.must(http.StatusForbidden, "PATCH", "/api/v1/files/"+fileID, map[string]any{"shared_with_client": true})
	d.admin.must(http.StatusForbidden, "PATCH", "/api/v1/files/"+fileID, map[string]any{"shared_with_client": true})

	// Revoke peer share: peer loses file access and event visibility immediately; admin oversight still sees shared conversation.
	d.staff.must(http.StatusOK, "DELETE", "/api/v1/pasu/chat/shares/"+shareID, nil)
	peer.must(http.StatusNotFound, "GET", "/api/v1/files/"+fileID, nil)
	if strings.Contains(peer.must(http.StatusOK, "GET", "/api/v1/files?library=true", nil).body, fileID) {
		t.Fatal("revoked reader still saw chat office transcript in library list")
	}
	if strings.Contains(peer.must(http.StatusOK, "GET", "/api/v1/events", nil).body, fileID) {
		t.Fatal("revoked reader still saw chat office transcript in /api/v1/events")
	}

	// Switch back to private: admin oversight also loses file, event, and audit-log visibility immediately.
	cur := d.staff.must(http.StatusOK, "GET", thread, nil).json
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": cur["version"], "visibility": "private"})
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/files/"+fileID, nil)
	evAfter := d.admin.must(http.StatusOK, "GET", "/api/v1/events", nil).body
	if strings.Contains(evAfter, fileID) || strings.Contains(evAfter, id) {
		t.Fatal("admin still saw chat office transcript event after conversation returned to private")
	}
	for _, auditPath := range []string{"/api/v1/audit-log?limit=200", "/api/v1/audit-log?entity_type=file"} {
		auditAfter := d.admin.must(http.StatusOK, "GET", auditPath, nil).body
		if strings.Contains(auditAfter, fileID) || strings.Contains(auditAfter, id) {
			t.Fatalf("admin still saw chat office transcript or conversation id in %s after returning to private", auditPath)
		}
	}
	d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+fileID, nil)
}

func TestPGPasuChatConversationListPagination(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const convs = "/api/v1/pasu/chat/conversations"
	c1 := str(t, d.staff.must(http.StatusCreated, "POST", convs, map[string]any{}).json, "id")
	c2 := str(t, d.staff.must(http.StatusCreated, "POST", convs, map[string]any{}).json, "id")
	c3 := str(t, d.staff.must(http.StatusCreated, "POST", convs, map[string]any{}).json, "id")

	seen := map[string]bool{}
	cursor, before := "", ""
	pages := 0
	for {
		path := convs + "?limit=1"
		if cursor != "" && before != "" {
			path += "&before=" + before + "&cursor=" + cursor
		}
		resp := d.staff.must(http.StatusOK, "GET", path, nil).json
		rows := resp["conversations"].([]any)
		if len(rows) != 1 {
			t.Fatalf("page %d returned %d rows, want 1", pages+1, len(rows))
		}
		gotID := str(t, rows[0].(map[string]any), "id")
		if seen[gotID] {
			t.Fatalf("duplicate conversation %s across pages", gotID)
		}
		seen[gotID] = true
		pages++
		page := resp["page"].(map[string]any)
		if page["next_cursor"] == nil {
			if page["next_before"] != nil {
				t.Fatalf("next_before set without next_cursor: %v", page)
			}
			break
		}
		cursor = page["next_cursor"].(string)
		before = fmt.Sprintf("%.0f", page["next_before"].(float64))
		if pages > 5 {
			t.Fatal("pagination did not terminate")
		}
	}
	for _, want := range []string{c1, c2, c3} {
		if !seen[want] {
			t.Fatalf("paginated list missed conversation %s (seen=%v)", want, seen)
		}
	}
}

func TestPGPasuChatFilingRejectsMovedOrClientSharedTarget(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matterA, _ := d.matter("Synthetic chat matter A", "", nil)
	matterB, _ := d.matter("Synthetic chat matter B", "", nil)
	folders := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+matterA, nil))
	folderA := str(t, folders[0], "id")
	const convs = "/api/v1/pasu/chat/conversations"
	created := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{"matter_id": matterA}).json
	id := str(t, created, "id")
	thread := convs + "/" + id
	dest := map[string]any{"destination": "matter", "matter_id": matterA, "folder_id": folderA}
	first := d.staff.must(http.StatusOK, "POST", thread+"/filing", dest).json
	fileID := str(t, first["filing"].(map[string]any), "file_id")

	// Sharing the filed transcript with a client blocks subsequent appends to that file.
	d.staff.must(http.StatusOK, "PATCH", "/api/v1/files/"+fileID, map[string]any{"shared_with_client": true})
	d.staff.must(http.StatusNotFound, "POST", thread+"/filing", dest)

	// Moving it to another matter also blocks subsequent appends under the locked check.
	d.staff.must(http.StatusOK, "PATCH", "/api/v1/files/"+fileID, map[string]any{"shared_with_client": false, "matter_id": matterB})
	d.staff.must(http.StatusNotFound, "POST", thread+"/filing", dest)
}

func TestPGPasuChatEffortMetadataDispatchAndCancelledReceipt(t *testing.T) {
	var (
		mu             sync.Mutex
		seenEfforts    []string
		blockRequest   atomic.Bool
		requestReached = make(chan struct{}, 1)
		releaseRequest = make(chan struct{})
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"reason-model","efforts":["low","high"]},{"id":"plain-model"}]}`))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			eff, _ := body["reasoning_effort"].(string)
			mu.Lock()
			seenEfforts = append(seenEfforts, eff)
			mu.Unlock()
			if blockRequest.Load() {
				select {
				case requestReached <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-releaseRequest:
				}
			}
			_, _ = w.Write([]byte(`{"model":"reason-model","choices":[{"message":{"content":"synthetic effort reply"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer close(releaseRequest)

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	conn := pasuConnectionView{
		ID: "chat-local", Revision: 1, Provider: inference.Local, EndpointID: "local-endpoint",
		BaseURL: server.URL + "/v1", AccountID: "local-account", Mode: "local", Enabled: true, HasCredential: false,
	}
	approvals := []inference.Approval{
		{Revision: 1, Route: inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: "reason-model", Operation: inference.Chat}, Approved: true, AllowGeneral: true},
		{Revision: 1, Route: inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: "plain-model", Operation: inference.Chat}, Approved: true, AllowGeneral: true},
	}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{
		"expected_revision": 1, "revision": 2, "connections": []pasuConnectionView{conn}, "approvals": approvals,
	})

	// Picker-open GET /models refreshes provider metadata and binds advertised efforts per exact route.
	modelsResp := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil).json
	byModel := map[string]map[string]any{}
	for _, raw := range modelsResp["models"].([]any) {
		m := raw.(map[string]any)
		byModel[str(t, m, "model")] = m
	}
	if len(byModel["reason-model"]["efforts"].([]any)) != 2 || len(byModel["plain-model"]["efforts"].([]any)) != 0 {
		t.Fatalf("unexpected advertised efforts: %v", byModel)
	}

	const convs = "/api/v1/pasu/chat/conversations"
	conv := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{}).json
	thread := convs + "/" + str(t, conv, "id")

	// Unadvertised effort is rejected with 409 before inference.
	d.staff.must(http.StatusConflict, "POST", thread+"/messages", map[string]any{
		"text": "Synthetic check", "connection_id": conn.ID, "connection_revision": 1, "model": "reason-model", "effort": "max",
	})

	// Advertised effort passes, reaches provider as reasoning_effort, and is recorded on history.
	sent := d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{
		"text": "Synthetic effort question", "connection_id": conn.ID, "connection_revision": 1, "model": "reason-model", "effort": "high",
	}).json
	asstID := str(t, sent["assistant"].(map[string]any), "id")
	deadline := time.Now().Add(5 * time.Second)
	var settled map[string]any
	for time.Now().Before(deadline) {
		view := d.staff.must(http.StatusOK, "GET", thread, nil).json
		for _, raw := range view["messages"].([]any) {
			m := raw.(map[string]any)
			if str(t, m, "id") == asstID && str(t, m, "state") == "complete" {
				settled = m
				break
			}
		}
		if settled != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if settled == nil || settled["effort"] != "high" || settled["provider"] == "" || settled["marker"] == "" {
		t.Fatalf("completed reply missing effort/provider/marker: %v", settled)
	}
	mu.Lock()
	if len(seenEfforts) != 1 || seenEfforts[0] != "high" {
		mu.Unlock()
		t.Fatalf("provider received efforts %v, want [high]", seenEfforts)
	}
	mu.Unlock()

	// Cancel a dispatched reply after it reaches the provider: state stays cancelled AND receipt attaches.
	blockRequest.Store(true)
	sent2 := d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{
		"text": "Synthetic cancel question", "connection_id": conn.ID, "connection_revision": 1, "model": "reason-model", "effort": "low",
	}).json
	cancelID := str(t, sent2["assistant"].(map[string]any), "id")
	select {
	case <-requestReached:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatched reply did not reach synthetic provider")
	}
	d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/chat/messages/"+cancelID+"/cancel", nil)

	deadline = time.Now().Add(5 * time.Second)
	var cancelled map[string]any
	for time.Now().Before(deadline) {
		view := d.staff.must(http.StatusOK, "GET", thread, nil).json
		for _, raw := range view["messages"].([]any) {
			m := raw.(map[string]any)
			if str(t, m, "id") == cancelID && m["provider"] != nil && m["provider"] != "" && m["marker"] != nil && m["marker"] != "" {
				cancelled = m
				break
			}
		}
		if cancelled != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cancelled == nil || cancelled["state"] != "cancelled" || cancelled["provider"] == "" || cancelled["marker"] == "" {
		t.Fatalf("cancelled dispatched reply did not retain state + provider/marker receipt: %v", cancelled)
	}
}
