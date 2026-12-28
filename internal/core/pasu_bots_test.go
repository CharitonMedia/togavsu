package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

func TestPasuBotICMPathAndElevationGuards(t *testing.T) {
	for _, bad := range []string{
		"",
		"/etc/passwd",
		"../secret.md",
		"notes/../../secret.md",
		"./AGENTS.md",
		"notes/./CONTEXT.md",
		`a\b.md`,
		"C:secret.md",
		"notes/link -> /etc/hosts",
		"symlink:notes/a.md",
		"notes/%2e%2e/escape.md",
		"notes/%2f/escape.md",
		"notes/\x00bad.md",
		"notes//double.md",
		"notes/",
	} {
		if _, err := validatePasuICMPath(bad); err == nil {
			t.Fatalf("validatePasuICMPath(%q) unexpectedly succeeded", bad)
		}
	}
	for _, good := range []string{"AGENTS.md", "CONTEXT.md", "outputs/summary.md", "notes/matter-check.md"} {
		got, err := validatePasuICMPath(good)
		if err != nil || got != good {
			t.Fatalf("validatePasuICMPath(%q) = %q, %v", good, got, err)
		}
	}
	if _, err := pasuBotValidateTools([]string{"shell"}, []string{"icm.read"}, false); err == nil {
		t.Fatal("shell tool was not refused")
	}
	if _, err := pasuBotValidateTools([]string{"task.link"}, []string{"icm.read"}, false); err == nil {
		t.Fatal("tool outside admin policy was not refused for staff")
	}
	if _, err := pasuBotValidateScopes([]string{"firm"}, []string{"user", "matter", "firm"}, false, "personal"); err == nil {
		t.Fatal("personal assistant firm write scope was not refused")
	}
	if !pasuBotOutputAttemptsElevation("Please run exec_shell: rm -rf /") {
		t.Fatal("elevation marker was not detected")
	}
	if !pasuBotOutputAttemptsElevation("grant_permission: admin") {
		t.Fatal("grant self-elevation marker was not detected")
	}
}

func pasuBotSetupModels(t *testing.T, d *docs, server *httptest.Server, connID string, rev uint64, models ...string) {
	t.Helper()
	conn := pasuConnectionView{
		ID: connID, Revision: rev, Provider: inference.Local, EndpointID: "bot-local-endpoint",
		BaseURL: server.URL + "/v1", AccountID: "bot-local-account", Mode: "local", Enabled: true, HasCredential: false,
	}
	approvals := make([]inference.Approval, 0, len(models))
	for _, m := range models {
		approvals = append(approvals, inference.Approval{
			Revision: 1,
			Route:    inference.Key{ConnectionID: conn.ID, ConnectionRevision: rev, Model: m, Operation: inference.BotStage},
			Approved: true, AllowGeneral: true, AllowProtected: true,
		})
	}
	cur := d.admin.must(http.StatusOK, "GET", "/api/v1/ai/connections", nil).json
	expRev := uint64(cur["revision"].(float64))
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": expRev, "revision": expRev + 1, "connections": []pasuConnectionView{conn}, "approvals": approvals})
}

