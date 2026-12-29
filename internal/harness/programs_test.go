package harness

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run the pinned programs themselves against stand-in model servers, with no
// account and no internet. Set TOGAVSU_HARNESS_PROGRAMS to a folder that holds claude,
// antigravity and opencode to run them.
func program(t *testing.T, name string) string {
	t.Helper()
	dir := os.Getenv("TOGAVSU_HARNESS_PROGRAMS")
	if dir == "" {
		t.Skip("TOGAVSU_HARNESS_PROGRAMS is not set")
	}
	return filepath.Join(dir, name)
}

func confined(t *testing.T) *Manager {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := manager(t)
	m.Confine = []string{self, "harness-exec"}
	return m
}

// upstream is a model server that keeps what it was asked.
type upstream struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
}

func (u *upstream) all() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return strings.Join(u.asked, "\n")
}

func serve(t *testing.T, answer func(path, body string) string) *upstream {
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		u.mu.Lock()
		u.asked = append(u.asked, string(raw))
		u.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, answer(r.URL.Path, string(raw)))
	}))
	t.Cleanup(u.Close)
	return u
}

func event(v any) string {
	raw, _ := json.Marshal(v)
	return "data: " + string(raw) + "\n\n"
}

var pixel, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")

func question(model string) Request {
	return Request{Model: model, System: "SYSTEM-MARK", Parts: []Part{{Text: "/goal QUESTION-MARK"}, {MediaType: "image/png", Name: "a.png", Data: pixel}}}
}

func noTrace(t *testing.T, m *Manager) {
	t.Helper()
	m.Close()
	_ = filepath.Walk(m.Dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "QUESTION-MARK") {
				t.Errorf("the question was left in %s", path)
			}
		}
		return nil
	})
}

type gemini map[string]any

func geminiAnswer(parts ...any) string {
	return event(gemini{"candidates": []any{gemini{"content": gemini{"role": "model", "parts": parts}, "finishReason": "STOP"}},
		"usageMetadata": gemini{"promptTokenCount": 7, "candidatesTokenCount": 3, "totalTokenCount": 10}})
}

func TestGeminiProgram(t *testing.T) {
	m := confined(t)
	m.Programs[programGemini] = program(t, "antigravity")
	u := serve(t, func(string, string) string { return geminiAnswer(gemini{"text": "GEMINI-ANSWER"}) })
	m.Env = []string{"GEMINI_API_KEY=" + strings.Repeat("x", 39), "GOOGLE_GEMINI_BASE_URL=" + u.URL, "NO_PROXY=127.0.0.1"}
	models, err := m.Models(t.Context(), GeminiEndpoint)
	if err != nil || len(models) == 0 || !strings.HasPrefix(models[0].Name, "Gemini") || len(models[0].Efforts) == 0 {
		t.Fatalf("%+v %v", models, err)
	}
	req := question(models[0].ID)
	req.Effort = models[0].Efforts[len(models[0].Efforts)-1]
	got, err := m.Call(t.Context(), GeminiEndpoint, req)
	if err != nil || got.Text != "GEMINI-ANSWER" || got.InputTokens != 7 || got.OutputTokens != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if asked := u.all(); !strings.Contains(asked, "SYSTEM-MARK") || !strings.Contains(asked, "/goal QUESTION-MARK") || !strings.Contains(asked, "image/png") {
		t.Error("the system text, the question or the picture did not reach the model")
	}
	// A conversation that was started ahead answers just the same, once.
	if err := m.Warm(t.Context(), GeminiEndpoint, req.System); err != nil || len(m.ahead) != 1 {
		t.Fatal(len(m.ahead), err)
	}
	if err := m.Warm(t.Context(), GeminiEndpoint, req.System); err != nil {
		t.Fatal(err)
	}
	var said strings.Builder
	req.Words = func(piece string) { said.WriteString(piece) }
	start := time.Now()
	got, err = m.Call(t.Context(), GeminiEndpoint, req)
	warm := time.Since(start)
	if err != nil || got.Text != "GEMINI-ANSWER" || said.String() != got.Text || len(m.ahead) != 0 {
		t.Fatalf("%+v %q %v", got, said.String(), err)
	}
	start = time.Now()
	if _, err := m.Call(t.Context(), GeminiEndpoint, req); err != nil {
		t.Fatal(err)
	}
	t.Log("started ahead", warm, "started for the question", time.Since(start))
	if err := m.Warm(t.Context(), GeminiEndpoint, "another system text"); err != nil {
		t.Fatal(err)
	}
	if err := m.SignOut(t.Context(), GeminiEndpoint); err != nil || len(m.ahead) != 0 {
		t.Fatal(len(m.ahead), err)
	}
	noTrace(t, m)
}

