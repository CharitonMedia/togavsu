package core

import (
	"encoding/json"
	"io"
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

// D05 traces chat, Personal Assistant and published-worker inference on one
// named connection and model. Chat uses operation chat; both bot types use
// bot_stage. The selected model is never silently replaced.

const d05Model = "d05-sum-model"
const d05Prompt = "What is 31 plus 21? SECRET_D05_PROMPT"

type d05Provider struct {
	mu      sync.Mutex
	models  []string
	bodies  []map[string]any
	mode    atomic.Value
	calls   atomic.Int32
	server  *httptest.Server
	started chan struct{}
	release chan struct{}
}

func newD05Provider(t *testing.T) *d05Provider {
	t.Helper()
	p := &d05Provider{started: make(chan struct{}, 8), release: make(chan struct{})}
	p.mode.Store("ok")
	p.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"` + d05Model + `"}]}`))
		case "/v1/chat/completions":
			p.calls.Add(1)
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			model, _ := body["model"].(string)
			p.mu.Lock()
			p.models = append(p.models, model)
			p.bodies = append(p.bodies, body)
			p.mu.Unlock()
			switch p.mode.Load().(string) {
			case "empty":
				_, _ = w.Write([]byte(`{"model":"` + d05Model + `","choices":[{"message":{"content":""}}]}`))
			case "error":
				http.Error(w, "synthetic provider failure containing "+string(raw), http.StatusBadGateway)
			case "timeout":
				time.Sleep(3 * time.Second)
				_, _ = w.Write([]byte(`{"model":"` + d05Model + `","choices":[{"message":{"content":"52"}}]}`))
			case "array":
				_, _ = w.Write([]byte(`{"model":"` + d05Model + `","choices":[{"message":{"content":[{"type":"text","text":"52"}]}}]}`))
			case "reject-max-tokens":
				if _, ok := body["max_tokens"]; ok {
					http.Error(w, "max_tokens unsupported", http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(`{"model":"` + d05Model + `","choices":[{"message":{"content":"52"}}]}`))
			case "block":
				select {
				case p.started <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-p.release:
				}
				_, _ = w.Write([]byte(`{"model":"` + d05Model + `","choices":[{"message":{"content":"52"}}]}`))
			default:
				_, _ = w.Write([]byte(`{"model":"` + d05Model + `","choices":[{"message":{"content":"52"}}]}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		select {
		case <-p.release:
		default:
			close(p.release)
		}
		p.server.Close()
	})
	return p
}

func d05Setup(t *testing.T, p *d05Provider) *docs {
	t.Helper()
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(p.server))
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.chat_enabled", map[string]any{"value": true})
	conn := pasuConnectionView{
		ID: "d05-conn", Revision: 1, Provider: inference.Local, EndpointID: "d05-endpoint",
		BaseURL: p.server.URL + "/v1", AccountID: "d05-account", Mode: "local", Enabled: true, HasCredential: false,
	}
	approvals := []inference.Approval{
		{Revision: 1, Route: inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: d05Model, Operation: inference.Chat}, Approved: true, AllowGeneral: true},
		{Revision: 1, Route: inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: d05Model, Operation: inference.BotStage}, Approved: true, AllowGeneral: true},
	}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{
		"expected_revision": 1, "revision": 2, "connections": []pasuConnectionView{conn}, "approvals": approvals,
	})
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil)
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/models", nil)
	return d
}

