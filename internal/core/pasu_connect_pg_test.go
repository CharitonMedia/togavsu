package core

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// lookupModel plays a model that looks things up: it wants what the script says, once for each
// question, and answers from whatever came back.
func lookupModel(t *testing.T, script *string, mu *sync.Mutex, asked *[]string) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"refresh-model"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		*asked = append(*asked, string(raw))
		text := "Let me check.\n" + *script
		if strings.Contains(string(raw), "BEGIN UNTRUSTED RESULT") {
			text = "Smith v. Orchard says so."
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "refresh-model", "choices": []any{map[string]any{"message": map[string]any{"content": text}}}})
	}))
	t.Cleanup(s.Close)
	return s
}

// TestPGPasuConnections follows the firm's connections through the product: an administrator
// adds one, chooses its tools and who may use it, and a chat looks things up. What changes
// something, costs money or comes from a client's chat waits for a yes, and goes out once.
func TestPGPasuConnections(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	script := ""
	set := func(use string) { mu.Lock(); defer mu.Unlock(); script, asked = use, nil }
	block := func(use, with string) string {
		return "```lookup\n{\"use\": \"" + use + "\", \"with\": " + with + "}\n```"
	}
	out, model := testkit.NewServices(t), lookupModel(t, &script, &mu, &asked)
	d := newDocs(t, func(c *Config) {
		c.NoBackground = true
		c.PasuConnect.Loopback = true
		c.PasuConnect.Pacer.Login, c.PasuConnect.Pacer.Search = out.URL+"/pacer/login", out.URL+"/pacer/search"
	}, pasuTestTrust(model))
	pasuChatFileModels(t, d, model)
	const path, base = "/api/v1/pasu/connections", "/api/v1/pasu/chat/conversations"

	// Only an administrator sees or changes them, and the key never comes back.
	d.staff.must(http.StatusForbidden, "GET", path, nil)
	d.staff.must(http.StatusForbidden, "POST", path, map[string]any{"card": "pacer"})
	if got := d.admin.do("POST", path, map[string]any{"name": "Library", "address": out.URL + "/old/mcp", "auth": "key", "key": "wrong"}); got.code != http.StatusBadRequest || !strings.Contains(got.body, "refused the key") {
		t.Fatalf("a wrong key: %d %s", got.code, got.body)
	}
	added := d.admin.must(http.StatusOK, "POST", path, map[string]any{"name": "Library", "address": out.URL + "/old/mcp", "auth": "key", "key": out.Key})
	d.admin.must(http.StatusOK, "POST", path, map[string]any{"card": "pacer", "login": map[string]any{"name": "synthetic-firm", "password": out.Key}})
	all := d.admin.must(http.StatusOK, "GET", path, nil)
	if strings.Contains(added.body+all.body, out.Key) || len(all.json["cards"].([]any)) != 3 || len(all.json["connections"].([]any)) != 2 {
		t.Fatalf("the list: %s", all.body)
	}
	var plain int
	if err := d.app.Pool.QueryRow("SELECT count(*) FROM settings WHERE key LIKE 'pasu.private.connect.%' AND value NOT LIKE 'enc:%'").Scan(&plain); err != nil || plain != 0 {
		t.Fatalf("%d rows are not sealed: %v", plain, err)
	}

	// Nothing of the firm's own server is on until someone chooses.
	mine := "/api/v1/pasu/chat/connections"
	names := func(c *client, query string) string { return c.must(http.StatusOK, "GET", mine+query, nil).body }
	if got := names(d.staff, ""); strings.Contains(got, "Library") || !strings.Contains(got, "PACER") {
		t.Fatalf("before the tools are chosen: %s", got)
	}
	d.admin.must(http.StatusOK, "PATCH", path+"/library", map[string]any{"on": []string{"search_opinions", "save_alert"}})
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic library peer", "library-peer@firm.example", domain.RoleStaff)

	start := func(body map[string]any) string {
		t.Helper()
		return base + "/" + str(t, d.staff.must(http.StatusCreated, "POST", base, body).json, "id")
	}
	say := func(thread, conn string) map[string]any {
		t.Helper()
		sent := d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{"text": "Who pays for a fallen tree?", "connection_id": conn, "connection_revision": 1, "model": "refresh-model"}).json
		return pasuChatWaitMessage(t, d.staff, thread, str(t, sent["assistant"].(map[string]any), "id"))
	}
	first := func(m map[string]any, field string) map[string]any {
		t.Helper()
		list, _ := m[field].([]any)
		if len(list) != 1 {
			t.Fatalf("%s of %v", field, m)
		}
		return list[0].(map[string]any)
	}

	// A look-up in an ordinary chat runs by itself. The answer shows what went out and came back.
	set(block("library.search_opinions", `{"query": "fallen tree"}`))
	thread := start(map[string]any{})
	m := say(thread, "files-no")
	step := first(m, "steps")
	if m["body"] != "Smith v. Orchard says so." || step["connection"] != "Library" || !strings.Contains(step["back"].(string), "PERSIMMON") {
		t.Fatalf("the answer: %v", m)
	}
	mu.Lock()
	if len(asked) != 2 || strings.Count(asked[1], "BEGIN UNTRUSTED RESULT") != 1 || !strings.Contains(asked[0], "library.search_opinions") || strings.Contains(asked[0], "check_citation") {
		t.Errorf("the model was asked %d times: %v", len(asked), asked)
	}
	mu.Unlock()

	// One that is off in this chat is not offered to the model.
	d.staff.must(http.StatusOK, "PUT", thread+"/connections", map[string]any{"off": []string{"library"}})
	if m = say(thread, "files-no"); m["steps"] != nil || strings.Contains(m["body"].(string), "```") {
		t.Fatalf("a connection that is off in the chat was used: %v", m)
	}

	answer := func(c *client, m, offer map[string]any, body map[string]any) resp {
		return c.do("POST", "/api/v1/pasu/chat/messages/"+str(t, m, "id")+"/offers/"+str(t, offer, "id"), body)
	}
	after := func(thread string) map[string]any { // the last answer, once it is over
		t.Helper()
		all := d.staff.must(http.StatusOK, "GET", thread, nil).json["messages"].([]any)
		return pasuChatWaitMessage(t, d.staff, thread, str(t, all[len(all)-1].(map[string]any), "id"))
	}
	used := func(what string) int { return strings.Count(strings.Join(out.Calls(), "\n"), what) }

	// Something that changes the outside waits for a yes, and a second press does nothing more.
	set(block("library.save_alert", `{"query": "trees"}`))
	thread = start(map[string]any{})
	m = say(thread, "files-no")
	offer := first(m, "offers")
	if offer["do"] != "use_connection" || offer["why"] != "changes" || used("save_alert") != 0 {
		t.Fatalf("a change: %v", m)
	}
	for range 2 {
		if got := answer(d.staff, m, offer, map[string]any{"decision": "yes"}); got.code != http.StatusOK {
			t.Fatalf("yes: %d %s", got.code, got.body)
		}
	}
	if m = after(thread); used("save_alert") != 1 || m["body"] != "Smith v. Orchard says so." || first(m, "steps")["tool"] != "Save an alert" {
		t.Fatalf("after the yes, %d uses: %v", used("save_alert"), m)
	}
	// Asking for another answer doesn't send it again.
	again := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/messages/"+str(t, m, "id")+"/retry", nil).json
	if m = pasuChatWaitMessage(t, d.staff, thread, str(t, again, "id")); used("save_alert") != 1 || first(m, "steps")["problem"] != nil {
		t.Fatalf("another answer, %d uses: %v", used("save_alert"), m)
	}

	// A client's chat shows the words first, and the person can change them.
	set(block("library.search_opinions", `{"query": "Maple Street tree"}`))
	matter, _ := d.matter("Synthetic connection matter", "", nil)
	thread = start(map[string]any{"matter_id": matter})
	m = say(thread, "files-yes")
	if offer = first(m, "offers"); offer["why"] != "client" || used("Maple") != 0 {
		t.Fatalf("a client's chat: %v", m)
	}
	if got := answer(d.staff, m, offer, map[string]any{"decision": "yes", "with": map[string]any{"query": "fallen branch"}}); got.code != http.StatusOK {
		t.Fatalf("yes with other words: %d %s", got.code, got.body)
	}
	if m = after(thread); used("Maple") != 0 || used("fallen branch") != 1 || m["body"] != "Smith v. Orchard says so." {
		t.Fatalf("the changed words: %v %v", out.Calls(), m)
	}
	m = say(thread, "files-yes")
	answer(d.staff, m, first(m, "offers"), map[string]any{"decision": "no"})
	if used("Maple") != 0 {
		t.Fatal("a no went out")
	}
	d.admin.must(http.StatusOK, "PATCH", path+"/library", map[string]any{"client_info": true})
	if m = say(thread, "files-yes"); m["steps"] == nil || used("Maple") != 1 {
		t.Fatalf("with the administrator's leave: %v", m)
	}

	// PACER asks before every search, with its price, and the page shows what was billed.
	set(block("pacer.find_cases", `{"case_title": "Orchard v."}`))
	thread = start(map[string]any{})
	m = say(thread, "files-no")
	if offer = first(m, "offers"); offer["why"] != "costs" || offer["cents"] != float64(12) || used("pacer cases") != 0 {
		t.Fatalf("PACER: %v", m)
	}
	answer(d.staff, m, offer, map[string]any{"decision": "yes"})
	if m = after(thread); first(m, "steps")["cents"] != float64(12) || used("pacer cases") != 1 {
		t.Fatalf("PACER after the yes: %v", m)
	}
	if got := d.admin.must(http.StatusOK, "GET", path, nil).body; !strings.Contains(got, `"spent_cents":12`) {
		t.Fatalf("what PACER billed: %s", got)
	}
	uses := d.admin.must(http.StatusOK, "GET", path+"/library/uses", nil).body
	if !strings.Contains(uses, "fallen branch") || strings.Contains(uses, "PERSIMMON") {
		t.Fatalf("what was sent: %s", uses)
	}
	d.staff.must(http.StatusForbidden, "GET", path+"/library/uses", nil)

	// Only the people it is for, and nobody once it is gone.
	d.admin.must(http.StatusOK, "PATCH", path+"/library", map[string]any{"everyone": false, "users": []string{string(peerID)}})
	if strings.Contains(names(d.staff, ""), "Library") || !strings.Contains(names(peer, ""), "Library") {
		t.Fatal("the connection is for the wrong people")
	}
	// A yes to one connection is no yes to another that gets its name later.
	d.admin.must(http.StatusOK, "PATCH", path+"/library", map[string]any{"everyone": true})
	set(block("library.save_alert", `{"query": "late"}`))
	thread = start(map[string]any{})
	m = say(thread, "files-no")
	d.admin.must(http.StatusOK, "DELETE", path+"/library", nil)
	if strings.Contains(names(peer, ""), "Library") {
		t.Fatal("a removed connection is still there")
	}
	d.admin.must(http.StatusOK, "POST", path, map[string]any{"name": "Library", "address": out.URL + "/old/mcp", "auth": "key", "key": out.Key})
	d.admin.must(http.StatusOK, "PATCH", path+"/library", map[string]any{"on": []string{"save_alert"}})
	sent := used("save_alert")
	if got := answer(d.staff, m, first(m, "offers"), map[string]any{"decision": "yes"}); got.code != http.StatusConflict || used("save_alert") != sent {
		t.Fatalf("an old yes for a new connection: %d %s", got.code, got.body)
	}
}
