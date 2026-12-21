package doctender

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type categoryAttemptSettings struct {
	values  map[string]string
	failKey string
}

func (s categoryAttemptSettings) Get(_ context.Context, key string) (string, error) {
	if key == s.failKey {
		return "", errors.New("synthetic settings failure")
	}
	return s.values[key], nil
}

func TestCategorizingAuditAttemptMatrix(t *testing.T) {
	const approved = "accepted synthetic category"
	for _, tc := range []struct {
		name                             string
		preflight, text                  string
		primaryHTTP, secondaryHTTP, sent int
		provider                         string
		failed, fellBack, wantErr        bool
		validatorOff                     bool
	}{
		{name: "primary setup error", preflight: "ai.timeout", primaryHTTP: 200, wantErr: true},
		{name: "valid answer", primaryHTTP: 200, text: approved, sent: 1, provider: ProviderOpenAI},
		{name: "rejected answer", primaryHTTP: 200, text: "invalid", sent: 1, provider: ProviderOpenAI, failed: true},
		{name: "terminal HTTP failure", primaryHTTP: 503, sent: 1, provider: ProviderOpenAI, failed: true, wantErr: true},
		{name: "secondary succeeds", primaryHTTP: 503, secondaryHTTP: 200, text: approved, sent: 2, provider: ProviderCompatible, fellBack: true},
		{name: "both providers fail", primaryHTTP: 503, secondaryHTTP: 502, sent: 2, provider: ProviderCompatible, failed: true, fellBack: true, wantErr: true},
		{name: "secondary setup error", preflight: "ai.compatible_api_key", primaryHTTP: 503, secondaryHTTP: 200, sent: 1, provider: ProviderOpenAI, failed: true, wantErr: true},
		{name: "other requests retain behavior", primaryHTTP: 503, sent: 1, wantErr: true, validatorOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				status := tc.primaryHTTP
				if strings.HasPrefix(r.URL.Path, "/secondary/") {
					status = tc.secondaryHTTP
				}
				if status != http.StatusOK {
					w.WriteHeader(status)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"message": map[string]any{"content": tc.text}}},
					"usage":   map[string]int{"prompt_tokens": 8, "completion_tokens": 5},
				})
			}))
			defer server.Close()
			settings := categoryAttemptSettings{failKey: tc.preflight, values: map[string]string{
				"ai.task_overrides": "{}", "ai.timeout": "3s",
				"ai.primary_provider": ProviderOpenAI, "ai.openai_api_key": "synthetic-key",
				"ai.categorizing_model": "synthetic-primary", "ai.labeling_model": "synthetic-primary",
				"ai.primary_strong_model": "synthetic-primary",
			}}
			if tc.secondaryHTTP != 0 {
				settings.values["ai.secondary_provider"] = ProviderCompatible
				settings.values["ai.secondary_strong_model"] = "synthetic-secondary"
			}
			var logs []Response
			var previous []Route
			router := &Router{
				Settings: settings, BaseURLs: map[string]string{
					ProviderOpenAI: server.URL + "/primary", ProviderCompatible: server.URL + "/secondary",
				},
				Log: func(_ context.Context, _ string, resp Response, fallback Route, _, _ domain.ID) error {
					logs = append(logs, resp)
					previous = append(previous, fallback)
					return nil
				},
			}
			req := Request{Task: TaskCategorizing, System: "synthetic categorization", JSON: true}
			if !tc.validatorOff {
				req.validAnswer = func(s string) bool { return s == approved }
			} else {
				req.Task = TaskLabeling
			}
			_, err := router.Call(context.Background(), req)
			if (err != nil) != tc.wantErr || int(sent.Load()) != tc.sent {
				t.Fatalf("requests=%d error=%v, wanted requests=%d error=%t", sent.Load(), err, tc.sent, tc.wantErr)
			}
			if tc.provider == "" {
				if len(logs) != 0 {
					t.Fatalf("unexpected call log: %v", logs)
				}
				return
			}
			if len(logs) != 1 {
				t.Fatalf("expected one log row grouping the provider attempts, got %v", logs)
			}
			row := logs[0]
			if row.Provider != tc.provider || row.Failed != tc.failed || row.FellBack != tc.fellBack {
				t.Fatalf("unexpected attempt result: %+v", row)
			}
			if tc.fellBack != (previous[0].Provider == ProviderOpenAI) {
				t.Fatalf("unexpected earlier attempt: %+v", previous[0])
			}
			if tc.text != "" && (row.PromptTokens != 8 || row.CompletionTokens != 5) {
				t.Fatalf("the recorded answer lost token accounting: %+v", row)
			}
		})
	}
}
