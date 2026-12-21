package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPGDecisionAttemptStatusInCallLog(t *testing.T) {
	provider := NewProvider()
	defer provider.Close()
	category := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("synthetic-service-only-diagnostic"))
	}))
	defer category.Close()
	d := newDocs(t, func(c *Config) {
		c.ProviderURLs = map[string]string{"openai": provider.URL()}
		c.NoBackground = true
	})
	d.useProvider()
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/doctender.laya_url", map[string]any{"value": category.URL})
	matter, _ := d.matter("Synthetic decision attempt", "", nil)
	f := str(t, d.upload(d.staff, matter, "motion.txt", "text/plain", []byte(motionText), nil), "id")
	d.drain()
	if st := d.dtStatus(d.atty, f); st["status"] != "published" {
		t.Fatalf("document did not publish after fallback: %v", st)
	}
	for name, want := range map[string]string{"laya": "failed", "openai": "succeeded"} {
		got := d.admin.must(http.StatusOK, "GET", "/api/v1/ai/calls?task=categorizing&provider="+name, nil)
		rows := items(t, got)
		if len(rows) != 1 || strings.Contains(got.body, "synthetic-service-only-diagnostic") {
			t.Fatalf("%s: expected one sanitized attempt", name)
		}
		attempts, _ := rows[0]["attempts"].([]any)
		if len(attempts) != 1 {
			t.Fatalf("%s: expected one attempt, got %v", name, attempts)
		}
		attempt, _ := attempts[0].(map[string]any)
		if attempt["status"] != want || attempt["provider"] != name {
			t.Fatalf("%s: want %q, got %v", name, want, attempt)
		}
	}
	tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=ai&task=categorizing&provider=laya", nil)
	if !strings.Contains(tab.body, "<td>Failed</td>") {
		t.Fatal("the AI tab did not mark the decision attempt failed")
	}
}

func TestPGRejectedAICategoriesShowFailedAttempts(t *testing.T) {
	for _, tt := range []struct {
		name   string
		answer string
	}{
		{"malformed", "synthetic fixture is not JSON"},
		{"inactive", `{"category":"synthetic-inactive-category","confidence":0.98}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			provider := NewProvider()
			defer provider.Close()
			const marker = "synthetic categorizing fixture"
			provider.CategoryResponse(marker, tt.answer)
			d := newDocs(t, func(c *Config) {
				c.ProviderURLs = map[string]string{"openai": provider.URL()}
				c.NoBackground = true
			})
			d.useProvider()
			prices := map[string]any{}
			for _, model := range []string{"gpt-test-fast", "gpt-test-strong", "gpt-6.1-sol"} {
				prices[model] = map[string]any{"input": 1e8, "output": 0}
			}
			d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.model_prices", map[string]any{"value": prices})
			matter, _ := d.matter("Synthetic rejected category", "", nil)
			d.upload(d.staff, matter, "motion.txt", "text/plain", []byte(motionText+"\n"+marker), nil)
			d.drain()
			got := d.admin.must(http.StatusOK, "GET", "/api/v1/ai/calls?task=categorizing&provider=openai", nil)
			rows := items(t, got)
			if len(rows) == 0 || strings.Contains(got.body, tt.answer) {
				t.Fatal("expected sanitized category attempts")
			}
			for _, row := range rows {
				attempts, _ := row["attempts"].([]any)
				if len(attempts) != 1 {
					t.Fatalf("expected one attempt for this fake provider, got %v", attempts)
				}
				attempt, _ := attempts[0].(map[string]any)
				tokens, _ := attempt["tokens_in"].(float64)
				cost, _ := attempt["cost_micro_usd"].(float64)
				if attempt["status"] != "failed" || tokens <= 0 || cost <= 0 {
					t.Fatalf("a rejected response must be logged as failed with tokens and cost: %v", attempt)
				}
			}
			tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=ai&task=categorizing&provider=openai", nil)
			if !strings.Contains(tab.body, "<td>Failed</td>") || strings.Contains(tab.body, "<td>Succeeded</td>") {
				t.Fatal("the AI tab did not show the rejected category attempts as failed")
			}
		})
	}
}