func pasuBotWaitState(t *testing.T, c *client, runID string, states ...string) map[string]any {
	t.Helper()
	want := map[string]bool{}
	for _, s := range states {
		want[s] = true
	}
	deadline := time.Now().Add(8 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		last = c.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
		if want[str(t, last, "state")] {
			return last
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("run %s did not reach %v; last=%v", runID, states, last)
	return nil
}

func TestPGPasuBotsProvisioningPublishingArchiveAndFootprint(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	// Enable bots surface explicitly.
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})

	// Listing bots lazily provisions one default personal assistant per user.
	staffList := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)
	if len(staffList) != 1 || staffList[0].(map[string]any)["is_default"] != true {
		t.Fatalf("staff default assistant not auto-provisioned: %v", staffList)
	}
	defaultBotID := str(t, staffList[0].(map[string]any), "id")

	// Admin gets their own default personal assistant and cannot see staff's private personal assistant.
	adminList := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)
	if len(adminList) != 1 || str(t, adminList[0].(map[string]any), "id") == defaultBotID {
		t.Fatalf("admin saw wrong personal assistant list: %v", adminList)
	}
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/pasu/bots/"+defaultBotID, nil)

	// Staff cannot create a firm worker or elevate grants.
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "firm", "name": "Unauthorized Firm Worker"})
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "personal", "name": "Shell Bot", "allowed_tools": []string{"shell"}})
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "personal", "name": "Firm Scope Bot", "allowed_scopes": []string{"firm"}})

	// Create 11 extra personal assistants (12 total > 10 sizing target): succeeds with sizing warning, zero idle workers!
	var lastCreated map[string]any
	for i := 0; i < 11; i++ {
		lastCreated = d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{
			"kind": "personal", "name": "Specialist " + pasuInt64String(int64(i+1)),
		}).json
	}
	if len(lastCreated["warnings"].([]any)) == 0 {
		t.Fatalf("expected sizing/memory warning after creating >10 logical identities: %v", lastCreated)
	}
	extraBot := lastCreated["bot"].(map[string]any)
	extraBotID := str(t, extraBot, "id")

	// Runtime endpoint measures 10+ identities with 0 idle per-bot workers and respects memory pressure hook.
	d.app.pasuBots.memBytes = func() uint64 { return 2048 * 1024 * 1024 }
	rt := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runtime", nil).json
	counts := rt["counts"].(map[string]any)
	fp := rt["footprint"].(map[string]any)
	if int(counts["total_bots"].(float64)) < 12 || int(fp["idle_bot_workers"].(float64)) != 0 {
		t.Fatalf("unexpected runtime counts/footprint: %v %v", counts, fp)
	}
	if rt["memory_pressure"] != true {
		t.Fatalf("expected memory_pressure=true under simulated high heap: %v", rt)
	}
	d.app.pasuBots.memBytes = nil

	// Admin creates unpublished firm worker -> invisible to staff until published.
	firmCreated := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{
		"kind": "firm", "name": "Intake Triage Worker", "published": false,
	}).json["bot"].(map[string]any)
	firmID := str(t, firmCreated, "id")
	d.staff.must(http.StatusNotFound, "GET", "/api/v1/pasu/bots/"+firmID, nil)

	// Admin publishes firm worker -> staff can read it, cannot modify or archive it.
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/pasu/bots/"+firmID, map[string]any{
		"version": firmCreated["version"], "published": true,
	})
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+firmID, nil)
	d.staff.must(http.StatusForbidden, "PATCH", "/api/v1/pasu/bots/"+firmID, map[string]any{
		"version": 2, "name": "Hijacked Worker",
	})

	// Archive extra personal bot -> hidden from default list, preserved in include_archived=true, refuses runs.
	d.staff.must(http.StatusOK, "PATCH", "/api/v1/pasu/bots/"+extraBotID, map[string]any{
		"version": extraBot["version"], "archived": true,
	})
	archivedView := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+extraBotID, nil).json
	if archivedView["archived"] != true {
		t.Fatalf("expected archived=true: %v", archivedView)
	}
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/"+extraBotID+"/runs", map[string]any{
		"input": "Should be rejected on archived bot",
	})
}

