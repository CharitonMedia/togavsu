package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// chatModel is a stand-in model that keeps what it was asked. Its answers count up.
type chatModel struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
	next  string
}

// answer sets what the model says from now on, in place of its count.
func (m *chatModel) answer(text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next = text
}

func newChatModel(t *testing.T) *chatModel {
	t.Helper()
	m := &chatModel{}
	m.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"refresh-model"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.asked = append(m.asked, string(raw))
		n, text := len(m.asked), m.next
		m.mu.Unlock()
		if text != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "refresh-model", "choices": []any{map[string]any{"message": map[string]any{"content": text}}}})
			return
		}
		_, _ = fmt.Fprintf(w, `{"model":"refresh-model","choices":[{"message":{"content":"Answer %d"}}],"usage":{"prompt_tokens":21,"completion_tokens":%d}}`, n, n)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *chatModel) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.asked[len(m.asked)-1]
}

func chatMessages(view map[string]any) []map[string]any {
	var out []map[string]any
	for _, m := range view["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

func TestPGPasuChatEditAndAnotherAnswer(t *testing.T) {
	model := newChatModel(t)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(model.Server))
	conn := pasuChatRefreshModels(t, d, model.Server)
	const base = "/api/v1/pasu/chat/conversations"
	thread := base + "/" + str(t, d.staff.must(http.StatusCreated, "POST", base, map[string]any{}).json, "id")
	pick := map[string]any{"connection_id": conn.ID, "connection_revision": 1, "model": "refresh-model"}
	say := func(text, replaces string) map[string]any {
		t.Helper()
		body := map[string]any{"text": text}
		for k, v := range pick {
			body[k] = v
		}
		if replaces != "" {
			body["replaces"] = replaces
		}
		return d.staff.must(http.StatusCreated, "POST", thread+"/messages", body).json
	}

	first := say("What is a PLUM codicil?", "")["user"].(map[string]any)
	view := pasuChatWaitBody(t, d.staff, thread, "Answer 1")
	if m := chatMessages(view)[1]; m["input_tokens"] != 21.0 || m["output_tokens"] != 1.0 {
		t.Fatalf("the reply doesn't say what it took: %v", m)
	}
	say("And a second question", "")
	view = pasuChatWaitBody(t, d.staff, thread, "Answer 2")

	// An edit starts over from the message: nothing said since goes to the model again.
	say("What is a CHERRY codicil?", str(t, first, "id"))
	view = pasuChatWaitBody(t, d.staff, thread, "Answer 3")
	if asked := model.last(); strings.Contains(asked, "PLUM") || strings.Contains(asked, "second question") || strings.Contains(asked, "Answer 1") || !strings.Contains(asked, "CHERRY") {
		t.Fatalf("the edit was asked with %s", asked)
	}
	all := chatMessages(view)
	for i, want := range []any{true, true, true, true, nil, nil} {
		if all[i]["replaced"] != want {
			t.Fatalf("message %d replaced: %v, want %v", i+1, all[i]["replaced"], want)
		}
	}
	d.staff.must(http.StatusConflict, "POST", thread+"/messages", map[string]any{
		"text": "Again", "replaces": first["id"], "connection_id": conn.ID, "connection_revision": 1, "model": "refresh-model",
	})
	d.staff.must(http.StatusNotFound, "POST", thread+"/messages", map[string]any{
		"text": "Again", "replaces": all[5]["id"], "connection_id": conn.ID, "connection_revision": 1, "model": "refresh-model",
	})

	// Another answer to the same question, with a model picked for it.
	retry := "/api/v1/pasu/chat/messages/" + str(t, all[5], "id") + "/retry"
	if code := d.staff.do("POST", retry, map[string]any{"connection_id": conn.ID, "connection_revision": 1, "model": "nobody-approved"}).code; code != http.StatusConflict {
		t.Fatalf("a model nobody approved answered %d", code)
	}
	again := d.staff.must(http.StatusCreated, "POST", retry, pick).json
	view = pasuChatWaitBody(t, d.staff, thread, "Answer 4")
	if asked := model.last(); strings.Contains(asked, "Answer 3") || !strings.Contains(asked, "CHERRY") {
		t.Fatalf("the second answer was asked with %s", asked)
	}
	all = chatMessages(view)
	if all[4]["replaced"] != nil || all[5]["replaced"] != true || all[6]["id"] != again["id"] || all[6]["replaced"] != nil {
		t.Fatalf("the wrong messages were replaced: %v", all)
	}
	d.staff.must(http.StatusConflict, "POST", retry, nil)

	// What was replaced stays on record, and in what gets filed.
	d.staff.must(http.StatusOK, "POST", thread+"/filing", map[string]any{"destination": "office"})
	if !containsID(pasuChatListIDs(t, d.staff, base+"?q=plum"), strings.TrimPrefix(thread, base+"/")) {
		t.Fatal("a search no longer finds what an edit replaced")
	}
}

// pasuChatFileModels sets up two connections. Only the one it answers with may read client files.
func pasuChatFileModels(t *testing.T, d *docs, server *httptest.Server) pasuConnectionView {
	t.Helper()
	var conns []pasuConnectionView
	var approvals []inference.Approval
	for _, id := range []string{"files-no", "files-yes"} {
		conns = append(conns, pasuConnectionView{ID: id, Revision: 1, Provider: inference.Local, EndpointID: id, BaseURL: server.URL + "/v1", AccountID: id, Mode: "local", Enabled: true})
		for _, operation := range []inference.Operation{inference.Chat, inference.BotStage} {
			route := inference.Key{ConnectionID: id, ConnectionRevision: 1, Model: "refresh-model", Operation: operation}
			approvals = append(approvals, inference.Approval{Revision: 1, Approved: true, AllowGeneral: true, AllowProtected: id == "files-yes", Route: route,
				Evidence: &inference.Evidence{Route: route, EndpointID: id, AccountID: id, Revision: 1, ReferenceID: "private", EffectiveAt: time.Now().Add(-time.Hour), ExpiresAt: time.Now().Add(24 * time.Hour),
					Conditions: inference.Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"}}})
		}
	}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2, "connections": conns, "approvals": approvals})
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil)
	return conns[1]
}

// TestPGPasuChatFilesNeedAClearedModel holds the rule that every file counts as a client's:
// from the moment one is attached, no connection that may not read those is asked anything.
func TestPGPasuChatFilesNeedAClearedModel(t *testing.T) {
	for _, file := range []struct{ name, mediaType, data string }{
		{"lease.txt", "text/plain", "The rent is 912 QUINCE dollars."},
		{"scan.png", "image/png", "\x89PNG synthetic"},
	} {
		t.Run(file.name, func(t *testing.T) {
			model := newChatModel(t)
			d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(model.Server))
			pasuChatFileModels(t, d, model.Server)
			const base, models = "/api/v1/pasu/chat/conversations", "/api/v1/pasu/chat/models"
			id := str(t, d.staff.must(http.StatusCreated, "POST", base, map[string]any{}).json, "id")
			thread := base + "/" + id
			offers := func(query string) string {
				t.Helper()
				got := d.staff.must(http.StatusOK, "GET", models+query, nil).json
				var out []string
				for _, m := range got["models"].([]any) {
					out = append(out, m.(map[string]any)["connection_id"].(string))
				}
				for _, m := range got["missing"].([]any) {
					out = append(out, "not:"+m.(map[string]any)["reason"].(string))
				}
				slices.Sort(out)
				return strings.Join(out, " ")
			}
			say := func(conn, text string, refs ...any) resp {
				body := map[string]any{"text": text, "connection_id": conn, "connection_revision": 1, "model": "refresh-model"}
				if len(refs) > 0 {
					body["attachments"] = refs
				}
				return d.staff.do("POST", thread+"/messages", body)
			}
			if got := offers("?conversation_id=" + id); got != "files-no files-yes" {
				t.Fatalf("before a file the picker offers %q", got)
			}
			if got := say("files-no", "Hello"); got.code != http.StatusCreated {
				t.Fatalf("a message without a file: %d %s", got.code, got.body)
			}
			pasuChatWaitBody(t, d.staff, thread, "Answer 1")
			if got := offers("?files=true&conversation_id=" + id); got != "files-yes not:no_client_files" {
				t.Fatalf("with a file attached the picker offers %q", got)
			}

			up := str(t, d.staff.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{"file_name": file.name, "size_bytes": len(file.data), "media_type": file.mediaType}).json, "id")
			d.staff.raw("PUT", "/api/v1/file-uploads/"+up, []byte(file.data), "Content-Type", "application/octet-stream", "Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(file.data)-1, len(file.data)))
			d.staff.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+up+"/complete", map[string]any{})
			kept := d.staff.must(http.StatusCreated, "POST", thread+"/files", map[string]any{"upload_id": up}).json
			ref := map[string]any{"file_id": kept["file_id"], "version_id": kept["version_id"]}
			me, err := d.app.pasuFileIsProtected(context.Background(), domain.Principal{UserID: domain.ID(d.staffID), Roles: []domain.Role{domain.RoleStaff}}, domain.ID(str(t, kept, "file_id")))
			if err != nil || !me {
				t.Fatalf("an upload doesn't count as a client's file: %v %v", me, err)
			}
			refused := func(got resp, what string) {
				t.Helper()
				if got.code != http.StatusConflict || !strings.Contains(got.body, "client files") {
					t.Fatalf("%s: %d %s", what, got.code, got.body)
				}
			}
			refused(say("files-no", "Read it", ref), "the file went to a connection that may not read it")
			if got := say("files-yes", "Read it", ref); got.code != http.StatusCreated {
				t.Fatalf("the cleared connection: %d %s", got.code, got.body)
			}
			view := pasuChatWaitBody(t, d.staff, thread, "Answer 2")

			// What is said after a file is about it: a switch of model is held to the same rule.
			refused(say("files-no", "And now you"), "a later message")
			all := chatMessages(view)
			reply := "/api/v1/pasu/chat/messages/" + str(t, all[3], "id") + "/retry"
			refused(d.staff.do("POST", reply, map[string]any{"connection_id": "files-no", "connection_revision": 1, "model": "refresh-model"}), "another answer")
			edit := map[string]any{"text": "No file now", "replaces": all[2]["id"], "connection_id": "files-no", "connection_revision": 1, "model": "refresh-model"}
			refused(d.staff.do("POST", thread+"/messages", edit), "an edit that drops the file")
			if got := offers("?conversation_id=" + id); got != "files-yes not:no_client_files" {
				t.Fatalf("after the file the picker offers %q", got)
			}
			d.staff.must(http.StatusCreated, "POST", reply, nil)
			pasuChatWaitBody(t, d.staff, thread, "Answer 3")
			d.staff.must(http.StatusOK, "POST", "/api/v1/files/"+str(t, kept, "file_id")+"/trash", nil)
			refused(say("files-no", "The file is gone"), "a message after the file was deleted")
		})
	}
}

