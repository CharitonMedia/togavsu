package core

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

func TestPGTerminalCategoryTransportFailuresAreAudited(t *testing.T) {
	for _, secondary := range []bool{false, true} {
		name := "no secondary"
		if secondary {
			name = "both providers fail"
		}
		t.Run(name, func(t *testing.T) {
			base := NewProvider()
			defer base.Close()
			var receivedPrimary, receivedSecondary atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				if bytes.Contains(body, []byte("Choose exactly one category for the document")) {
					receivedPrimary.Add(1)
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("synthetic-upstream-diagnostic"))
					return
				}
				base.Server.Config.Handler.ServeHTTP(w, r)
			}))
			defer primary.Close()
			fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/models" {
					_, _ = w.Write([]byte(`{"data":[]}`))
					return
				}
				if n, err := io.Copy(io.Discard, r.Body); err == nil && n > 0 {
					receivedSecondary.Add(1)
				}
				_, _ = w.Write([]byte("synthetic-unreadable-provider-response"))
			}))
			defer fallback.Close()
			d := newDocs(t, func(c *Config) {
				c.ProviderURLs = map[string]string{"openai": primary.URL(), "compatible": fallback.URL()}
				c.NoBackground = true
			})
			d.useProvider()
			want := []string{"openai"}
			if secondary {
				want = append(want, "compatible")
				for key, value := range map[string]string{
					"ai.secondary_provider":     "compatible",
					"ai.secondary_strong_model": "synthetic-secondary-model",
					"ai.compatible_api_key":     providerKey,
				} {
					d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
				}
			}
			matter, _ := d.matter("Synthetic terminal provider failure", "", nil)
			d.upload(d.staff, matter, "motion.txt", "text/plain", []byte(motionText), nil)
			d.drain()
			if receivedPrimary.Load() == 0 || (receivedSecondary.Load() != 0) != secondary {
				t.Fatal("the expected providers did not receive the synthetic categorization request")
			}
			got := d.admin.must(http.StatusOK, "GET", "/api/v1/ai/calls?task=categorizing", nil)
			rows := items(t, got)
			if len(rows) == 0 || strings.Contains(got.body, "synthetic-upstream-diagnostic") || strings.Contains(got.body, "synthetic-unreadable-provider-response") {
				t.Fatal("expected sanitized terminal failure attempts")
			}
			for _, row := range rows {
				attempts, _ := row["attempts"].([]any)
				if len(attempts) != len(want) {
					t.Fatalf("wanted one recorded attempt per contacted provider: got %v", attempts)
				}
				for i, a := range attempts {
					attempt, _ := a.(map[string]any)
					if attempt["status"] != "failed" || attempt["provider"] != want[i] {
						t.Fatalf("attempt %d = %v, want failed %s", i, attempt, want[i])
					}
				}
			}
		})
	}
}