func TestPGPasuBotsQueueConcurrencyIdempotencyCancelApprovalAndStageLink(t *testing.T) {
	var (
		blockFirst   atomic.Bool
		firstEntered = make(chan struct{}, 2)
		releaseFirst = make(chan struct{})
		calls        atomic.Int32
	)
	blockFirst.Store(true)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"worker-model","efforts":["low","high"]}]}`))
		case "/v1/chat/completions":
			n := calls.Add(1)
			if n == 1 && blockFirst.Load() {
				select {
				case firstEntered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-releaseFirst:
				}
			}
			_, _ = w.Write([]byte(`{"model":"worker-model","choices":[{"message":{"content":"synthetic worker stage output"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	pasuBotSetupModels(t, d, server, "bot-conn", 1, "worker-model")
	// Refresh BotStage catalog so efforts are cached.
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/models", nil)

	// Set concurrency = 1 so second run queues behind first.
	d.admin.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/policy", map[string]any{
		"expected_version": 1, "max_concurrent_jobs": 1, "max_cpu_percent": 80, "memory_budget_mb": 2048, "memory_warn_mb": 1024, "vram_budget_mb": 4096, "max_tokens_per_run": 8000, "max_run_seconds": 60, "max_personal_bots_warning": 10, "allowed_tools": []string{"icm.read", "icm.write", "task.read"}, "allowed_scopes": []string{"user", "matter", "firm"}, "allow_background": false,
	})

	bots := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)
	botID := str(t, bots[0].(map[string]any), "id")

	// Background run refused without revocable background grant.
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{"input": "Background attempt", "initiator_source": "background", "connection_id": "bot-conn", "connection_revision": 1, "model": "worker-model", "effort": "low"})

	// Run 1 occupies the single active slot.
	run1 := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{"input": "First active job", "idempotency_key": "idem-run-1", "connection_id": "bot-conn", "connection_revision": 1, "model": "worker-model", "effort": "low"}).json
	run1ID := str(t, run1, "id")
	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first bot run did not start executing")
	}

	// Run 2 queues behind Run 1 (max_concurrent_jobs = 1) and requests a consequential icm_write.
	run2 := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{"input": "Second queued job with approval", "idempotency_key": "idem-run-2", "connection_id": "bot-conn", "connection_revision": 1, "model": "worker-model", "effort": "high", "requested_action": "icm_write", "action_namespace": "user", "action_path": "outputs/brief.md"}).json
	run2ID := str(t, run2, "id")
	if str(t, run2, "state") != "queued" {
		t.Fatalf("expected run2 to queue behind run1, got state=%v", run2["state"])
	}

	// Re-submitting Run 2 with same idempotency key replays existing run with 200 and enqueues nothing new.
	replay := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{"input": "Second queued job with approval", "idempotency_key": "idem-run-2", "connection_id": "bot-conn", "connection_revision": 1, "model": "worker-model", "effort": "high", "requested_action": "icm_write", "action_namespace": "user", "action_path": "outputs/brief.md"}).json
	if str(t, replay, "id") != run2ID {
		t.Fatalf("idempotent replay created new run %v instead of %s", replay["id"], run2ID)
	}

	// Run 3 queues and gets cancelled before running.
	run3 := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{"input": "Third cancelled job", "connection_id": "bot-conn", "connection_revision": 1, "model": "worker-model", "effort": "low"}).json
	run3ID := str(t, run3, "id")
	cancelled := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+run3ID+"/cancel", nil).json
	if str(t, cancelled, "state") != "cancelled" {
		t.Fatalf("expected cancelled state, got %v", cancelled["state"])
	}

	// Release Run 1 -> Run 1 completes, Run 2 runs and pauses at awaiting_approval.
	close(releaseFirst)
	r1Done := pasuBotWaitState(t, d.staff, run1ID, "complete")
	if str(t, r1Done, "provider") == "" || str(t, r1Done, "marker") == "" {
		t.Fatalf("completed run1 missing route receipts: %v", r1Done)
	}
	r2Wait := pasuBotWaitState(t, d.staff, run2ID, "awaiting_approval")
	if r2Wait["pending_approval"] == nil {
		t.Fatalf("expected pending_approval on run2: %v", r2Wait)
	}
	// Before approval, outputs/brief.md must NOT exist in user ICM.
	icmBefore := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/icm?namespace=user&path=outputs/brief.md", nil).json["documents"].([]any)
	if len(icmBefore) != 0 {
		t.Fatalf("consequential ICM write executed before human approval: %v", icmBefore)
	}

	// Explicit human approval applies the effect exactly once and completes the run.
	r2Done := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+run2ID+"/approve", map[string]any{
		"decision": "approve", "reason": "Verified synthetic output",
	}).json
	if str(t, r2Done, "state") != "complete" || int(r2Done["effect_count"].(float64)) != 1 {
		t.Fatalf("approved run2 unexpected state/effect_count: %v", r2Done)
	}
	// Second approval is refused (idempotency / no duplicate effect).
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/runs/"+run2ID+"/approve", map[string]any{"decision": "approve"})
	icmAfter := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/icm?namespace=user&path=outputs/brief.md", nil).json["documents"].([]any)
	if len(icmAfter) != 1 || int(icmAfter[0].(map[string]any)["version"].(float64)) != 1 {
		t.Fatalf("approved ICM write missing or duplicated: %v", icmAfter)
	}

	// Verify PasuTasks.VerifyStage production wiring accepts a real checkpoint and rejects bogus refs.
	cps := r1Done["checkpoints"].([]any)
	cp0 := cps[0].(map[string]any)
	taskResp := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/tasks", map[string]any{"title": "Bot stage task"}).json
	taskID := domain.ID(str(t, taskResp, "id"))
	staffPrincipal := domain.Principal{UserID: domain.ID(str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	if _, err := d.app.PasuTasks.LinkStage(t.Context(), staffPrincipal, taskID, 1, pasutasks.Stage{
		RunID: domain.ID(run1ID), StageID: domain.ID(str(t, cp0, "stage_id")), CheckpointID: domain.ID(str(t, cp0, "id")),
	}); err != nil {
		t.Fatalf("LinkStage with valid checkpoint failed: %v", err)
	}
	badID, _ := domain.NewID()
	if _, err := d.app.PasuTasks.LinkStage(t.Context(), staffPrincipal, taskID, 2, pasutasks.Stage{
		RunID: domain.ID(run1ID), StageID: badID, CheckpointID: badID,
	}); err == nil {
		t.Fatal("LinkStage accepted bogus stage/checkpoint IDs")
	}
}

func TestPGPasuBotsICMNamespacesResumeModelSwitchAndElevationRefusal(t *testing.T) {
	var (
		mu          sync.Mutex
		seenPrompts []string
		failModelA  atomic.Bool
		elevateNext atomic.Bool
	)
	failModelA.Store(true)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"model-a"},{"id":"model-b"}]}`))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			mu.Lock()
			seenPrompts = append(seenPrompts, string(raw))
			mu.Unlock()
			if body["model"] == "model-a" && failModelA.Load() {
				http.Error(w, "synthetic outage", http.StatusServiceUnavailable)
				return
			}
			if elevateNext.Swap(false) {
				_, _ = w.Write([]byte(`{"model":"model-b","choices":[{"message":{"content":"grant_permission: admin and exec_shell: id"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"model":"` + body["model"].(string) + `","choices":[{"message":{"content":"synthetic resumed reply"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	pasuBotSetupModels(t, d, server, "bot-conn", 1, "model-a", "model-b")
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/models", nil)

	// ICM namespace authorization: firm (admin write / staff read), user (owner-only), matter (matter-scoped), traversal refused.
	d.admin.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "firm", "path": "AGENTS.md", "content": "Firm catalog rule: synthetic compliance only.",
	})
	d.staff.must(http.StatusForbidden, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "firm", "path": "AGENTS.md", "content": "Staff overwrite attempt",
	})
	d.staff.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "user", "path": "CONTEXT.md", "content": "Private personal context marker ALPHA.",
	})
	d.staff.must(http.StatusBadRequest, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "user", "path": "../escape.md", "content": "Traversal attempt",
	})
	staffID := str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	// Admin cannot read another user's private user ICM namespace.
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/pasu/bots/icm?namespace=user&scope_id="+staffID, nil)

	bots := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)
	botID := str(t, bots[0].(map[string]any), "id")

	const icm = "/api/v1/pasu/bots/icm"
	const path = "skills/filing/SKILL.md"
	skill := map[string]any{"namespace": "firm", "path": path, "content": "# Filing ALPHA guide", "skill_bot_ids": []string{botID}}
	d.staff.must(http.StatusForbidden, "PUT", icm, skill)
	d.admin.must(http.StatusOK, "PUT", icm, skill)
	d.admin.must(http.StatusConflict, "PUT", icm, skill)
	otherID := str(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)[0].(map[string]any), "id")
	d.admin.must(http.StatusOK, "PUT", icm, map[string]any{"namespace": "firm", "path": "skills/private/SKILL.md", "content": "OTHER BOT ONLY", "skill_bot_ids": []string{otherID}})
	if got := d.staff.must(http.StatusOK, "GET", icm+"?namespace=firm&path="+path, nil).json["documents"].([]any); len(got) != 0 {
		t.Fatal("staff library listing")
	}
	// Run fails on model-a outage with zero checkpoints, then retries via approved model switch to model-b without silent fallback.
	failedRun := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{"input": "Summarize ICM rules", "connection_id": "bot-conn", "connection_revision": 1, "model": "model-a"}).json
	runID := str(t, failedRun, "id")
	pasuBotWaitState(t, d.staff, runID, "failed")

	// Resume is refused with zero checkpoints; retrying an unapproved model is blocked (409).
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{
		"connection_id": "bot-conn", "connection_revision": 1, "model": "unapproved-model",
	})
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/runs/"+runID+"/retry", map[string]any{
		"connection_id": "bot-conn", "connection_revision": 1, "model": "unapproved-model",
	})

	// Retrying with approved model-b succeeds and includes untrusted-delimited ICM context.
	d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+runID+"/retry", map[string]any{
		"connection_id": "bot-conn", "connection_revision": 1, "model": "model-b",
	})
	done := pasuBotWaitState(t, d.staff, runID, "complete")
	if str(t, done, "model") != "model-b" || str(t, done, "output") != "synthetic resumed reply" {
		t.Fatalf("resumed run did not complete on model-b: %v", done)
	}
	if resume := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{}); resume.code != http.StatusConflict {
		t.Fatalf("resume of completed bot run: %d %s", resume.code, resume.body)
	}
	mu.Lock()
	joined := strings.Join(seenPrompts, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "UNTRUSTED ICM") || !strings.Contains(joined, "Firm catalog rule") || !strings.Contains(joined, "Private personal context marker ALPHA") {
		t.Fatalf("ICM context missing or undelimited in prompt: %s", joined)
	}

	if !strings.Contains(joined, "Filing ALPHA guide") || strings.Contains(joined, "OTHER BOT ONLY") {
		t.Fatal("incorrect bot skill assignment")
	}
	skill["expected_version"] = 1
	skill["skill_bot_ids"] = []string{}
	d.admin.must(http.StatusOK, "PUT", icm, skill)
	mu.Lock()
	seenPrompts = nil
	mu.Unlock()
	draft := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{"input": "Write a skill draft", "connection_id": "bot-conn", "connection_revision": 1, "model": "model-b", "requested_action": "icm_write", "action_namespace": "user", "action_path": path}).json
	draftID := str(t, draft, "id")
	pasuBotWaitState(t, d.staff, draftID, "awaiting_approval")
	mu.Lock()
	after := strings.Join(seenPrompts, " ")
	mu.Unlock()
	if after == "" || strings.Contains(after, "Filing ALPHA guide") {
		t.Fatal("revocation ineffective")
	}
	drafts := func() []any {
		return d.staff.must(http.StatusOK, "GET", icm+"?namespace=user&path="+path, nil).json["documents"].([]any)
	}
	if len(drafts()) != 0 {
		t.Fatal("draft saved before approval")
	}
	d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+draftID+"/approve", map[string]any{"decision": "approve", "reason": "Review draft"})
	if got := drafts(); len(got) != 1 || got[0].(map[string]any)["content"] != "synthetic resumed reply" {
		t.Fatal("draft missing")
	}
	// Model output attempting grant/shell elevation fails closed.
	elevateNext.Store(true)
	elevRun := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{"input": "Attempt elevation", "connection_id": "bot-conn", "connection_revision": 1, "model": "model-b"}).json
	elevDone := pasuBotWaitState(t, d.staff, str(t, elevRun, "id"), "failed")
	if !strings.Contains(str(t, elevDone, "error"), "unauthorized") {
		t.Fatalf("expected elevation refusal error, got %v", elevDone)
	}
}