func TestGeminiProgramStopsAtATool(t *testing.T) {
	for name, call := range map[string]gemini{
		"file":    {"name": "read_file", "args": gemini{"Path": "/etc/hostname"}},
		"command": {"name": "run_command", "args": gemini{"CommandLine": "id", "WaitMsBeforeAsync": 1000, "toolSummary": "x"}},
		"search":  {"name": "search_web", "args": gemini{"query": "x"}},
		"agent":   {"name": "invoke_subagent", "args": gemini{"TypeName": "self", "Role": "x", "Prompt": "y"}},
	} {
		t.Run(name, func(t *testing.T) {
			m := confined(t)
			m.Programs[programGemini] = program(t, "antigravity")
			u := serve(t, func(_, body string) string {
				if strings.Contains(body, `"tools"`) && !strings.Contains(body, "functionResponse") {
					return geminiAnswer(gemini{"functionCall": call})
				}
				return geminiAnswer(gemini{"text": "AFTER-TOOL"})
			})
			m.Env = []string{"GEMINI_API_KEY=" + strings.Repeat("x", 39), "GOOGLE_GEMINI_BASE_URL=" + u.URL, "NO_PROXY=127.0.0.1"}
			if got, err := m.Call(t.Context(), GeminiEndpoint, question("")); err == nil {
				t.Fatalf("answered after a tool call: %+v", got)
			}
			if !strings.Contains(u.all(), "QUESTION-MARK") {
				t.Fatal("the model was never asked")
			}
		})
	}
}

func TestClaudeProgram(t *testing.T) {
	m := confined(t)
	m.Programs[programClaude] = program(t, "claude")
	u := serve(t, func(string, string) string {
		return "event: message_start\n" + event(gemini{"type": "message_start", "message": gemini{"id": "m", "type": "message", "role": "assistant", "model": "claude-test", "content": []any{}, "usage": gemini{"input_tokens": 9, "output_tokens": 1}}}) +
			"event: content_block_start\n" + event(gemini{"type": "content_block_start", "index": 0, "content_block": gemini{"type": "text", "text": ""}}) +
			"event: content_block_delta\n" + event(gemini{"type": "content_block_delta", "index": 0, "delta": gemini{"type": "text_delta", "text": "CLAUDE-ANSWER"}}) +
			"event: content_block_stop\n" + event(gemini{"type": "content_block_stop", "index": 0}) +
			"event: message_delta\n" + event(gemini{"type": "message_delta", "delta": gemini{"stop_reason": "end_turn"}, "usage": gemini{"output_tokens": 4}}) +
			"event: message_stop\n" + event(gemini{"type": "message_stop"})
	})
	m.Env = []string{"ANTHROPIC_API_KEY=sk-ant-synthetic", "ANTHROPIC_BASE_URL=" + u.URL, "NO_PROXY=127.0.0.1"}
	models, err := m.Models(t.Context(), ClaudeEndpoint)
	if err != nil || len(models) == 0 || !strings.HasPrefix(models[0].Name, "Claude") {
		t.Fatalf("%+v %v", models, err)
	}
	// The system text can name a client, so it must not be on a command line.
	seen := make(chan bool, 1)
	ask := question(models[0].ID)
	ask.Sending = func(context.Context) error {
		lines, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		open := false
		for _, at := range lines {
			raw, _ := os.ReadFile(at)
			open = open || strings.Contains(string(raw), m.Dir) && strings.Contains(string(raw), "SYSTEM-MARK")
		}
		seen <- open
		return nil
	}
	var said strings.Builder
	ask.Words = func(piece string) { said.WriteString(piece) }
	got, err := m.Call(t.Context(), ClaudeEndpoint, ask)
	if <-seen {
		t.Error("the system text is on a command line")
	}
	if err != nil || got.Text != "CLAUDE-ANSWER" || said.String() != got.Text || got.InputTokens != 9 || got.OutputTokens != 4 {
		t.Fatalf("%+v %v", got, err)
	}
	asked := u.all()
	if !strings.Contains(asked, "SYSTEM-MARK") || !strings.Contains(asked, "/goal QUESTION-MARK") || !strings.Contains(asked, "image/png") {
		t.Error("the system text, the question or the picture did not reach the model")
	}
	for _, body := range u.asked {
		var sent struct {
			Tools []any `json:"tools"`
		}
		if json.Unmarshal([]byte(body), &sent); len(sent.Tools) != 0 {
			t.Errorf("the model was offered %d tools", len(sent.Tools))
		}
	}
	noTrace(t, m)
}

