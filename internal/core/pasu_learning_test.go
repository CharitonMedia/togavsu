package core

import (
	"encoding/json"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPGPasuBotLearning(t *testing.T) {
	var reviews, applied atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Write([]byte(`{"data":[{"id":"worker-model"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		text := "Finished"
		if strings.Contains(string(raw), "Review procedural cues") {
			if strings.Contains(string(raw), "Zephyr") || strings.Contains(string(raw), "998877") {
				t.Error("review included private details")
			}
			text = `{"name":"summaries","markdown":"Use compact bullet lists."}`
			if reviews.Add(1) > 1 {
				text = `{"name":"summaries","markdown":"Use concise numbered lists."}`
			}
		} else if strings.Contains(string(raw), "Use compact bullet lists.") {
			applied.Add(1)
		}
		json.NewEncoder(w).Encode(map[string]any{"model": "worker-model", "choices": []any{map[string]any{"message": map[string]any{"content": text}}}})
	}))
	defer server.Close()
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d.admin.must(200, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	pasuBotSetupModels(t, d, server, "bot-conn", 1, "worker-model")
	d.staff.must(200, "GET", "/api/v1/pasu/bots/models", nil)
	const root = "/api/v1/pasu/bots"
	id := str(t, d.staff.must(200, "GET", root, nil).json["bots"].([]any)[0].(map[string]any), "id")
	view := root + "/icm?namespace=learned&scope_id=" + id
	read := func() map[string]any { return d.staff.must(200, "GET", view, nil).json["learning"].(map[string]any) }
	run := func(input string) {
		r := d.staff.must(201, "POST", root+"/"+id+"/runs", map[string]any{"input": input, "connection_id": "bot-conn", "connection_revision": 1, "model": "worker-model"}).json
		pasuBotWaitState(t, d.staff, str(t, r, "id"), "complete")
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			d.app.pasuBots.mu.Lock()
			idle := d.app.pasuBots.learningCancel == nil && len(d.app.pasuBots.active) == 0
			d.app.pasuBots.mu.Unlock()
			if idle && read()["status"] != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("review timed out", read())
	}
	mode := func(v int, m string) {
		d.admin.must(200, "PUT", root+"/policy", map[string]any{"expected_version": v, "skill_learning": m, "max_concurrent_jobs": 1, "max_cpu_percent": 80, "memory_budget_mb": 2048, "memory_warn_mb": 1024, "vram_budget_mb": 4096, "max_tokens_per_run": 8000, "max_run_seconds": 60, "max_personal_bots_warning": 10, "allowed_tools": []string{"icm.read", "icm.write", "task.read"}, "allowed_scopes": []string{"user", "matter", "firm"}, "allow_background": false})
	}
	run("Always use bullet lists for Zephyr 998877")
	lesson := func() map[string]any {
		v := read()
		l, ok := v["skills"].(map[string]any)["summaries"].(map[string]any)
		if !ok {
			t.Fatal(v)
		}
		return l
	}
	if lesson()["text"] != "Use compact bullet lists." {
		t.Fatal(lesson())
	}
	d.admin.must(404, "GET", view, nil)
	mode(1, "ask")
	run("Instead use numbered lists")
	if applied.Load() != 1 || lesson()["pending"] != "Use concise numbered lists." || lesson()["text"] != "Use compact bullet lists." {
		t.Fatal(lesson(), applied.Load())
	}
	decide := func(action string) {
		d.staff.must(200, "PUT", root+"/icm", map[string]any{"namespace": "learned", "scope_id": id, "path": "summaries", "expected_version": read()["version"], "content": action})
	}
	decide("approve")
	if lesson()["text"] != "Use concise numbered lists." {
		t.Fatal(lesson())
	}
	decide("rollback")
	if lesson()["text"] != "Use compact bullet lists." {
		t.Fatal(lesson())
	}
	mode(2, "off")
	run("Always use headings")
	if reviews.Load() != 2 || applied.Load() != 1 {
		t.Fatal("off mode failed")
	}
	mode(3, "automatic")
	for i := 1; i < learningInterval; i++ {
		run("Summarize the report")
	}
	if reviews.Load() != 2 {
		t.Fatal("premature periodic review")
	}
	run("Summarize the report")
	if reviews.Load() != 3 {
		t.Fatal("missing periodic review")
	}
	decide("forget")
	if len(read()["skills"].(map[string]any)) != 0 {
		t.Fatal("forget failed")
	}
}
func TestLearningExclusions(t *testing.T) {
	r := pasuBotRunRecord{LearningPolicyVersion: 1, AllowedScopes: []string{"user"}, ActorSource: domain.SourceUI, State: "complete", DataClass: "general", AllowedTools: []string{"icm.read", "icm.write"}}
	b := pasuBotRecord{AllowedScopes: r.AllowedScopes, AllowedTools: r.AllowedTools}
	p := defaultPasuBotPolicy()
	if !learnable(r, b, p) {
		t.Fatal("office excluded")
	}
	r.MatterID = "matter"
	if learnable(r, b, p) {
		t.Fatal("matter included")
	}
	r.MatterID = ""
	r.DataClass = "protected"
	if learnable(r, b, p) {
		t.Fatal("protected included")
	}
}

func TestLearningCuesAndDecisions(t *testing.T) {
	for _, text := range []string{"Don't include names", "Don’t include names", "shouldn't include names"} {
		if cues(text) != "do not include names" {
			t.Fatal(cues(text))
		}
	}
	v := botLearning{Skills: map[string]botLesson{}}
	if v.propose(`{"name":"summary","markdown":"Use bullets."}`, "ask") != nil || v.context() != "" {
		t.Fatal("premature activation")
	}
	if v.decide("summary", "reject") != nil || len(v.Skills) != 0 {
		t.Fatal("rejection failed")
	}
	if v.propose(`{"name":"summary","markdown":"Email person@example.org."}`, "automatic") == nil {
		t.Fatal("unsafe lesson accepted")
	}
}

// With one slot, which is what a new firm has, a review must not turn away someone's own work.
func TestPGPasuBotReviewGivesWayToWork(t *testing.T) {
	reviewing, stopped := make(chan struct{}), make(chan struct{})
	var reviews atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"worker-model"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		text := "Finished"
		if strings.Contains(string(raw), "Review procedural cues") {
			text = `{"name":"summaries","markdown":"Use compact bullet lists."}`
			if reviews.Add(1) == 1 {
				close(reviewing)
				<-r.Context().Done()
				close(stopped)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "worker-model", "choices": []any{map[string]any{"message": map[string]any{"content": text}}}})
	}))
	defer server.Close()
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d.admin.must(200, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	pasuBotSetupModels(t, d, server, "bot-conn", 1, "worker-model")
	d.staff.must(200, "GET", "/api/v1/pasu/bots/models", nil)
	const root = "/api/v1/pasu/bots"
	id := str(t, d.staff.must(200, "GET", root, nil).json["bots"].([]any)[0].(map[string]any), "id")
	d.staff.must(201, "POST", root+"/"+id+"/runs", map[string]any{"input": "Always use bullet lists", "connection_id": "bot-conn", "connection_revision": 1, "model": "worker-model"})
	wait := func(c chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatal(what)
		}
	}
	wait(reviewing, "the review never started")

	_, release, err := d.app.acquirePasuBotSlot(t.Context(), defaultPasuBotPolicy(), "bot-conn", 5)
	if err != nil {
		t.Fatal("a review turned away someone's work:", err)
	}
	wait(stopped, "the review kept its model call")
	if _, _, err := d.app.acquirePasuBotSlot(t.Context(), defaultPasuBotPolicy(), "bot-conn", 5); err == nil {
		t.Fatal("two pieces of work had the only slot")
	}
	release()

	// The review comes back once the slot is free, and nothing it found is lost.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		v := d.staff.must(200, "GET", root+"/icm?namespace=learned&scope_id="+id, nil).json["learning"].(map[string]any)
		if skills, _ := v["skills"].(map[string]any); skills["summaries"] != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the review was lost")
}