func TestPGPasuChatFiles(t *testing.T) {
	model := newChatModel(t)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(model.Server))
	conn := pasuChatFileModels(t, d, model.Server)
	peer, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic files peer", "chat-files@firm.example", domain.RoleStaff)
	const base = "/api/v1/pasu/chat/conversations"
	id := str(t, d.staff.must(http.StatusCreated, "POST", base, map[string]any{}).json, "id")
	thread := base + "/" + id
	add := func(name, mediaType string, data []byte) resp {
		t.Helper()
		up := str(t, d.staff.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{"file_name": name, "size_bytes": len(data), "media_type": mediaType}).json, "id")
		d.staff.raw("PUT", "/api/v1/file-uploads/"+up, data, "Content-Type", "application/octet-stream", "Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data)))
		d.staff.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+up+"/complete", map[string]any{})
		if other := peer.do("POST", thread+"/files", map[string]any{"upload_id": up}); other.code != http.StatusNotFound {
			t.Fatalf("a colleague added a file to a private chat: %d", other.code)
		}
		return d.staff.do("POST", thread+"/files", map[string]any{"upload_id": up})
	}
	lease := add("lease.txt", "text/plain", []byte("The rent is 912 QUINCE dollars."))
	if lease.code != http.StatusCreated || lease.json["name"] != "lease.txt" {
		t.Fatalf("adding the lease: %d %s", lease.code, lease.body)
	}
	if song := add("song.mp3", "audio/mpeg", []byte("ID3 synthetic")); song.code < 400 {
		t.Fatalf("a song was taken: %s", song.body)
	}

	// The file is the chat's: a colleague finds it nowhere until the chat is shared.
	file := "/api/v1/files/" + str(t, lease.json, "file_id")
	d.staff.must(http.StatusOK, "GET", file, nil)
	peer.must(http.StatusNotFound, "GET", file, nil)
	d.admin.must(http.StatusNotFound, "GET", file, nil)
	if seen := peer.must(http.StatusOK, "GET", "/api/v1/files?library=true", nil); strings.Contains(seen.body, "lease.txt") {
		t.Fatal("a colleague's file list names it")
	}

	ref := map[string]any{"file_id": lease.json["file_id"], "version_id": lease.json["version_id"]}
	send := func(text string, refs ...any) resp {
		body := map[string]any{"text": text, "connection_id": conn.ID, "connection_revision": 1, "model": "refresh-model"}
		if len(refs) > 0 {
			body["attachments"] = refs
		}
		return d.staff.do("POST", thread+"/messages", body)
	}
	if got := send("What is the rent?", ref); got.code != http.StatusCreated {
		t.Fatalf("sending: %d %s", got.code, got.body)
	}
	view := pasuChatWaitBody(t, d.staff, thread, "Answer 1")
	if asked := model.last(); !strings.Contains(asked, "912 QUINCE") || !strings.Contains(asked, "lease.txt") {
		t.Fatalf("the model wasn't given the file: %s", asked)
	}
	if got := chatMessages(view)[0]["attachments"].([]any)[0].(map[string]any); got["name"] != "lease.txt" {
		t.Fatalf("the page isn't told the file's name: %v", got)
	}
	// The next question is about the same file, without attaching it again.
	send("And the deposit?")
	pasuChatWaitBody(t, d.staff, thread, "Answer 2")
	if asked := model.last(); strings.Count(asked, "912 QUINCE") != 1 {
		t.Fatalf("the next question went without the file, or with two: %s", asked)
	}
	// In the trash, it goes to no model.
	d.staff.must(http.StatusOK, "POST", file+"/trash", nil)
	send("Is there a pet clause?")
	pasuChatWaitBody(t, d.staff, thread, "Answer 3")
	if strings.Contains(model.last(), "QUINCE") {
		t.Fatal("a deleted file went to the model")
	}
	if got := send("Read it again", ref); got.code != http.StatusNotFound {
		t.Fatalf("a deleted file was attached: %d", got.code)
	}
}