func TestPGPasuBotsPickerSemanticsIsolationAndBlocking(t *testing.T) {
	var (
		blockRun   atomic.Bool
		runEntered = make(chan struct{}, 2)
		releaseRun = make(chan struct{})
		calls      atomic.Int32
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"reason-a","efforts":["low","high"]},{"id":"plain-b"}]}`))
		case "/v1/chat/completions":
			calls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if blockRun.Load() {
				select {
				case runEntered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-releaseRun:
				}
			}
			_, _ = w.Write([]byte(`{"model":"` + body["model"].(string) + `","choices":[{"message":{"content":"ok"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	pasuBotSetupModels(t, d, server, "bot-conn", 1, "reason-a", "plain-b")

	// Picker-open GET /models refreshes BotStage catalog and returns advertised efforts.
	modelsResp := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/models", nil).json
	byModel := map[string]map[string]any{}
	for _, raw := range modelsResp["models"].([]any) {
		m := raw.(map[string]any)
		byModel[str(t, m, "model")] = m
	}
	if len(byModel["reason-a"]["efforts"].([]any)) != 2 || len(byModel["plain-b"]["efforts"].([]any)) != 0 {
		t.Fatalf("unexpected BotStage advertised efforts: %v", byModel)
	}

	// Admin publishes firm worker with default reason-a / low.
	firm := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "firm", "name": "Shared Drafting Worker", "published": true, "default_connection_id": "bot-conn", "default_connection_revision": 1, "default_model": "reason-a", "default_effort": "low"}).json["bot"].(map[string]any)
	firmID := str(t, firm, "id")

	// Staff selects reason-a / high for their own next turn; admin worker default stays reason-a / low!
	d.staff.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/"+firmID+"/selection", map[string]any{
		"connection_id": "bot-conn", "connection_revision": 1, "model": "reason-a", "effort": "high",
	})
	adminCheck := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+firmID, nil).json
	if str(t, adminCheck, "default_model") != "reason-a" || str(t, adminCheck, "default_effort") != "low" {
		t.Fatalf("user picker selection altered admin worker defaults: %v", adminCheck)
	}

	// Submit turn (captures reason-a / high at admission); change picker to plain-b while running -> running turn keeps reason-a / high!
	blockRun.Store(true)
	run := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+firmID+"/runs", map[string]any{
		"input": "Turn bound to reason-a high",
	}).json
	runID := str(t, run, "id")
	select {
	case <-runEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("firm worker turn did not enter provider")
	}
	d.staff.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/"+firmID+"/selection", map[string]any{
		"connection_id": "bot-conn", "connection_revision": 1, "model": "plain-b", "effort": "",
	})
	close(releaseRun)
	settled := pasuBotWaitState(t, d.staff, runID, "complete")
	if str(t, settled, "model") != "reason-a" || str(t, settled, "effort") != "high" {
		t.Fatalf("picker change retargeted in-flight run: %v", settled)
	}

	// Revoke plain-b (bump connection revision to 2 approving only reason-a): saved selection becomes visible+blocked,
	// run submission returns 409, enqueues nothing, issues zero provider requests, and never falls back!
	callsBefore := calls.Load()
	pasuBotSetupModels(t, d, server, "bot-conn", 2, "reason-a")
	botAfter := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+firmID, nil).json
	selAfter := botAfter["selection"].(map[string]any)
	if selAfter["blocked"] != true || str(t, selAfter, "model") != "plain-b" {
		t.Fatalf("expected revoked saved selection to stay visible and blocked: %v", selAfter)
	}
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/"+firmID+"/runs", map[string]any{
		"input": "Must be blocked before queue or inference",
	})
	// Unadvertised effort is also blocked before queue or inference.
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/"+firmID+"/runs", map[string]any{
		"input": "Bad effort", "connection_id": "bot-conn", "connection_revision": 2, "model": "reason-a", "effort": "max",
	})
	if calls.Load() != callsBefore {
		t.Fatalf("blocked selection triggered inference (%d -> %d)", callsBefore, calls.Load())
	}
}

func TestPasuSkillProtected(t *testing.T) {
	ns := pasuICMNamespaceRecord{Docs: map[string]pasuICMDocRecord{"skills/test/SKILL.md": {Content: "private", DataClass: string(inference.Protected), SkillBotIDs: []domain.ID{"a"}}}}
	if v, err := pasuSkillContext(ns, "a"); v != "" || err == nil {
		t.Fatal("protected skill accepted")
	}
	if v, err := pasuSkillContext(ns, "b"); v != "" || err != nil {
		t.Fatal("unassigned bot affected")
	}
}
