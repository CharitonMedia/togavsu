package doctender

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func TestStreamedAnswer(t *testing.T) {
	var asked map[string]any
	var events []string
	kind := "text/event-stream"
	serve := func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		asked = nil
		_ = json.Unmarshal(raw, &asked)
		w.Header().Set("Content-Type", kind)
		for _, e := range events {
			_, _ = io.WriteString(w, e+"\n\n")
			w.(http.Flusher).Flush()
		}
	}
	key := func(context.Context) (string, error) { return "made-up-key", nil }
	warmth, top, limit := 0.4, 0.9, 50
	ask := func(tr PasuTransport, c inference.Connection, model string) (string, []string, error) {
		var said []string
		got, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: c, Model: model, Operation: inference.Chat}, key, nil,
			Request{Task: "pasu_chat", System: "SYSTEM", Parts: []Part{{Text: "QUESTION"}}, Words: func(s string) { said = append(said, s) },
				Settings: harness.Settings{Temperature: &warmth, TopP: &top, MaxTokens: &limit, Stop: []string{"END"}}})
		return got.Text, said, err
	}
	gemini := inference.Connection{ID: "g", Provider: inference.Compatible, BaseURL: geminiBase, EndpointID: "gemini", CredentialRef: "ref"}
	google := standInFor(t, "generativelanguage.googleapis.com", serve)

	events = []string{`data: {"model":"gemini-2.5-pro","choices":[{"index":0,"delta":{"role":"assistant","content":"Good "}}]}`,
		`data: {"model":"gemini-2.5-pro","choices":[{"index":0,"delta":{"content":"morning"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`, "data: [DONE]"}
	text, said, err := ask(google, gemini, "gemini-2.5-pro")
	if err != nil || text != "Good morning" || !slices.Equal(said, []string{"Good ", "morning"}) {
		t.Fatalf("%q %q %v", text, said, err)
	}
	if asked["stream"] != true || asked["temperature"] != 0.4 || asked["top_p"] != 0.9 || asked["max_tokens"] != 50.0 || asked["seed"] != nil {
		t.Errorf("%v", asked)
	}
	if first := asked["messages"].([]any)[0].(map[string]any); first["role"] != "system" || !strings.HasPrefix(first["content"].(string), "SYSTEM") {
		t.Errorf("%v", first)
	}
	// A model that sets its own temperature gets none.
	events[0], events[1] = strings.ReplaceAll(events[0], "2.5", "4"), strings.ReplaceAll(events[1], "2.5", "4")
	if _, _, err = ask(google, gemini, "gemini-4-pro"); err != nil || asked["temperature"] != nil || asked["max_tokens"] != 50.0 {
		t.Errorf("%v %v", asked, err)
	}
	// The connection's key never reaches the page, not even cut in two.
	events = []string{`data: {"choices":[{"delta":{"content":"it is made-up"}}]}`, `data: {"choices":[{"delta":{"content":"-key ok"},"finish_reason":"stop"}]}`}
	if _, said, err = ask(google, gemini, "gemini-4-pro"); err == nil || strings.Join(said, "") != "it is " {
		t.Errorf("%q %v", said, err)
	}
	// An answer that stops partway is not an answer.
	events = []string{`data: {"choices":[{"delta":{"content":"half"}}]}`}
	if _, _, err = ask(google, gemini, "gemini-4-pro"); err == nil {
		t.Error("half an answer passed as a whole one")
	}
	// A server that doesn't stream still answers.
	kind, events = "application/json", []string{`{"choices":[{"message":{"content":"whole"}}]}`}
	if text, said, err = ask(google, gemini, "gemini-4-pro"); err != nil || text != "whole" || len(said) != 0 {
		t.Errorf("%q %q %v", text, said, err)
	}

	kind = "text/event-stream"
	events = []string{"event: message_start\ndata: " + `{"type":"message_start","message":{"model":"claude-opus-4-6","usage":{"input_tokens":9}}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hidden"}}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello"}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`, `data: {"type":"message_stop"}`}
	claude := inference.Connection{ID: "c", Provider: inference.Anthropic, BaseURL: "https://api.anthropic.com/v1", CredentialRef: "ref"}
	text, said, err = ask(standInFor(t, "api.anthropic.com", serve), claude, "claude-opus-4-6")
	if err != nil || text != "Hello" || strings.Join(said, "") != "Hello" {
		t.Fatalf("%q %q %v", text, said, err)
	}
	if !strings.HasPrefix(asked["system"].(string), "SYSTEM") || asked["temperature"] != 0.4 || asked["top_p"] != nil || asked["max_tokens"] != 50.0 || asked["stop_sequences"] == nil || asked["stop"] != nil {
		t.Errorf("%v", asked)
	}
}
