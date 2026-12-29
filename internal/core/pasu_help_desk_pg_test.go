package core

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// A question about Togavsu goes to the model with the guide's own words, in AI Chat and
// from a bot, and an answer never links to a page that isn't there.
func TestPGPasuAnswersFromTheGuide(t *testing.T) {
	const model = "desk-model"
	var mu sync.Mutex
	var asked []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = fmt.Fprintf(w, `{"data":[{"id":%q}]}`, model)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = append(asked, string(raw))
		mu.Unlock()
		const answer = `Click **Void invoice**. [Help](/help/topics/billing-invoice) [Void center](/billing/void-center)`
		if strings.Contains(string(raw), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", model, answer)
			return
		}
		_, _ = fmt.Fprintf(w, `{"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, model, answer)
	}))
	t.Cleanup(server.Close)
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(asked) == 0 {
			t.Fatal("the model was not asked")
		}
		return asked[len(asked)-1]
	}
	const cleaned = `Click **Void invoice**. [Help](/help/topics/billing-invoice) Void center`

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.chat_enabled", map[string]any{"value": true})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	route := func(op inference.Operation) inference.Approval {
		return inference.Approval{Revision: 1, Route: inference.Key{ConnectionID: "desk", ConnectionRevision: 1, Model: model, Operation: op}, Approved: true, AllowGeneral: true}
	}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2,
		"connections": []pasuConnectionView{{ID: "desk", Revision: 1, Provider: inference.Local, EndpointID: "desk", BaseURL: server.URL + "/v1", AccountID: "desk", Mode: "local", Enabled: true}},
		"approvals":   []inference.Approval{route(inference.Chat), route(inference.BotStage)}})

	conv := str(t, d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json, "id")
	say := func(text string) string {
		id := str(t, d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations/"+conv+"/messages",
			map[string]any{"text": text, "connection_id": "desk", "connection_revision": 1, "model": model}).json["assistant"].(map[string]any), "id")
		for e := range follow(t, d.staff, id) {
			if e.name == "done" {
				return str(t, e.data, "body")
			}
		}
		t.Fatal("the reply did not end")
		return ""
	}
	if got := say("How do I void an invoice?"); got != cleaned {
		t.Errorf("chat answer: %s", got)
	}
	for _, want := range []string{"TOGAVSU GUIDE", "You can't undo a void.", "The person's role: staff.", "Modules turned on here: none."} {
		if !strings.Contains(strings.ReplaceAll(last(), `\u0027`, "'"), want) {
			t.Errorf("the chat model wasn't told %q", want)
		}
	}
	say("Can I undo that?")
	if !strings.Contains(strings.ReplaceAll(last(), `\u0027`, "'"), "You can't undo a void.") {
		t.Error("a follow-up question lost its subject")
	}
	say("Write a two sentence thank-you note to the court reporter for her quick work on Monday.")
	if strings.Contains(last(), "TOGAVSU GUIDE") {
		t.Error("the guide went along with work that isn't about Togavsu")
	}

	bot := str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)[0].(map[string]any), "id")
	run := str(t, d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+bot+"/runs",
		map[string]any{"input": "How do I void an invoice?", "connection_id": "desk", "connection_revision": 1, "model": model}).json, "id")
	if got := pasuBotWaitState(t, d.staff, run, "complete", "failed"); got["output"] != cleaned {
		t.Errorf("bot answer: %v %v", got["output"], got["error"])
	}
	if !strings.Contains(last(), "TOGAVSU GUIDE") {
		t.Error("the bot's model didn't get the guide")
	}
}

// The guide says who can use each screen, and the help desk tells people so. Each topic's
// screens are opened as every role to see that the guide is right.
func TestPGGuideKnowsWhoCanOpenEachScreen(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	people := map[domain.Role]*client{domain.RoleAdmin: d.admin, domain.RoleAttorney: d.atty, domain.RoleStaff: d.staff, domain.RoleAccountant: d.acct}
	// These open for an accountant who types the address, but nothing on them can be saved
	// or shows a record, so the guide doesn't send accountants there.
	nothingToDo := []string{"timers", "practice-contact-new", "calendar", "calendar-available", "doc-tender"}
	seen := 0
	for _, topic := range d.app.UI.Help.Guide().Topics() {
		paths := slices.Clone(topic.Paths)
		if topic.Tab != "" {
			paths = []string{"/admin?tab=" + topic.Tab}
		}
		paths = slices.DeleteFunc(paths, func(path string) bool {
			return strings.Contains(path, "{") || !strings.HasPrefix(path, "/") || slices.Contains([]string{"/login", "/setup", "/logout"}, path)
		})
		if len(paths) == 0 {
			continue
		}
		seen++
		for role, who := range people {
			var codes []int
			for _, path := range paths {
				codes = append(codes, who.do("GET", path, nil).code)
			}
			opens, says := slices.Contains(codes, http.StatusOK), slices.Contains(topic.Roles, string(role))
			if opens && !says && role == domain.RoleAccountant && slices.Contains(nothingToDo, topic.ID) {
				continue
			}
			if opens != says {
				t.Errorf("topic %s: %v answer the %s role with %v, and the guide's roles are %v", topic.ID, paths, role, codes, topic.Roles)
			}
		}
	}
	if seen < 40 {
		t.Fatalf("only %d topics were opened", seen)
	}
}