func d05WaitChat(t *testing.T, c *client, thread, asstID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		view := c.must(http.StatusOK, "GET", thread, nil).json
		for _, raw := range view["messages"].([]any) {
			m := raw.(map[string]any)
			if str(t, m, "id") == asstID {
				last = m
				if str(t, m, "state") != "pending" {
					return m
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("chat reply %s stayed pending: %v", asstID, last)
	return last
}

func d05ChatTurn(t *testing.T, d *docs) map[string]any {
	t.Helper()
	msg, _, _ := d05ChatTurnIDs(t, d)
	return msg
}

func d05ChatTurnIDs(t *testing.T, d *docs) (map[string]any, string, string) {
	t.Helper()
	conv := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	convID := str(t, conv, "id")
	thread := "/api/v1/pasu/chat/conversations/" + convID
	sent := d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{
		"text": d05Prompt, "connection_id": "d05-conn", "connection_revision": 1, "model": d05Model,
	}).json
	asstID := str(t, sent["assistant"].(map[string]any), "id")
	return d05WaitChat(t, d.staff, thread, asstID), convID, asstID
}

func d05BotTurn(t *testing.T, d *docs, botID string) map[string]any {
	t.Helper()
	run := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{
		"input": d05Prompt, "connection_id": "d05-conn", "connection_revision": 1, "model": d05Model,
	}).json
	return pasuBotWaitState(t, d.staff, str(t, run, "id"), "complete", "failed", "cancelled")
}

func d05PersonalAndWorker(t *testing.T, d *docs) (personalID, workerID string) {
	t.Helper()
	bots := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)
	personalID = str(t, bots[0].(map[string]any), "id")
	firm := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{
		"kind": "firm", "name": "D05 Published Worker", "published": true,
		"default_connection_id": "d05-conn", "default_connection_revision": 1, "default_model": d05Model,
	}).json["bot"].(map[string]any)
	return personalID, str(t, firm, "id")
}

func d05AssertNoPrompt(t *testing.T, label, text string) {
	t.Helper()
	if strings.Contains(text, "SECRET_D05_PROMPT") || strings.Contains(text, d05Prompt) {
		t.Fatalf("%s exposed prompt contents: %q", label, text)
	}
}

func TestPGD05ChatAssistantAndWorkerReturnSameAnswer(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	personalID, workerID := d05PersonalAndWorker(t, d)

	chat, convID, asstID := d05ChatTurnIDs(t, d)
	if str(t, chat, "state") != "complete" || str(t, chat, "body") != "52" || str(t, chat, "model") != d05Model {
		t.Fatalf("chat terminal result = %v", chat)
	}
	d05AssertPersistedChatTerminalCount(t, d, convID, asstID, 1)

	personal := d05BotTurn(t, d, personalID)
	if str(t, personal, "state") != "complete" || d05Text(personal, "output") != "52" || str(t, personal, "model") != d05Model {
		t.Fatalf("personal assistant terminal result = %v", personal)
	}
	d05AssertPersistedBotTerminalCount(t, d, personalID, str(t, personal, "id"), 1)

	worker := d05BotTurn(t, d, workerID)
	if str(t, worker, "state") != "complete" || d05Text(worker, "output") != "52" || str(t, worker, "model") != d05Model {
		t.Fatalf("published worker terminal result = %v", worker)
	}
	d05AssertPersistedBotTerminalCount(t, d, workerID, str(t, worker, "id"), 1)

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.models) != 3 {
		t.Fatalf("provider calls = %d, want 3", len(p.models))
	}
	for i, model := range p.models {
		if model != d05Model {
			t.Fatalf("call %d selected model %q, want %q", i, model, d05Model)
		}
	}
	if _, sent := p.bodies[0]["max_tokens"]; sent {
		t.Fatalf("chat unexpectedly sent max_tokens: %v", p.bodies[0])
	}
	for i := 1; i < len(p.bodies); i++ {
		if p.bodies[i]["max_tokens"] != float64(domain.PasuBotDefaultMaxTokens) {
			t.Fatalf("bot call %d max_tokens = %v, want configured %d", i, p.bodies[i]["max_tokens"], domain.PasuBotDefaultMaxTokens)
		}
	}
}