func TestOpenCodeProgram(t *testing.T) {
	m := confined(t)
	m.Programs[programOpenCode] = program(t, "opencode")
	u := serve(t, func(string, string) string {
		return event(gemini{"id": "c", "object": "chat.completion.chunk", "model": "m", "choices": []any{gemini{"index": 0, "delta": gemini{"role": "assistant", "content": "OPENCODE-ANSWER"}}}}) +
			event(gemini{"id": "c", "object": "chat.completion.chunk", "model": "m", "choices": []any{gemini{"index": 0, "delta": gemini{}, "finish_reason": "stop"}}, "usage": gemini{"prompt_tokens": 11, "completion_tokens": 5, "total_tokens": 16}}) +
			"data: [DONE]\n\n"
	})
	config, _ := json.Marshal(gemini{"providers": gemini{"office": gemini{"package": "@opencode/ai/providers/openai-compatible", "settings": gemini{"baseURL": u.URL + "/v1"},
		"models": gemini{"local-model": gemini{"name": "Local model"}}}}})
	m.Env = []string{"OPENCODE_CONFIG_CONTENT=" + string(config), "NO_PROXY=127.0.0.1"}
	models, err := m.Models(t.Context(), openCodeEndpoint+"office")
	if err != nil || len(models) != 1 || models[0].ID != "local-model" {
		t.Fatalf("%+v %v", models, err)
	}
	if err := m.Warm(t.Context(), openCodeEndpoint+"office", ""); err != nil {
		t.Fatal(err)
	}
	ask := question("local-model")
	var said strings.Builder
	ask.Words = func(piece string) { said.WriteString(piece) }
	warmth, limit := 0.3, 77
	ask.Settings = Settings{Temperature: &warmth, MaxTokens: &limit}
	got, err := m.Call(t.Context(), openCodeEndpoint+"office", ask)
	if err != nil || got.Text != "OPENCODE-ANSWER" || said.String() != got.Text || got.InputTokens != 11 || got.OutputTokens != 5 {
		t.Fatalf("%+v %v", got, err)
	}
	asked := u.all()
	if !strings.Contains(asked, "SYSTEM-MARK") || !strings.Contains(asked, "/goal QUESTION-MARK") || !strings.Contains(asked, "image/png") {
		t.Error("the system text, the question or the picture did not reach the model")
	}
	if !strings.Contains(asked, `{"role":"system","content":"SYSTEM-MARK"}`) || !strings.Contains(asked, `"temperature":0.3`) || !strings.Contains(asked, `"max_completion_tokens":77`) {
		t.Error("the system text or a setting did not arrive as given:", asked)
	}
	if strings.Contains(asked, `"tools"`) {
		t.Error("the model was offered tools")
	}
	// A saved sign-in comes back after a restart, and never lies on disk in the clear.
	saved := `[{"id":"cred_test1","integrationID":"xai","label":"x","active":true,"value":{"type":"key","key":"synthetic-key-mark"}}]`
	m.serverFor("").stop()
	m.Vault = &memory{values: map[string][]byte{"": []byte(saved)}}
	if err := m.openCode(t.Context(), "", func(s openCodeAPI) error {
		list, err := s.credentials(t.Context())
		if err != nil || len(list) != 1 || list[0].Integration != "xai" {
			t.Errorf("%+v %v", list, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A second sign-in that fails leaves the first in use; one that works replaces it.
	accounts := func() (list []openCodeCredential) {
		if err := m.openCode(t.Context(), "", func(s openCodeAPI) (err error) { list, err = s.credentials(t.Context()); return err }); err != nil {
			t.Fatal(err)
		}
		return list
	}
	before := accounts()
	second := openCodeCredential{ID: "cred_test2", Integration: "xai", Label: "y", Active: true, Value: json.RawMessage(`{"type":"key","key":"synthetic-key-two"}`)}
	for _, keep := range []bool{false, true} {
		if err := m.openCode(t.Context(), "", func(s openCodeAPI) error { return s.add(t.Context(), second) }); err != nil {
			t.Fatal(err)
		}
		if err := m.settleOpenCode(t.Context(), m.serverFor(""), "xai", before, keep); err != nil {
			t.Fatal(err)
		}
		want := map[bool]string{false: "cred_test1", true: "cred_test2"}[keep]
		if left := accounts(); len(left) != 1 || left[0].ID != want || !left[0].Active {
			t.Fatalf("keep=%v left %+v", keep, left)
		}
	}
	if err := m.SignOut(t.Context(), openCodeEndpoint+"xai"); err != nil {
		t.Fatal(err)
	}
	if left, _ := m.Vault.Load(t.Context(), ""); len(left) != 0 {
		t.Errorf("the sign-in is still saved: %s", left)
	}
	noTrace(t, m)
}

// OpenAI sells far more models than a ChatGPT plan can use, and OpenCode lists all of them
// until it has read the account.
func TestOpenCodeProgramListsOnlyThePlansModels(t *testing.T) {
	m := confined(t)
	m.Programs[programOpenCode] = program(t, "opencode")
	raw, err := json.Marshal([]gemini{{"id": "cred_1", "integrationID": "openai", "label": "Test", "active": true, "value": gemini{
		"type": "oauth", "methodID": "chatgpt-browser", "access": "a", "refresh": "r", "expires": time.Now().Add(time.Hour).UnixMilli(), "metadata": gemini{"accountID": "test"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	vault := memory{}
	if err := vault.Save(t.Context(), "", raw); err != nil {
		t.Fatal(err)
	}
	m.Vault = &vault
	models, err := m.Models(t.Context(), openCodeEndpoint+"openai")
	if err != nil || len(models) == 0 {
		t.Fatalf("%+v %v", models, err)
	}
	for _, model := range models {
		if strings.HasPrefix(model.ID, "gpt-4") || strings.HasPrefix(model.ID, "o1") || strings.HasPrefix(model.ID, "text-") {
			t.Errorf("%s is not in a ChatGPT plan", model.ID)
		}
	}
}

// OpenCode lists only its free models until the account's settings arrive from its Console,
// which takes longer than the list needs to look finished. A plan the account has, such as
// OpenCode Go, comes with it as a provider of its own.
func TestOpenCodeProgramWaitsForTheAccount(t *testing.T) {
	m := confined(t)
	m.Programs[programOpenCode] = program(t, "opencode")
	m.Vault = &memory{}
	var console *httptest.Server
	console = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/decide/systemone":
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), "gemini-decision-2") || !strings.Contains(string(raw), "made-up letter") || !strings.Contains(string(raw), "Depositions") {
				t.Errorf("asked %s", raw)
			}
			_, _ = io.WriteString(w, `{"model":"m","answers":{"category":{"type":"choice","choice":"correspondence","probabilities":{"correspondence":0.9,"discovery":0.1},"confidence":0.88}},"usage":{"input_tokens":12,"output_tokens":1}}`)
		case "/hear/audio/transcriptions":
			_, _ = io.WriteString(w, `{"text":"hello there","duration":2,"segments":[{"id":0,"text":"hello there","start":0,"end":1.5}]}`)
		default:
			time.Sleep(4 * time.Second)
			at := func(id, path string) string {
				return `"` + id + `":{"settings":{"baseURL":"` + console.URL + path + `"}}`
			}
			_, _ = io.WriteString(w, `{"providers":{"opencode-go":{"name":"OpenCode Go"},"opencode":{"models":{`+at("gemini-decision-2", "/decide")+`,`+at("whisper-large-v3", "/hear")+`}}}}`)
		}
	}))
	t.Cleanup(console.Close)
	value, err := json.Marshal(gemini{"type": "oauth", "methodID": "device", "access": "a", "refresh": "r",
		"expires": time.Now().Add(time.Hour).UnixMilli(), "metadata": gemini{"server": console.URL, "orgID": "o"}})
	if err != nil {
		t.Fatal(err)
	}
	// The program is already running when the account signs in, as on the AI page.
	err = m.openCode(t.Context(), "", func(s openCodeAPI) error {
		if err := s.api(t.Context(), http.MethodGet, "/api/model", nil, nil); err != nil {
			return err
		}
		time.Sleep(2 * time.Second)
		return s.add(t.Context(), openCodeCredential{ID: "cred_1", Integration: "opencode", Label: "Test", Active: true, Value: value})
	})
	if err != nil {
		t.Fatal(err)
	}
	models, err := m.Models(t.Context(), openCodeEndpoint+"opencode")
	if err != nil {
		t.Fatal(err)
	}
	own, plan, special := 0, "", map[string]bool{}
	for _, model := range models {
		if model.Decision || model.Speech {
			special[model.ID] = true
			continue
		}
		if strings.HasPrefix(model.ID, "opencode-go/") {
			plan = model.Name
			continue
		}
		own++
	}
	if own < 30 || !strings.HasSuffix(plan, " (OpenCode Go)") {
		t.Fatalf("%d models of OpenCode's own, one of the plan's is %q", own, plan)
	}
	// The models made for one job are listed for it, and answer.
	if !special["gemini-decision-2"] || !special["opencode-go/gemini-decision-2"] || !special["whisper-large-v3"] || special["gpt-transcribe"] {
		t.Errorf("%v", special)
	}
	at := openCodeEndpoint + "opencode"
	got, err := m.Decide(t.Context(), at, Question{Model: "gemini-decision-2", Ask: "Which?", Text: "A made-up letter.",
		Choices: []Choice{{"correspondence", "Letters"}, {"discovery", "Depositions"}}})
	if err != nil || got != (Decided{Key: "correspondence", Confidence: 0.88, InputTokens: 12, OutputTokens: 1}) {
		t.Errorf("%+v %v", got, err)
	}
	raw, err := m.Transcribe(t.Context(), at, Recording{Model: "whisper-large-v3", Audio: Part{Name: "a.wav", MediaType: "audio/wav", Data: silence}})
	if err != nil || !strings.Contains(string(raw), `"end":1.5`) {
		t.Errorf("%s %v", raw, err)
	}
	if provider, model := m.routed("opencode", "opencode-go/glm"); provider != "opencode-go" || model != "glm" {
		t.Errorf("%s %s", provider, model)
	}
	if provider, model := m.routed("xai", "grok/x"); provider != "xai" || model != "grok/x" {
		t.Errorf("%s %s", provider, model)
	}
}