func TestPGPasuChatPlacesAndPrompts(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic places peer", "chat-places@firm.example", domain.RoleStaff)
	const base = "/api/v1/pasu/chat/conversations"
	var chats []string
	for range 4 {
		chats = append(chats, str(t, d.staff.must(http.StatusCreated, "POST", base, map[string]any{}).json, "id"))
	}
	put := func(id string, fields map[string]any) map[string]any {
		t.Helper()
		was := d.staff.must(http.StatusOK, "GET", base+"/"+id, nil).json
		fields["version"] = was["version"]
		now := d.staff.must(http.StatusOK, "PATCH", base+"/"+id, fields).json
		if fields["visibility"] == nil && now["updated_at"] != was["updated_at"] {
			t.Fatal("tidying up moved the chat in the list")
		}
		return now
	}
	put(chats[0], map[string]any{"pinned": true})
	if got := put(chats[1], map[string]any{"folder": "  Estate   plans "}); got["folder"] != "Estate plans" {
		t.Fatalf("the folder is %v", got["folder"])
	}
	put(chats[2], map[string]any{"folder": "Estate plans", "pinned": true})
	for query, want := range map[string][]string{
		"?place=pinned": {chats[0], chats[2]}, "?place=loose": {chats[3]}, "": chats,
		"?folder=" + url.QueryEscape("Estate plans"): {chats[1], chats[2]}, "?folder=none": nil,
	} {
		got := pasuChatListIDs(t, d.staff, base+query)
		if len(got) != len(want) {
			t.Errorf("%q lists %d chats, want %d", query, len(got), len(want))
		}
		for _, id := range want {
			if !containsID(got, id) {
				t.Errorf("%q leaves out a chat", query)
			}
		}
	}
	d.staff.must(http.StatusBadRequest, "GET", base+"?place=somewhere", nil)
	if got := d.staff.must(http.StatusOK, "GET", base, nil).json["folders"].([]any); len(got) != 1 || got[0] != "Estate plans" {
		t.Fatalf("the folders are %v", got)
	}
	// Where its owner keeps a chat is nobody else's business.
	put(chats[2], map[string]any{"visibility": "shared"})
	d.staff.must(http.StatusCreated, "POST", base+"/"+chats[2]+"/shares", map[string]any{"user_id": string(peerID)})
	theirs := peer.must(http.StatusOK, "GET", base+"?place=loose", nil)
	if !strings.Contains(theirs.body, chats[2]) || strings.Contains(theirs.body, "Estate plans") {
		t.Fatalf("a colleague's list: %s", theirs.body)
	}
	if one := peer.must(http.StatusOK, "GET", base+"/"+chats[2], nil).json; one["folder"] != nil || one["pinned"] != nil {
		t.Fatalf("a colleague sees %v", one)
	}

	const prompts = "/api/v1/pasu/chat/prompts"
	letter := map[string]any{"title": " Client  letter ", "text": "Write a letter to the client about "}
	d.staff.must(http.StatusOK, "PUT", prompts, map[string]any{"prompts": []any{letter}})
	d.staff.must(http.StatusForbidden, "PUT", prompts+"/firm", map[string]any{"prompts": []any{letter}})
	d.admin.must(http.StatusOK, "PUT", prompts+"/firm", map[string]any{"prompts": []any{map[string]any{"title": "Summary", "text": "Sum this up"}}})
	for _, bad := range []any{map[string]any{"title": "", "text": "x"}, map[string]any{"title": "x", "text": " "}} {
		if code := d.staff.do("PUT", prompts, map[string]any{"prompts": []any{bad}}).code; code < 400 || code >= 500 {
			t.Errorf("%v answered %d", bad, code)
		}
	}
	got := d.staff.must(http.StatusOK, "GET", prompts, nil)
	raw, _ := json.Marshal(got.json["prompts"])
	if string(raw) != `[{"text":"Write a letter to the client about","title":"Client letter"}]` || !strings.Contains(got.body, "Sum this up") || got.json["can_edit_firm"] != false {
		t.Fatalf("the prompts are %s", got.body)
	}
	if theirs := peer.must(http.StatusOK, "GET", prompts, nil); strings.Contains(theirs.body, "Client letter") || !strings.Contains(theirs.body, "Summary") {
		t.Fatalf("a colleague's prompts are %s", theirs.body)
	}
}
