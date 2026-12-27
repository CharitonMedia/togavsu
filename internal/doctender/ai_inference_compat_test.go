package doctender

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestRouterFallsBackOnMalformedChatContent(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		asked = append(asked, body.Model)
		mu.Unlock()
		if body.Model == "gpt-primary" {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":{"text":"52"}}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"52"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.compatible_api_key", "c")
	set("ai.compatible_base_url", srv.URL)
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	set("ai.secondary_provider", "compatible")
	set("ai.secondary_strong_model", "gpt-secondary")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL, ProviderCompatible: srv.URL}}

	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read"})
	if err != nil || resp.Text != "52" || !resp.FellBack || resp.Model != "gpt-secondary" {
		t.Fatalf("malformed object content did not fall back: %+v %v asked=%v", resp, err, asked)
	}

	asked = nil
	srvNumber := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		asked = append(asked, body.Model)
		mu.Unlock()
		if body.Model == "gpt-primary" {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":52}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"52"}}]}`)
	}))
	defer srvNumber.Close()
	r.BaseURLs = map[string]string{ProviderOpenAI: srvNumber.URL, ProviderCompatible: srvNumber.URL}
	set("ai.compatible_base_url", srvNumber.URL)
	resp, err = r.Call(ctx, Request{Task: TaskOCR, System: "read"})
	if err != nil || resp.Text != "52" || !resp.FellBack || resp.Model != "gpt-secondary" {
		t.Fatalf("malformed number content did not fall back: %+v %v asked=%v", resp, err, asked)
	}
}

func TestAnthropicHonorsConfiguredMaxTokens(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	if _, err := reg.Set(ctx, "ai.anthropic_api_key", "k", admin); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(ctx, "ai.primary_provider", "anthropic", admin); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(ctx, "ai.primary_strong_model", "claude-strong", admin); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(ctx, "ai.primary_fast_model", "claude-fast", admin); err != nil {
		t.Fatal(err)
	}
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderAnthropic: srv.URL}}
	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read", MaxTokens: 512})
	if err != nil || resp.Text != "ok" {
		t.Fatalf("anthropic call = %+v %v", resp, err)
	}
	if got["max_tokens"] != float64(512) {
		t.Fatalf("anthropic max_tokens = %v, want configured 512", got["max_tokens"])
	}
}

func TestChatRetriesUnsupportedMaxTokensWithoutDroppingAcceptedCap(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			http.Error(w, `{"error":{"message":"max_tokens is not supported","param":"max_tokens","code":"unsupported_parameter"}}`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL}}
	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read", MaxTokens: 300})
	if err != nil || resp.Text != "ok" {
		t.Fatalf("openai-compatible max_tokens rejection = %+v %v", resp, err)
	}
	if len(bodies) < 2 || bodies[0]["max_tokens"] != float64(300) {
		t.Fatalf("configured max_tokens was not sent before compatibility retry: %v", bodies)
	}
}

func TestChatKeepsCapWhenMaxCompletionTokensValueRejected(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			http.Error(w, `{"error":{"message":"max_tokens is not supported","param":"max_tokens","code":"unsupported_parameter"}}`, http.StatusBadRequest)
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			http.Error(w, `{"error":{"message":"max_completion_tokens must be at least 16","param":"max_completion_tokens","code":"invalid_value"}}`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"uncapped"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL}}
	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read", MaxTokens: 8})
	if err == nil {
		t.Fatalf("value-range rejection of max_completion_tokens succeeded: %+v bodies=%v", resp, bodies)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no uncapped third request): %v", len(bodies), bodies)
	}
	if bodies[0]["max_tokens"] != float64(8) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
	if bodies[1]["max_completion_tokens"] != float64(8) {
		t.Fatalf("retry omitted supported max_completion_tokens cap: %v", bodies[1])
	}
	if _, present := bodies[1]["max_tokens"]; present {
		t.Fatalf("retry still sent max_tokens: %v", bodies[1])
	}
}

func TestChatKeepsCapWhenMaxCompletionTokensUnsupportedValueRejected(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			http.Error(w, `{"error":{"message":"max_tokens is not supported","param":"max_tokens","code":"unsupported_parameter"}}`, http.StatusBadRequest)
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			http.Error(w, `{"error":{"code":"invalid_value","message":"Unsupported value: max_completion_tokens does not support 8 with this model."}}`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"uncapped"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL}}
	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read", MaxTokens: 8})
	if err == nil {
		t.Fatalf("unsupported-value rejection of max_completion_tokens succeeded: %+v bodies=%v", resp, bodies)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no uncapped third request): %v", len(bodies), bodies)
	}
	if bodies[0]["max_tokens"] != float64(8) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
	if bodies[1]["max_completion_tokens"] != float64(8) {
		t.Fatalf("retry omitted supported max_completion_tokens cap: %v", bodies[1])
	}
	if _, present := bodies[1]["max_tokens"]; present {
		t.Fatalf("retry still sent max_tokens: %v", bodies[1])
	}
}

