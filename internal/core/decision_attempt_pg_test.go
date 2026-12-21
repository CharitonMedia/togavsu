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
	type usage struct {
		in, out  int
		reported bool
	}
	for _, tc := range []struct {
		name, primary, fallback string
		usage                   []usage
		httpError               bool
	}{
		{"unreported", "", "", []usage{{0, 0, false}}, false},
		{"billed without fallback", `{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3}}`, "", []usage{{7, 3, true}}, false},
		{"billed on both routes", `{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3}}`, `{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, []usage{{7, 3, true}, {5, 2, true}}, false},
		{"reported zero", `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`, "synthetic-unreadable-provider-response", []usage{{0, 0, true}, {0, 0, false}}, false},
		{"secondary answers", `{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3}}`, `{"choices":[{"message":{"content":"{\"category\":\"court_filing\"}"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, []usage{{7, 3, true}, {5, 2, true}}, false},
		{"out-of-range counter", `{"choices":[],"usage":{"prompt_tokens":2147483648,"completion_tokens":3}}`, "", []usage{{0, 3, false}}, false},
		{"secondary answers despite overflow", `{"choices":[],"usage":{"prompt_tokens":2147483647,"completion_tokens":3}}`, `{"choices":[{"message":{"content":"{\"category\":\"court_filing\"}"}}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`, []usage{{0, 3, false}, {1, 2, true}}, false},
		{"HTTP error with billed usage", `{"error":"synthetic-upstream-diagnostic","usage":{"prompt_tokens":6,"completion_tokens":2}}`, "", []usage{{6, 2, true}}, true},
		{"schema-invalid reply on both routes", `{"choices":[{"message":{"content":[]}}],"usage":{"prompt_tokens":11,"completion_tokens":"invalid"}}`, `{"choices":[{"message":{"content":{}}}],"usage":{"prompt_tokens":4,"completion_tokens":3}}`, []usage{{11, 0, false}, {4, 3, true}}, false},
	} {
		secondary := tc.fallback != ""
		t.Run(tc.name, func(t *testing.T) {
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
					if tc.primary == "" {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte("synthetic-upstream-diagnostic"))
					} else {
						if tc.httpError {
							w.WriteHeader(http.StatusServiceUnavailable)
						}
						_, _ = w.Write([]byte(tc.primary))
					}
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
				_, _ = w.Write([]byte(tc.fallback))
			}))
			defer fallback.Close()
			d := newDocs(t, func(c *Config) {
				c.ProviderURLs = map[string]string{"openai": primary.URL, "compatible": fallback.URL}
				c.NoBackground = true
			})
			d.useProvider()
			d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.categorizing_model", map[string]any{"value": "synthetic-primary-model"})
			prices := map[string]any{}
			for _, model := range []string{"synthetic-primary-model", "synthetic-secondary-model", "gpt-test-fast"} {
				prices[model] = map[string]any{"input": 1e6, "output": 1e6}
			}
			d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.model_prices", map[string]any{"value": prices})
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
			file := str(t, d.upload(d.staff, matter, "motion.txt", "text/plain", []byte(motionText), nil), "id")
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
				var total int
				for i, a := range attempts {
					attempt, _ := a.(map[string]any)
					state, model := "failed", "synthetic-primary-model"
					if i == 1 {
						model = "synthetic-secondary-model"
						if strings.HasPrefix(tc.name, "secondary answers") {
							state = "succeeded"
						}
					}
					u := tc.usage[i]
					total += u.in + u.out
					if attempt["status"] != state || attempt["provider"] != want[i] || attempt["model"] != model ||
						attempt["usage_reported"] != u.reported || attempt["tokens_in"] != float64(u.in) || attempt["tokens_out"] != float64(u.out) ||
						attempt["cost_micro_usd"] != float64((u.in+u.out)*10000) {
						t.Fatalf("attempt %d = %v, want %s %s/%s and usage %+v", i, attempt, state, want[i], model, u)
					}
				}
				if row["cost_micro_usd"] != float64(total*10000) {
					t.Fatalf("combined cost did not include all attempts: %v", row)
				}
			}
			tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=ai&task=categorizing", nil)
			if !strings.Contains(tab.body, "Token totals include all attempts.") {
				t.Fatal("the AI tab does not distinguish the aggregate from the model's individual usage")
			}
			if tc.name == "billed on both routes" {
				for _, wantUsage := range []string{
					"openai / <code>synthetic-primary-model</code>: 7 in, 3 out (Usage reported)",
					"compatible / <code>synthetic-secondary-model</code>: 5 in, 2 out (Usage reported)",
				} {
					if !strings.Contains(tab.body, wantUsage) {
						t.Fatalf("the AI tab did not attribute individual usage: wanted %q", wantUsage)
					}
				}
			}
			if tc.name == "reported zero" &&
				(!strings.Contains(tab.body, "0 in, 0 out (Usage reported)") ||
					!strings.Contains(tab.body, "0 in, 0 out (Usage not fully reported)")) {
				t.Fatal("the AI tab did not distinguish reported zero from unavailable usage")
			}
			var ledgerCents, jobCents int64
			if err := d.app.Pool.QueryRow(`SELECT
				(SELECT COALESCE(SUM(cost_cents), 0) FROM ai_call_log WHERE file_id = $1),
				(SELECT COALESCE(SUM(cost_cents), 0) FROM doc_tender_jobs WHERE file_id = $1)`, file).Scan(&ledgerCents, &jobCents); err != nil || ledgerCents != jobCents {
				t.Fatalf("AI ledger spend %d, Doc Tender spend %d: %v", ledgerCents, jobCents, err)
			}
		})
	}
}