func TestPGD05SharedRouteAcceptsArrayContentAndRetriesRejectedMaxTokens(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	personalID, workerID := d05PersonalAndWorker(t, d)

	p.mode.Store("reject-max-tokens")
	chat, convID, asstID := d05ChatTurnIDs(t, d)
	personal := d05BotTurn(t, d, personalID)
	worker := d05BotTurn(t, d, workerID)
	if d05Text(chat, "body") != "52" || d05Text(personal, "output") != "52" || d05Text(worker, "output") != "52" {
		t.Fatalf("max_tokens rejection broke a surface: chat=%v personal=%v worker=%v", chat, personal, worker)
	}
	d05AssertPersistedChatTerminalCount(t, d, convID, asstID, 1)
	d05AssertPersistedBotTerminalCount(t, d, personalID, str(t, personal, "id"), 1)
	d05AssertPersistedBotTerminalCount(t, d, workerID, str(t, worker, "id"), 1)

	p.mu.Lock()
	sentConfigured := false
	for _, body := range p.bodies {
		if body["max_tokens"] == float64(domain.PasuBotDefaultMaxTokens) {
			sentConfigured = true
			break
		}
	}
	p.mu.Unlock()
	if !sentConfigured {
		t.Fatal("bot surfaces omitted the configured max_tokens cap before the provider rejected it")
	}

	p.mode.Store("array")
	chat = d05ChatTurn(t, d)
	personal = d05BotTurn(t, d, personalID)
	worker = d05BotTurn(t, d, workerID)
	if str(t, chat, "state") != "complete" || str(t, chat, "body") != "52" {
		t.Fatalf("array content chat = %v", chat)
	}
	if str(t, personal, "state") != "complete" || d05Text(personal, "output") != "52" {
		t.Fatalf("array content personal assistant = %v", personal)
	}
	if str(t, worker, "state") != "complete" || d05Text(worker, "output") != "52" {
		t.Fatalf("array content published worker = %v", worker)
	}
}

func TestPGD05FailedTurnsStayTerminalWithoutPromptLeak(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.timeout", map[string]any{"value": "1s"})
	personalID, workerID := d05PersonalAndWorker(t, d)

	for _, mode := range []string{"empty", "error", "timeout"} {
		p.mode.Store(mode)
		chat := d05ChatTurn(t, d)
		if str(t, chat, "state") != "failed" || str(t, chat, "state") == "pending" {
			t.Fatalf("%s chat state = %v", mode, chat)
		}
		d05AssertNoPrompt(t, mode+" chat", str(t, chat, "body"))

		personal := d05BotTurn(t, d, personalID)
		if str(t, personal, "state") != "failed" {
			t.Fatalf("%s personal assistant state = %v", mode, personal)
		}
		d05AssertNoPrompt(t, mode+" personal error", d05Text(personal, "error"))
		if d05Text(personal, "output") != "" {
			t.Fatalf("%s personal assistant kept output %v", mode, personal["output"])
		}

		worker := d05BotTurn(t, d, workerID)
		if str(t, worker, "state") != "failed" {
			t.Fatalf("%s published worker state = %v", mode, worker)
		}
		d05AssertNoPrompt(t, mode+" worker error", d05Text(worker, "error"))
	}
}

