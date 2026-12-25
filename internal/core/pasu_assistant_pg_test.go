package core

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// pasu_assistant_pg_test.go is the PASU-08 running-core case: one bounded office
// objective becomes a reviewable scoped plan (P08-01), its specialist stages run
// through already approved bot-stage routes with pause/resume and versioned
// artifacts (P08-02), and the boundaries hold — scope denials, fenced effects,
// duplicate refusal and the bots switch (P08-03).

const (
	pasuAssistantModelA = "assistant-draft@2026-01-01"
	pasuAssistantModelB = "assistant-draft@2026-02-01"
)

// pasuAssistantFixture is one running core with a matter, a pinned text input and
// a fake local inference provider whose two bot-stage routes are approved in the
// Pasu registry with protected-capable attested evidence.
type pasuAssistantFixture struct {
	d           *docs
	matterID    string
	fileID      string
	versionID   string
	connID      string
	providerURL string
	provider    *atomic.Int32
	lastBody    *atomic.Value
}

// pasuAssistantSetup installs the registry and pins the input file. The fake
// provider's answer varies per call so a second attempt writes a NEW version and
// the first artifact's content stays downloadable.
func pasuAssistantSetup(t *testing.T) *pasuAssistantFixture {
	t.Helper()
	var calls atomic.Int32
	var lastBody atomic.Value
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			// The assistant never discovers; the projection stays unknown.
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		lastBody.Store(string(raw))
		n := calls.Add(1)
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"Synthetic assistant answer %d for the pinned stage."}}]}`, n)
	}))
	t.Cleanup(provider.Close)
	d := newDocs(t, pasuTestTrust(provider))
	matter, _ := d.matter("Pasu assistant fixture", "avery@firm.example", nil)
	file := d.upload(d.admin, matter, "assistant-input.txt", "text/plain",
		[]byte("Q1 results were filed on March 3. The hearing is set for April 14."), nil)
	f := &pasuAssistantFixture{
		d: d, matterID: matter, fileID: str(t, file, "id"), versionID: str(t, file, "current_version_id"),
		connID: "assistant-conn", providerURL: provider.URL + "/v1", provider: &calls, lastBody: &lastBody,
	}
	f.installRegistry(t)
	return f
}

// installRegistry records one local connection and approves both assistant
// models for protected bot-stage work, with attested private-processing evidence.
func (f *pasuAssistantFixture) installRegistry(t *testing.T) {
	t.Helper()
	d := f.d
	now := d.app.now().UTC()
	c := pasuConnectionView{ID: f.connID, Revision: 1, Provider: inference.Local,
		EndpointID: "assistant-endpoint", BaseURL: f.providerURL, AccountID: "assistant-account",
		Mode: "local", Enabled: true, HasCredential: true}
	approvals := make([]inference.Approval, 0, 2)
	for _, model := range []string{pasuAssistantModelA, pasuAssistantModelB} {
		k := inference.Key{ConnectionID: c.ID, ConnectionRevision: 1, Model: model, Operation: inference.BotStage}
		approvals = append(approvals, inference.Approval{Route: k, Revision: 1, Approved: true, AllowProtected: true,
			Evidence: &inference.Evidence{Route: k, EndpointID: c.EndpointID, AccountID: c.AccountID, Revision: 1,
				ReferenceID: "assistant-reference", EffectiveAt: now.Add(-time.Hour), ExpiresAt: now.Add(24 * time.Hour),
				Conditions: inference.Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"}}})
	}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{
		"expected_revision": 1, "revision": 2, "connections": []pasuConnectionView{c},
		"approvals": approvals, "credentials": map[string]string{c.ID: "synthetic-assistant-key"},
	})
}

// pasuAssistantPropose proposes a two-stage plan: a summary of the pinned input,
// then a draft that depends on it.
func pasuAssistantPropose(t *testing.T, f *pasuAssistantFixture) map[string]any {
	t.Helper()
	r := f.d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"matter_id":        f.matterID,
		"objective":        "Summarize the filing record and draft the hearing notice.",
		"title":            "Assistant filing objective",
		"input_file_id":    f.fileID,
		"input_version_id": f.versionID,
		"stages": []map[string]any{
			{"kind": "document_summary", "title": "Summary", "instructions": "Summarize the filing record.", "output_name": "summary.md", "review_required": true},
			{"kind": "draft", "title": "Draft", "instructions": "Draft the hearing notice.", "output_name": "notice.md", "depends_on": []int{1}},
		},
	})
	return r.json
}

// pasuAssistantAccept decides the plan once.
func pasuAssistantAccept(t *testing.T, f *pasuAssistantFixture, plan map[string]any) map[string]any {
	t.Helper()
	return f.d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/plans/"+str(t, plan, "id")+"/decision",
		map[string]any{"version": num(t, plan, "version"), "decision": "accept"}).json
}

// pasuAssistantStart opens the plan's single run.
func pasuAssistantStart(t *testing.T, f *pasuAssistantFixture, plan map[string]any) map[string]any {
	t.Helper()
	return f.d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans/"+str(t, plan, "id")+"/runs",
		map[string]any{}).json
}

// pasuAssistantExecute fences one stage attempt through the named route.
func pasuAssistantExecute(t *testing.T, f *pasuAssistantFixture, c *client, stageID, model string) resp {
	t.Helper()
	return c.do("POST", "/api/v1/pasu/assistant/stages/"+stageID+"/execute", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": model,
	})
}

// TestPGPasuAssistantPlanLifecycle is P08-01: a staff member proposes a bounded
// objective, edits the proposal once, accepts once, sees exactly one Kanban task
// per assignment stage, starts exactly one run and watches stage progress.
func TestPGPasuAssistantPlanLifecycle(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d

	plan := pasuAssistantPropose(t, f)
	planID := str(t, plan, "id")
	if plan["state"] != "proposed" || num(t, plan, "version") != 1 {
		t.Fatalf("proposed plan: %v", plan)
	}
	stages, _ := plan["stages"].([]any)
	if len(stages) != 2 {
		t.Fatalf("stages: %v", plan["stages"])
	}

	// One edit replaces the stage list and bumps the optimistic version.
	edited := d.admin.must(http.StatusOK, "PATCH", "/api/v1/pasu/assistant/plans/"+planID, map[string]any{
		"version": 1,
		"title":   "Assistant filing objective (edited)",
		"stages": []map[string]any{
			{"kind": "document_summary", "title": "Summary", "instructions": "Summarize the filing record.", "output_name": "summary.md", "review_required": true},
			{"kind": "draft", "title": "Draft", "instructions": "Draft the hearing notice.", "output_name": "notice.md", "depends_on": []int{1}},
			{"kind": "scheduling_proposal", "title": "Schedule", "instructions": "Propose a hearing calendar.", "output_name": "schedule.md", "depends_on": []int{1, 2}},
		},
	}).json
	if num(t, edited, "version") != 2 {
		t.Fatalf("edited version: %v", edited["version"])
	}

	// A stale edit conflicts.
	stale := d.admin.do("PATCH", "/api/v1/pasu/assistant/plans/"+planID, map[string]any{
		"version": 1, "stages": []map[string]any{{"kind": "draft", "title": "t", "instructions": "i"}},
	})
	if stale.code != http.StatusConflict || stale.json["message"] != "plan changed; read the current version and retry" {
		t.Fatalf("stale edit: %d %s", stale.code, stale.body)
	}

	// The one decision accepts; each assignment stage gains one Kanban task.
	decided := pasuAssistantAccept(t, f, edited)
	if decided["state"] != "accepted" {
		t.Fatalf("decided: %v", decided)
	}
	decidedStages, _ := decided["stages"].([]any)
	linked := 0
	for _, item := range decidedStages {
		st := item.(map[string]any)
		taskID, _ := st["task_id"].(string)
		if taskID == "" {
			t.Fatalf("accepted stage without a task: %v", st)
		}
		linked++
		task := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/tasks/"+taskID, nil).json
		if task["matter_id"] != f.matterID || task["state"] != "open" || task["lane"] != "todo" {
			t.Fatalf("linked task is not on the board: %v", task)
		}
		if str(t, task, "title") != str(t, st, "title") {
			t.Fatalf("task title %q does not match stage %q", task["title"], st["title"])
		}
	}
	if linked != 3 {
		t.Fatalf("linked tasks: %d", linked)
	}

	// A second decision is refused, and a decided plan cannot be edited.
	again := d.admin.do("POST", "/api/v1/pasu/assistant/plans/"+planID+"/decision",
		map[string]any{"version": num(t, decided, "version"), "decision": "accept"})
	if again.code != http.StatusConflict || again.json["message"] != "this plan was already decided" {
		t.Fatalf("second decision: %d %s", again.code, again.body)
	}
	editedAgain := d.admin.do("PATCH", "/api/v1/pasu/assistant/plans/"+planID, map[string]any{
		"version": num(t, decided, "version"), "stages": []map[string]any{{"kind": "draft", "title": "t", "instructions": "i"}},
	})
	if editedAgain.code != http.StatusConflict || editedAgain.json["message"] != "a decided plan cannot be edited" {
		t.Fatalf("edit after decision: %d %s", editedAgain.code, editedAgain.body)
	}

	// Exactly one run opens; a second start conflicts.
	run := pasuAssistantStart(t, f, decided)
	runID := str(t, run, "id")
	duplicate := d.admin.do("POST", "/api/v1/pasu/assistant/plans/"+planID+"/runs", map[string]any{})
	if duplicate.code != http.StatusConflict || duplicate.json["message"] != "this plan already has a run" {
		t.Fatalf("duplicate run: %d %s", duplicate.code, duplicate.body)
	}

	// Progress is visible through the run and through the plan's linked run.
	view := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if view["state"] != "in_progress" || view["plan_id"] != planID {
		t.Fatalf("run view: %v", view)
	}
	if len(view["stages"].([]any)) != 3 {
		t.Fatalf("run stages: %v", view["stages"])
	}
	planWithRun := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans/"+planID, nil).json
	if planWithRun["run"] == nil {
		t.Fatal("plan does not link its run")
	}

	// A stage with an unfinished dependency cannot run yet: pick the draft
	// stage (position 2) from the plan's stages.
	draftStage := ""
	for _, item := range decidedStages {
		st := item.(map[string]any)
		if st["position"] == float64(2) {
			draftStage = str(t, st, "id")
		}
	}
	blocked := pasuAssistantExecute(t, f, d.admin, draftStage, pasuAssistantModelA)
	if blocked.code != http.StatusConflict || blocked.json["message"] != "a dependency stage is not finished" {
		t.Fatalf("dependency fence: %d %s", blocked.code, blocked.body)
	}

	// The audit ledger carries the plan's creation, edit and decision with the
	// deciding actor attributed.
	if n := d.count(`SELECT count(*) FROM audit_log WHERE entity='pasu_assistant_plan' AND entity_id=$1`, planID); n != 3 {
		t.Fatalf("plan audit rows: %d", n)
	}
	if n := d.count(`SELECT count(*) FROM audit_log WHERE entity='pasu_assistant_plan' AND entity_id=$1 AND actor_id=$2`, planID, d.adminID); n != 3 {
		t.Fatalf("plan audit rows without the deciding actor: %d", n)
	}
	if n := d.count(`SELECT count(*) FROM audit_log WHERE entity='pasu_assistant_run' AND entity_id=$1`, runID); n != 1 {
		t.Fatalf("run audit rows: %d", n)
	}
}

// TestPGPasuAssistantPlanValidation covers the bounded planner's refusals: an
// office plan without a matter is allowed, but empty objectives, unknown kinds,
// forward dependencies and closed matters are refused.
func TestPGPasuAssistantPlanValidation(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d

	// A matterless office plan is general data and needs no matter.
	matterless := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"objective": "Draft a generic office memo about the filing calendar.",
		"stages":    []map[string]any{{"kind": "draft", "title": "Memo", "instructions": "Write the memo.", "output_name": "memo.md"}},
	}).json
	if matterless["matter_id"] != nil {
		t.Fatalf("matterless plan: %v", matterless)
	}

	// An objective without keywords, pins or a stage list is refused.
	empty := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{"objective": "hello"})
	if empty.code != http.StatusBadRequest || empty.json["message"] != "describe the work, pin an input file, or provide the stage list" {
		t.Fatalf("empty objective: %d %s", empty.code, empty.body)
	}

	// An unknown stage kind is refused.
	badKind := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"objective": "Draft an office note.",
		"matter_id": f.matterID,
		"stages":    []map[string]any{{"kind": "teleport", "title": "t", "instructions": "i"}},
	})
	if badKind.code != http.StatusBadRequest || badKind.json["message"] != "a stage kind is document_summary, scheduling_proposal or draft" {
		t.Fatalf("bad kind: %d %s", badKind.code, badKind.body)
	}

	// A forward or duplicated dependency is refused.
	badDep := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"objective": "Draft two office notes in order.",
		"matter_id": f.matterID,
		"stages": []map[string]any{
			{"kind": "draft", "title": "a", "instructions": "i", "depends_on": []int{2}},
			{"kind": "draft", "title": "b", "instructions": "i"},
		},
	})
	if badDep.code != http.StatusBadRequest || badDep.json["message"] != "a dependency names an earlier stage position only, without duplicates" {
		t.Fatalf("bad dependency: %d %s", badDep.code, badDep.body)
	}

	// More than six stages are refused.
	tooMany := map[string]any{"objective": "Draft seven small office notes.", "matter_id": f.matterID, "stages": []map[string]any{}}
	for i := 0; i < 7; i++ {
		tooMany["stages"] = append(tooMany["stages"].([]map[string]any), map[string]any{"kind": "draft", "title": "t", "instructions": "i"})
	}
	over := d.admin.do("POST", "/api/v1/pasu/assistant/plans", tooMany)
	if over.code != http.StatusBadRequest || over.json["message"] != "provide 1 to 6 stages" {
		t.Fatalf("stage count: %d %s", over.code, over.body)
	}

	// A closed (archived) matter is refused for new plans.
	archived, _ := d.matter("Archived assistant matter", "", nil)
	d.admin.must(http.StatusOK, "POST", "/api/v1/matters/"+archived+"/archive", nil)
	closed := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"objective": "Draft an office note for the archived matter.",
		"matter_id": archived,
		"stages":    []map[string]any{{"kind": "draft", "title": "t", "instructions": "i"}},
	})
	if closed.code != http.StatusBadRequest || closed.json["message"] != "Choose a matter available for new tasks." {
		t.Fatalf("closed matter: %d %s", closed.code, closed.body)
	}
}

// TestPGPasuAssistantStageExecutionPauseResume is P08-02: a fresh authorized
// worker orients from the checkpoint and the approved routes, executes the stage,
// pauses on an unapproved model, resumes with another approved model, survives a
// review rejection with a corrected attempt, and the first artifact's version is
// preserved rather than overwritten.
func TestPGPasuAssistantStageExecutionPauseResume(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d

	// One review-required stage keeps the run's completion arithmetic simple:
	// the run completes exactly when its only stage leaves review.
	plan := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"matter_id":        f.matterID,
		"objective":        "Summarize the filing record for the hearing notice.",
		"input_file_id":    f.fileID,
		"input_version_id": f.versionID,
		"stages": []map[string]any{
			{"kind": "document_summary", "title": "Summary", "instructions": "Summarize the filing record.", "output_name": "summary.md", "review_required": true},
		},
	}).json
	decided := pasuAssistantAccept(t, f, plan)
	run := pasuAssistantStart(t, f, decided)
	runID := str(t, run, "id")
	summaryStage := ""
	for _, item := range decided["stages"].([]any) {
		st := item.(map[string]any)
		if st["position"] == float64(1) {
			summaryStage = str(t, st, "id")
			if str(t, st, "input_file_id") != f.fileID || str(t, st, "input_version_id") != f.versionID {
				t.Fatalf("pinned input lost on explicit stage: %v", st)
			}
		}
	}

	// Orientation shows the stage contract, the empty attempt history and the
	// two approved routes for this plan's data class.
	orient := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID+"/stages/"+summaryStage+"/orientation", nil).json
	if orient["plan_id"] != str(t, plan, "id") || orient["data_class"] != "protected" {
		t.Fatalf("orientation: %v", orient)
	}
	models, _ := orient["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("approved models: %v", orient["models"])
	}
	if len(orient["checkpoints"].([]any)) != 0 {
		t.Fatalf("checkpoints before any attempt: %v", orient["checkpoints"])
	}

	// An unapproved model pauses the run before any effect.
	denied := pasuAssistantExecute(t, f, d.admin, summaryStage, "unapproved-model@2026-01-01")
	if denied.code != http.StatusForbidden || denied.json["message"] != "this model is not an approved route for this plan" {
		t.Fatalf("unapproved model: %d %s", denied.code, denied.body)
	}
	paused := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if paused["state"] != "paused" || paused["pause_reason"] != "model_not_approved" {
		t.Fatalf("paused run: %v", paused)
	}

	// Resuming with an approved model works; the review-required stage lands in
	// review with one versioned artifact.
	executed := pasuAssistantExecute(t, f, d.admin, summaryStage, pasuAssistantModelA)
	if executed.code != http.StatusOK {
		t.Fatalf("execute: %d %s", executed.code, executed.body)
	}
	if executed.json["state"] != "review" || executed.json["attempt"] != float64(2) {
		t.Fatalf("executed stage: %v", executed.json)
	}
	if got, _ := f.lastBody.Load().(string); !strings.Contains(got, "Q1 results were filed on March 3.") {
		t.Fatalf("specialist dispatch omitted pinned document content: %q", got)
	}
	artifact, _ := executed.json["artifact"].(map[string]any)
	fileID := str(t, artifact, "file_id")
	versions := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/files/"+fileID+"/versions", nil))
	if len(versions) != 1 {
		t.Fatalf("versions after first attempt: %d", len(versions))
	}
	v1 := str(t, versions[0], "id")
	if code, body := d.download(d.admin, fileID, v1); code != http.StatusOK || !strings.Contains(string(body), "answer 1") {
		t.Fatalf("first artifact content: %d %q", code, body)
	}

	// The run completed: the single stage reached its terminal review state.
	completed := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if completed["state"] != "completed" {
		t.Fatalf("run after review stage: %v", completed)
	}

	// Clients and accountants cannot review; the stage stays in review.
	cli, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Review Client", "review.client@example.com", domain.RoleClient)
	for who, c := range map[string]*client{"client": cli, "accountant": d.acct} {
		for _, decision := range []string{"approve", "reject"} {
			r := c.do("POST", "/api/v1/pasu/assistant/stages/"+summaryStage+"/review",
				map[string]any{"decision": decision})
			if r.code != http.StatusForbidden {
				t.Fatalf("%s %s: %d %s", who, decision, r.code, r.body)
			}
		}
	}
	if after := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json; after["state"] != "completed" {
		t.Fatalf("run after refused reviews: %v", after)
	}

	// A staff member's rejection pauses the run for a corrected attempt.
	rejected := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+summaryStage+"/review",
		map[string]any{"decision": "reject"}).json
	if rejected["state"] != "failed" {
		t.Fatalf("rejected stage: %v", rejected)
	}
	rejectedRun := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if rejectedRun["state"] != "paused" || rejectedRun["pause_reason"] != `stage "Summary" was rejected in review` {
		t.Fatalf("rejected run: %v", rejectedRun)
	}

	// Re-executing with another approved model writes a NEW version; the first
	// version's content is preserved.
	again := pasuAssistantExecute(t, f, d.admin, summaryStage, pasuAssistantModelB)
	if again.code != http.StatusOK || again.json["state"] != "review" {
		t.Fatalf("re-execute: %d %s", again.code, again.body)
	}
	versions = items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/files/"+fileID+"/versions", nil))
	if len(versions) != 2 {
		t.Fatalf("versions after re-execute: %d", len(versions))
	}
	if code, body := d.download(d.admin, fileID, v1); code != http.StatusOK || !strings.Contains(string(body), "answer 1") {
		t.Fatalf("first version overwritten: %d %q", code, body)
	}
	v2 := str(t, versions[1], "id")
	if code, body := d.download(d.admin, fileID, v2); code != http.StatusOK || !strings.Contains(string(body), "answer 2") {
		t.Fatalf("second version content: %d %q", code, body)
	}

	// A staff member's approval of the corrected attempt completes the stage and its task.
	approved := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+summaryStage+"/review",
		map[string]any{"decision": "approve"}).json
	if approved["state"] != "completed" {
		t.Fatalf("approved stage: %v", approved)
	}
	taskID := ""
	for _, item := range decided["stages"].([]any) {
		st := item.(map[string]any)
		if str(t, st, "id") == summaryStage {
			taskID = str(t, st, "task_id")
		}
	}
	task := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/tasks/"+taskID, nil).json
	if task["state"] != "done" {
		t.Fatalf("task after approval: %v", task)
	}
	stage, _ := task["stage"].(map[string]any)
	if stage == nil || stage["run_id"] != runID || str(t, stage, "stage_id") != summaryStage {
		t.Fatalf("task stage link: %v", task["stage"])
	}
	final := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if final["state"] != "completed" {
		t.Fatalf("final run: %v", final)
	}

	// A completed stage cannot execute again.
	redone := pasuAssistantExecute(t, f, d.admin, summaryStage, pasuAssistantModelA)
	if redone.code != http.StatusConflict {
		t.Fatalf("completed stage re-execute: %d %s", redone.code, redone.body)
	}
}

// TestPGPasuAssistantBoundaries is P08-03: token scope denials, the non-staff
// refusal, the fenced execute/review operations, the bots switch and the audit
// trail of a blocked attempt.
func TestPGPasuAssistantBoundaries(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d

	// A token without the assistant scopes is refused on propose.
	token := d.token(map[string]any{"name": "assistant-boundary", "scopes": []string{"files:read"}})
	missing := token.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"matter_id": f.matterID,
		"stages":    []map[string]any{{"kind": "draft", "title": "t", "instructions": "i"}},
	})
	if missing.code != http.StatusForbidden || missing.json["message"] != "token is missing scope pasu_assistant:write" {
		t.Fatalf("token scope: %d %s", missing.code, missing.body)
	}
	// The same token may read plans it is scoped for, but not write.
	read := token.do("GET", "/api/v1/pasu/assistant/plans", nil)
	if read.code != http.StatusForbidden {
		t.Fatalf("token read without scope: %d %s", read.code, read.body)
	}

	// The accountant is not an authorized staff user.
	notStaff := d.acct.do("GET", "/api/v1/pasu/assistant/plans", nil)
	if notStaff.code != http.StatusForbidden || notStaff.json["message"] != "Pasu tasks require an authorized staff user" {
		t.Fatalf("accountant: %d %s", notStaff.code, notStaff.body)
	}

	// Execute and review are fenced by the stage state: an idempotency key is
	// refused outright, and a stage outside any run is not found.
	plan := pasuAssistantPropose(t, f)
	decided := pasuAssistantAccept(t, f, plan)
	stageID := ""
	for _, item := range decided["stages"].([]any) {
		st := item.(map[string]any)
		if st["position"] == float64(1) {
			stageID = str(t, st, "id")
		}
	}
	orphan := pasuAssistantExecute(t, f, d.admin, stageID, pasuAssistantModelA)
	if orphan.code != http.StatusNotFound {
		t.Fatalf("orphan stage execute: %d %s", orphan.code, orphan.body)
	}
	run := pasuAssistantStart(t, f, decided)
	fencedKey := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stageID+"/execute", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
	}, "Idempotency-Key", "assistant-fence-key")
	if fencedKey.code != http.StatusBadRequest || fencedKey.json["field"] != "idempotency_key" {
		t.Fatalf("fenced execute: %d %s", fencedKey.code, fencedKey.body)
	}
	fencedReview := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stageID+"/review",
		map[string]any{"decision": "approve"}, "Idempotency-Key", "assistant-fence-key")
	if fencedReview.code != http.StatusBadRequest {
		t.Fatalf("fenced review: %d %s", fencedReview.code, fencedReview.body)
	}

	// The run exists but the draft stage's dependency is unfinished, which
	// conflicts instead of executing.
	draftStage := ""
	for _, item := range decided["stages"].([]any) {
		st := item.(map[string]any)
		if st["position"] == float64(2) {
			draftStage = str(t, st, "id")
		}
	}
	blocked := pasuAssistantExecute(t, f, d.admin, draftStage, pasuAssistantModelA)
	if blocked.code != http.StatusConflict {
		t.Fatalf("dependency fence: %d %s", blocked.code, blocked.body)
	}

	// Turning the bots switch off denies the inference route; the attempt is
	// recorded as failed and the run pauses. Plans stay readable.
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": false})
	botsOff := pasuAssistantExecute(t, f, d.admin, stageID, pasuAssistantModelA)
	if botsOff.code != http.StatusForbidden || botsOff.json["message"] != "this inference connection or route is not available" {
		t.Fatalf("bots-off execute: %d %s", botsOff.code, botsOff.body)
	}
	pausedRun := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+str(t, run, "id"), nil).json
	if pausedRun["state"] != "paused" || pausedRun["pause_reason"] != "model_list_unavailable" {
		t.Fatalf("bots-off run: %v", pausedRun)
	}
	if code := d.admin.do("GET", "/api/v1/pasu/assistant/plans", nil).code; code != http.StatusOK {
		t.Fatalf("bots-off plan list: %d", code)
	}
	// Orientation also denies while the switch is off.
	orientDenied := d.admin.do("GET", "/api/v1/pasu/assistant/runs/"+str(t, run, "id")+"/stages/"+stageID+"/orientation", nil)
	if orientDenied.code != http.StatusForbidden {
		t.Fatalf("bots-off orientation: %d %s", orientDenied.code, orientDenied.body)
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})

	// The blocked attempt left a failed checkpoint and stage audit rows with the
	// actor attributed.
	if n := d.count(`SELECT count(*) FROM audit_log WHERE entity='pasu_assistant_stage' AND entity_id=$1 AND new_value='failed'`, stageID); n == 0 {
		t.Fatalf("failed stage audit rows: %d", n)
	}
	if n := d.count(`SELECT count(*) FROM audit_log WHERE entity='pasu_assistant_stage' AND entity_id=$1 AND actor_id=$2`, stageID, d.adminID); n == 0 {
		t.Fatalf("stage audit rows without actor: %d", n)
	}
}

// TestPGPasuAssistantPageActions covers the Bots tab page surface: the propose
// form creates exactly one plan, the decide form records its single decision
// and links the assigned stage as a Kanban task, the start form opens the
// plan's single run, and the bot actions stay on the bots tab.
func TestPGPasuAssistantPageActions(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})

	if page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body; !strings.Contains(page, "No assistant plans yet") {
		t.Fatalf("empty bots tab did not render the empty state: %s", page)
	}

	proposeKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	boardForm(t, d.admin, "propose", "bots", url.Values{
		"idempotency_key": {string(proposeKey)},
		"matter_id":       {f.matterID},
		"objective":       {"Summarize the filing record."},
		"title":           {"Page plan"},
	})
	rows := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	if len(rows) != 1 || str(t, rows[0], "title") != "Page plan" || rows[0]["state"] != "proposed" {
		t.Fatalf("bots tab propose did not create exactly one plan: %v", rows)
	}
	planID := str(t, rows[0], "id")
	version := num(t, rows[0], "version")
	if version != 1 {
		t.Fatalf("proposed page plan version: %v", rows[0])
	}
	if page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body; !strings.Contains(page, "Page plan") || !strings.Contains(page, "awaiting decision") {
		t.Fatalf("bots tab did not list the proposed plan: %s", page)
	}

	decideKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	boardForm(t, d.admin, "decide", "bots", url.Values{
		"idempotency_key": {string(decideKey)},
		"plan_id":         {planID},
		"version":         {fmt.Sprint(version)},
		"decision":        {"accept"},
	})
	decided := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	if len(decided) != 1 || decided[0]["state"] != "accepted" {
		t.Fatalf("page decision did not accept the plan: %v", decided)
	}
	stages, _ := decided[0]["stages"].([]any)
	if len(stages) != 1 {
		t.Fatalf("page plan stages: %v", stages)
	}
	st := stages[0].(map[string]any)
	taskID, _ := st["task_id"].(string)
	if taskID == "" {
		t.Fatalf("accepted page stage without a task: %v", st)
	}
	task := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/tasks/"+taskID, nil).json
	if task["matter_id"] != f.matterID || task["state"] != "open" || str(t, task, "title") != "Summary" {
		t.Fatalf("linked page task is not on the board: %v", task)
	}
	if page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body; !strings.Contains(page, "accepted") {
		t.Fatalf("bots tab did not show the accepted plan: %s", page)
	}

	startKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	boardForm(t, d.admin, "start", "bots", url.Values{
		"idempotency_key": {string(startKey)},
		"plan_id":         {planID},
	})
	if page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body; !strings.Contains(page, "run in progress") {
		t.Fatalf("bots tab did not show the started run: %s", page)
	}

	// The bot actions stay on the bots tab: the same propose form posted from
	// another tab is refused.
	if bad := d.admin.do("POST", "/pasu/actions/propose", url.Values{
		"view": {"my"}, "objective": {"Off-tab propose"},
	}); bad.code != http.StatusForbidden {
		t.Fatalf("propose outside the bots tab was not refused: %d %s", bad.code, bad.body)
	}
}
