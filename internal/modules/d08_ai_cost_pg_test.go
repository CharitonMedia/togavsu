package modules_test

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// A module AI call must report the same cost it persisted, even if the price table
// changes between the log write and the response.
func TestPGModuleAICallCostSnapshot(t *testing.T) {
	e := newEnv(t)
	var keys []string
	provider := openAIStandIn(t, &keys)
	e.svc.AIBaseURLs = map[string]string{"openai": provider.URL}
	for k, v := range map[string]string{
		"ai.primary_provider": "openai", "ai.openai_api_key": "synthetic-openai-ai-key",
		"ai.primary_strong_model": "gpt-test-strong", "ai.primary_fast_model": "gpt-test-fast",
		"ai.timeout": "5s",
	} {
		if _, err := e.app.Settings.Set(e.ctx, k, v, e.admin); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
	}
	if _, err := e.app.Settings.Set(e.ctx, "ai.model_prices", `{"gpt-test-strong":{"input":1000000,"output":2000000}}`, e.admin); err != nil {
		t.Fatal(err)
	}
	e.rt.Handle("summarizer", http.NotFoundHandler())
	e.do("POST", "/api/v1/modules", e.build(moduleOnly(aiManifest)), e.as("admin")...)
	e.approveAll("summarizer")
	dep := e.rt.Last("summarizer")
	token := dep.Secrets["togavsu_api_token"]

	if _, err := e.app.Pool.ExecContext(e.ctx, `
CREATE OR REPLACE FUNCTION d08_flip_prices() RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = core, public
AS $$
BEGIN
  UPDATE settings SET value = '{}' WHERE key = 'ai.model_prices';
  RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS d08_flip_prices ON ai_call_log;
CREATE TRIGGER d08_flip_prices AFTER INSERT ON ai_call_log
FOR EACH ROW EXECUTE FUNCTION d08_flip_prices();`); err != nil {
		t.Fatal(err)
	}

	r := e.do("POST", "/api/v1/ai/calls", map[string]any{"task": "summaries", "input": map[string]any{"prompt": "Summarize the synthetic matter."}, "matter_id": string(e.open.ID)},
		"Authorization", "Bearer "+token, modules.ContextHeader, e.contextFor("staff", "summarizer", e.open.ID))
	if r.code != http.StatusCreated {
		t.Fatalf("module AI call: %d %s", r.code, r.body)
	}
	var logged int64
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT cost_cents FROM ai_call_log WHERE module_id = 'summarizer' ORDER BY created_at DESC LIMIT 1`).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if logged == 0 {
		t.Fatal("logged module call cost 0; the snapshot fixture did not price the call")
	}
	got, _ := r.json["cost_micro_usd"].(float64)
	if int64(got) != logged*10000 {
		t.Fatalf("response cost_micro_usd %v disagrees with persisted cost_cents %d", r.json["cost_micro_usd"], logged)
	}
	attempts, _ := r.json["attempts"].([]any)
	if len(attempts) == 0 {
		t.Fatalf("no attempts: %s", r.body)
	}
	last, _ := attempts[len(attempts)-1].(map[string]any)
	attemptCost, _ := last["cost_micro_usd"].(float64)
	if int64(attemptCost) != logged*10000 {
		t.Fatalf("attempt cost_micro_usd %v disagrees with persisted cost_cents %d", last["cost_micro_usd"], logged)
	}
}