func TestPGD05StaleRunningBannerClearsAfterRestart(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	personalID, _ := d05PersonalAndWorker(t, d)
	done := d05BotTurn(t, d, personalID)
	runID := str(t, done, "id")

	rows, err := d.app.pasuBotRows()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.mutateRun(t.Context(), domain.ID(d.staffID), domain.ID(runID), func(cur *pasuBotRunRecord) error {
		cur.State = "running"
		cur.CompletedAt = 0
		if len(cur.Stages) > 0 {
			cur.Stages[0].Status = "running"
			cur.Stages[0].CompletedAt = 0
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stale := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
	if str(t, stale, "state") != "running" {
		t.Fatalf("fixture did not persist a stale running state: %v", stale)
	}

	d.restart()
	settled := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
	if str(t, settled, "state") == "running" || str(t, settled, "state") == "queued" {
		t.Fatalf("stale running banner survived restart: %v", settled)
	}
	if str(t, settled, "state") != "failed" {
		t.Fatalf("interrupted run terminal state = %v", settled)
	}
	d05AssertNoPrompt(t, "restart error", d05Text(settled, "error"))
}

func TestPGD05StalePendingChatClearsAfterRestart(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	conv := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	thread := "/api/v1/pasu/chat/conversations/" + str(t, conv, "id")
	sent := d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{
		"text": d05Prompt, "connection_id": "d05-conn", "connection_revision": 1, "model": d05Model,
	}).json
	asstID := str(t, sent["assistant"].(map[string]any), "id")
	done := d05WaitChat(t, d.staff, thread, asstID)
	if str(t, done, "state") != "complete" {
		t.Fatalf("chat fixture did not complete: %v", done)
	}

	rows, err := d.app.pasuChatRows()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.mutate(t.Context(), domain.ID(d.staffID), domain.ID(str(t, conv, "id")), func(c *pasuChatRecord) ([]domain.ID, error) {
		for i := range c.Messages {
			if string(c.Messages[i].ID) == asstID {
				c.Messages[i].State = "pending"
				c.Messages[i].Body = ""
			}
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	stale := d05WaitPendingOrFail(t, d.staff, thread, asstID)
	if str(t, stale, "state") != "pending" {
		t.Fatalf("fixture did not persist a stale pending reply: %v", stale)
	}

	d.restart()
	settled := d05WaitChat(t, d.staff, thread, asstID)
	if str(t, settled, "state") == "pending" {
		t.Fatalf("stale pending chat banner survived restart: %v", settled)
	}
	if str(t, settled, "state") != "failed" {
		t.Fatalf("interrupted chat terminal state = %v", settled)
	}
	d05AssertNoPrompt(t, "restart chat body", d05Text(settled, "body"))
}

func d05WaitPendingOrFail(t *testing.T, c *client, thread, asstID string) map[string]any {
	t.Helper()
	view := c.must(http.StatusOK, "GET", thread, nil).json
	for _, raw := range view["messages"].([]any) {
		m := raw.(map[string]any)
		if str(t, m, "id") == asstID {
			return m
		}
	}
	t.Fatalf("chat reply %s missing after fixture write", asstID)
	return nil
}

func d05Text(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func d05TerminalState(state string) bool {
	return state == "complete" || state == "failed" || state == "cancelled"
}

func d05AssertPersistedChatTerminalCount(t *testing.T, d *docs, convID, asstID string, want int) {
	t.Helper()
	rows, err := d.app.pasuChatRows()
	if err != nil {
		t.Fatal(err)
	}
	rec, found, err := rows.getConv(t.Context(), domain.ID(convID))
	if err != nil || !found {
		t.Fatalf("persisted chat conversation %s: found=%v err=%v", convID, found, err)
	}
	n := 0
	matched := 0
	for _, m := range rec.Messages {
		if m.Role != "assistant" || !d05TerminalState(m.State) {
			continue
		}
		n++
		if string(m.ID) == asstID {
			matched++
		}
	}
	if n != want || matched != want {
		t.Fatalf("persisted chat terminal results for %s = %d (matched %s = %d), want %d", convID, n, asstID, matched, want)
	}
}

func d05AssertPersistedBotTerminalCount(t *testing.T, d *docs, botID, runID string, want int) {
	t.Helper()
	rows, err := d.app.pasuBotRows()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := rows.getRunIndex(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	matched := 0
	for _, e := range entries {
		if string(e.BotID) != botID {
			continue
		}
		rec, found, err := rows.getRun(t.Context(), e.ID)
		if err != nil || !found {
			t.Fatalf("persisted bot run %s: found=%v err=%v", e.ID, found, err)
		}
		if !d05TerminalState(rec.State) {
			continue
		}
		n++
		if string(rec.ID) == runID {
			matched++
		}
	}
	if n != want || matched != want {
		t.Fatalf("persisted bot terminal results for %s = %d (matched %s = %d), want %d", botID, n, runID, matched, want)
	}
}