func TestChatRetriesOpenAIUnsupportedMaxTokensMessage(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			http.Error(w, `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter"}}`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL}}
	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read", MaxTokens: 300})
	if err != nil || resp.Text != "ok" {
		t.Fatalf("openai unsupported max_tokens message = %+v %v", resp, err)
	}
	if len(bodies) != 2 || bodies[0]["max_tokens"] != float64(300) {
		t.Fatalf("configured max_tokens was not sent before compatibility retry: %v", bodies)
	}
	if bodies[1]["max_completion_tokens"] != float64(300) {
		t.Fatalf("retry omitted max_completion_tokens: %v", bodies[1])
	}
}

func TestChatKeepsCapWhenMaxCompletionTokensSettingRejected(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			http.Error(w, `{"error":{"message":"max_tokens is not supported","param":"max_tokens","code":"unsupported_parameter"}}`, http.StatusBadRequest)
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			http.Error(w, `A max_completion_tokens setting of 8 is not supported by this model`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"uncapped"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL}}
	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read", MaxTokens: 8})
	if err == nil {
		t.Fatalf("max_completion_tokens setting rejection succeeded: %+v bodies=%v", resp, bodies)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no uncapped third request): %v", len(bodies), bodies)
	}
	if bodies[0]["max_tokens"] != float64(8) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
	if bodies[1]["max_completion_tokens"] != float64(8) {
		t.Fatalf("retry omitted supported max_completion_tokens cap: %v", bodies[1])
	}
	if _, present := bodies[1]["max_tokens"]; present {
		t.Fatalf("retry still sent max_tokens: %v", bodies[1])
	}
}

func TestChatKeepsCapWhenMaxCompletionTokensErrorNamesOtherParam(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			http.Error(w, `{"error":{"message":"max_tokens is not supported","param":"max_tokens","code":"unsupported_parameter"}}`, http.StatusBadRequest)
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			http.Error(w, `{"error":{"code":"unsupported_parameter","param":"reasoning_effort","message":"Unsupported parameter reasoning_effort when combined with max_completion_tokens"}}`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"uncapped"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL}}
	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read", MaxTokens: 8})
	if err == nil {
		t.Fatalf("reasoning_effort rejection on max_completion_tokens retry succeeded: %+v bodies=%v", resp, bodies)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no uncapped third request): %v", len(bodies), bodies)
	}
	if bodies[0]["max_tokens"] != float64(8) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
	if bodies[1]["max_completion_tokens"] != float64(8) {
		t.Fatalf("retry omitted supported max_completion_tokens cap: %v", bodies[1])
	}
	if _, present := bodies[1]["max_tokens"]; present {
		t.Fatalf("retry still sent max_tokens: %v", bodies[1])
	}
}

func TestChatRetriesUnknownMaxCompletionTokensParameter(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			http.Error(w, `{"error":{"message":"max_tokens is not supported","param":"max_tokens","code":"unsupported_parameter"}}`, http.StatusBadRequest)
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			http.Error(w, `{"error":{"message":"unknown parameter 'max_completion_tokens'","param":"max_completion_tokens","code":"unknown_parameter"}}`, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL}}
	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read", MaxTokens: 300})
	if err != nil || resp.Text != "ok" {
		t.Fatalf("unknown max_completion_tokens parameter = %+v %v", resp, err)
	}
	if len(bodies) != 3 {
		t.Fatalf("provider calls = %d, want 3 after both token-cap fields were rejected: %v", len(bodies), bodies)
	}
	if bodies[1]["max_completion_tokens"] != float64(300) {
		t.Fatalf("retry omitted max_completion_tokens: %v", bodies[1])
	}
	if _, present := bodies[2]["max_tokens"]; present {
		t.Fatalf("uncapped retry still sent max_tokens: %v", bodies[2])
	}
	if _, present := bodies[2]["max_completion_tokens"]; present {
		t.Fatalf("uncapped retry still sent max_completion_tokens: %v", bodies[2])
	}
}

func TestRouterFallsBackOnMalformedLaterChoiceContent(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		asked = append(asked, body.Model)
		mu.Unlock()
		if body.Model == "gpt-primary" {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"52"}},{"message":{"content":true}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"52"}}]}`)
	}))
	defer srv.Close()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	set("ai.openai_api_key", "o")
	set("ai.compatible_api_key", "c")
	set("ai.compatible_base_url", srv.URL)
	set("ai.primary_provider", "openai")
	set("ai.primary_strong_model", "gpt-primary")
	set("ai.primary_fast_model", "gpt-fast")
	set("ai.secondary_provider", "compatible")
	set("ai.secondary_strong_model", "gpt-secondary")
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderOpenAI: srv.URL, ProviderCompatible: srv.URL}}

	resp, err := r.Call(ctx, Request{Task: TaskOCR, System: "read"})
	if err != nil || resp.Text != "52" || !resp.FellBack || resp.Model != "gpt-secondary" {
		t.Fatalf("boolean content in choices[1] did not fall back: %+v %v asked=%v", resp, err, asked)
	}
}
