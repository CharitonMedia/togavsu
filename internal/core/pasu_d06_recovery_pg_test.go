package core

import (
	"context"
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
	"github.com/CharitonMedia/togavsu/internal/pasuassist"
)

func d06EnableBots(t *testing.T, d *docs) {
	t.Helper()
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
}

func d06AssistantPlan(t *testing.T, f *pasuAssistantFixture) (plan, run map[string]any, stage1, stage2, task1 string) {
	t.Helper()
	body := proposeBody(pasuassist.DraftThenSchedule("Draft the synthetic inventory review and propose the follow-up meeting."))
	body["matter_id"] = f.matterID
	stages := body["stages"].([]any)
	stages[0].(map[string]any)["review_required"] = true
	plan = f.d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", body).json
	accepted := pasuAssistantAccept(t, f, plan)
	run = pasuAssistantStart(t, f, accepted)
	for _, item := range accepted["stages"].([]any) {
		st := item.(map[string]any)
		switch st["position"] {
		case float64(1):
			stage1 = str(t, st, "id")
			task1 = str(t, st, "task_id")
		case float64(2):
			stage2 = str(t, st, "id")
		}
	}
	if stage1 == "" || stage2 == "" || task1 == "" {
		t.Fatalf("accepted two-stage plan missing stages or task: %v", accepted)
	}
	return accepted, run, stage1, stage2, task1
}

func d06FailingAssistant(t *testing.T) *pasuAssistantFixture {
	t.Helper()
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		http.Error(w, "synthetic provider failure", http.StatusBadGateway)
	}))
	t.Cleanup(provider.Close)
	d := newDocs(t, pasuTestTrust(provider))
	matter, _ := d.matter("D06 failing assistant", "avery@firm.example", nil)
	file := d.upload(d.admin, matter, "d06-input.txt", "text/plain", []byte("Synthetic D06 input."), nil)
	f := &pasuAssistantFixture{
		d: d, matterID: matter, fileID: str(t, file, "id"), versionID: str(t, file, "current_version_id"),
		connID: "assistant-conn", providerURL: provider.URL + "/v1", provider: &atomic.Int32{}, lastBody: &atomic.Value{},
	}
	f.installRegistry(t)
	return f
}

func d06OfficeProject(t *testing.T, fail bool) (*docs, string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-office"}]}`))
			return
		}
		if fail {
			http.Error(w, "synthetic project failure", http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":"Office draft"}}]}`)
	}))
	t.Cleanup(server.Close)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d06EnableBots(t, d)
	pasuProjectSetupRoutes(t, d, server, "d06-office-conn", 1, "d06-office")
	office := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "office", "title": "D06 office project", "instructions": "Draft the synthetic office note.",
	}).json
	return d, "/api/v1/pasu/projects/" + str(t, office, "id")
}

func TestPGD06TwoStagePlanPersistsReviewedOutput(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d06EnableBots(t, d)
	plan, run, stage1, stage2, task1 := d06AssistantPlan(t, f)
	runID := str(t, run, "id")

	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "Start stage") || strings.Contains(page, "Resume from checkpoint") {
		t.Fatalf("started plan did not offer start without resume: %s", page)
	}

	boardForm(t, d.admin, "execute", "bots", url.Values{
		"stage_id": {stage1},
		"model":    {f.connID + "|1|" + pasuAssistantModelA},
	})
	page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "awaiting review") || !strings.Contains(page, "Record review") {
		t.Fatalf("review gate missing from status UI: %s", page)
	}

	rejected := d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1+"/review", map[string]any{"decision": "reject"}).json
	if rejected["state"] != "failed" {
		t.Fatalf("reject: %v", rejected)
	}
	page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "Retry stage") || strings.Contains(page, "Resume from checkpoint") {
		t.Fatalf("rejected stage offered the wrong control: %s", page)
	}
	boardForm(t, d.admin, "retry", "bots", url.Values{
		"stage_id": {stage1},
		"model":    {f.connID + "|1|" + pasuAssistantModelB},
	})
	page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "awaiting review") {
		t.Fatalf("retry did not return the stage to review: %s", page)
	}
	boardForm(t, d.staff, "review", "bots", url.Values{
		"stage_id": {stage1},
		"decision": {"approve"},
	})
	task := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/tasks/"+task1, nil).json
	if task["state"] != "done" {
		t.Fatalf("reviewed task: %v", task)
	}

	exec2 := pasuAssistantExecute(t, f, d.admin, stage2, pasuAssistantModelA)
	if exec2.code != http.StatusOK || exec2.json["state"] != "completed" {
		t.Fatalf("stage 2 execute: %d %s", exec2.code, exec2.body)
	}
	final := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if final["state"] != "completed" {
		t.Fatalf("completed run: %v", final)
	}
	history := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID+"/stages/"+stage1+"/orientation", nil).json
	if len(history["checkpoints"].([]any)) < 2 {
		t.Fatalf("persisted stage history: %v", history["checkpoints"])
	}
	if n := d.count(`SELECT count(*) FROM pasu_assistant_plan_stages WHERE plan_id=$1 AND task_id IS NOT NULL`, str(t, plan, "id")); n != 2 {
		t.Fatalf("duplicate or missing stage tasks: %d", n)
	}
	page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "completed") {
		t.Fatalf("completed run missing from status UI: %s", page)
	}
}

func TestPGD06OfficeProjectPersistsDraft(t *testing.T) {
	d, officePath := d06OfficeProject(t, false)
	draft := d.staff.must(http.StatusCreated, "POST", officePath+"/runs", map[string]any{
		"title": "Office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	})
	if draft.code == http.StatusInternalServerError {
		t.Fatalf("valid office project run returned 500: %s", draft.body)
	}
	if draft.json["state"] != "draft" || num(t, draft.json, "current_version") != 1 {
		t.Fatalf("office draft: %v", draft.json)
	}
	listed := d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	if len(listed["drafts"].([]any)) != 1 {
		t.Fatalf("persisted office drafts: %v", listed)
	}
}

func TestPGD06InterruptBeforeCheckpointRetriesWithoutResume(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d06EnableBots(t, d)
	_, run, stage1, _, task1 := d06AssistantPlan(t, f)
	runID := str(t, run, "id")

	if _, err := d.app.Pool.ExecContext(context.Background(), `UPDATE pasu_assistant_stage_states
		SET state='running', attempt=1, lease_revision=1, updated_at=$2 WHERE stage_id=$1`,
		stage1, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	d.restart()

	recovered := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	stage := recovered["stages"].([]any)[0].(map[string]any)
	if stage["state"] != "failed" {
		t.Fatalf("interrupted stage without a checkpoint was not settled: %v", recovered)
	}
	if n := d.count(`SELECT count(*) FROM pasu_assistant_checkpoints WHERE stage_id=$1`, stage1); n != 0 {
		t.Fatalf("interrupt before checkpoint wrote a checkpoint: %d", n)
	}
	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "Retry stage") || strings.Contains(page, "Resume from checkpoint") {
		t.Fatalf("zero-checkpoint interrupt offered the wrong control: %s", page)
	}
	resume := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage1+"/resume", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
	})
	if resume.code != http.StatusConflict {
		t.Fatalf("resume with zero checkpoints: %d %s", resume.code, resume.body)
	}
	retried := pasuAssistantExecute(t, f, d.admin, stage1, pasuAssistantModelA)
	if retried.code != http.StatusOK || retried.json["state"] != "review" {
		t.Fatalf("retry after interrupt: %d %s", retried.code, retried.body)
	}
	if n := d.count(`SELECT count(*) FROM pasu_tasks WHERE id=$1`, task1); n != 1 {
		t.Fatalf("retry duplicated the task: %d", n)
	}
}

func TestPGD06InterruptAfterCheckpointResumesWithoutDuplicates(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d06EnableBots(t, d)
	_, run, stage1, _, task1 := d06AssistantPlan(t, f)
	runID := str(t, run, "id")

	resumeEarly := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage1+"/resume", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
	})
	if resumeEarly.code != http.StatusConflict || !strings.Contains(fmt.Sprint(resumeEarly.json["message"]), "checkpoint") {
		t.Fatalf("resume with zero checkpoints: %d %s", resumeEarly.code, resumeEarly.body)
	}
	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if strings.Contains(page, "Resume from checkpoint") {
		t.Fatalf("resume offered with zero checkpoints: %s", page)
	}

	started := pasuAssistantExecute(t, f, d.admin, stage1, pasuAssistantModelA)
	if started.code != http.StatusOK {
		t.Fatalf("first execute: %d %s", started.code, started.body)
	}
	before := d.count(`SELECT count(*) FROM pasu_assistant_checkpoints WHERE stage_id=$1`, stage1)

	cpID, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.app.Pool.ExecContext(context.Background(), `UPDATE pasu_assistant_stage_states
		SET state='running', attempt=attempt+1, lease_revision=lease_revision+1, checkpoint_id=$2, updated_at=$3
		WHERE stage_id=$1`, stage1, cpID, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.app.Pool.ExecContext(context.Background(), `INSERT INTO pasu_assistant_checkpoints
		(id,run_id,stage_id,attempt,actor,created_at,outcome) VALUES ($1,$2,$3,
		(SELECT attempt FROM pasu_assistant_stage_states WHERE stage_id=$3),$4,$5,'started')`,
		cpID, runID, stage1, d.adminID, time.Now().Add(-11*time.Minute).UnixMicro()); err != nil {
		t.Fatal(err)
	}

	d.restart()
	recovered := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	stage := recovered["stages"].([]any)[0].(map[string]any)
	if stage["state"] != "failed" {
		t.Fatalf("interrupted stage was not settled: %v", recovered)
	}
	page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "Resume from checkpoint") || strings.Contains(page, "Retry stage") {
		t.Fatalf("interrupted checkpoint offered the wrong control: %s", page)
	}

	resumed := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage1+"/resume", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
	})
	if resumed.code == http.StatusInternalServerError {
		t.Fatalf("valid resume returned 500: %s", resumed.body)
	}
	if resumed.code != http.StatusOK {
		t.Fatalf("resume: %d %s", resumed.code, resumed.body)
	}
	after := d.count(`SELECT count(*) FROM pasu_assistant_checkpoints WHERE stage_id=$1`, stage1)
	if after != before+1 {
		t.Fatalf("resume duplicated checkpoints: before=%d after=%d", before, after)
	}
	if n := d.count(`SELECT count(*) FROM pasu_tasks WHERE id=$1`, task1); n != 1 {
		t.Fatalf("resume duplicated the task: %d", n)
	}

	d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1+"/review", map[string]any{"decision": "approve"})
	task := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/tasks/"+task1, nil).json
	if task["state"] != "done" {
		t.Fatalf("approval after resume: %v", task)
	}
}

func TestPGD06FailedExecutionNeverReturns500(t *testing.T) {
	f := d06FailingAssistant(t)
	d := f.d
	plan := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"matter_id": f.matterID, "objective": "Draft a synthetic D06 note.",
		"stages": []map[string]any{{"kind": "draft", "title": "Note", "instructions": "Write the note.", "output_name": "note.md"}},
	}).json
	accepted := pasuAssistantAccept(t, f, plan)
	pasuAssistantStart(t, f, accepted)
	stageID := str(t, accepted["stages"].([]any)[0].(map[string]any), "id")
	failed := pasuAssistantExecute(t, f, d.admin, stageID, pasuAssistantModelA)
	if failed.code == http.StatusInternalServerError {
		t.Fatalf("valid execution returned 500: %s", failed.body)
	}
	if failed.code != http.StatusOK || failed.json["state"] != "failed" {
		t.Fatalf("dispatch failure: %d %s", failed.code, failed.body)
	}
}

func TestPGD06ValidExecutionNeverReturns500(t *testing.T) {
	ok := pasuAssistantSetup(t)
	_, _, stage1, _, _ := d06AssistantPlan(t, ok)
	good := pasuAssistantExecute(t, ok, ok.d.admin, stage1, pasuAssistantModelA)
	if good.code == http.StatusInternalServerError || good.code != http.StatusOK {
		t.Fatalf("valid execution: %d %s", good.code, good.body)
	}
}

func TestPGD06FailingProjectNeverReturns500(t *testing.T) {
	proj, officePath := d06OfficeProject(t, true)
	run := proj.staff.do("POST", officePath+"/runs", map[string]any{
		"title": "Office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	})
	if run.code == http.StatusInternalServerError {
		t.Fatalf("valid project request returned 500: %s", run.body)
	}
	if run.code == http.StatusCreated {
		t.Fatalf("failing provider unexpectedly created a draft: %s", run.body)
	}
	listed := proj.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	if len(listed["drafts"].([]any)) != 0 {
		t.Fatalf("failing project persisted a draft: %v", listed)
	}
}

func TestPGD06BotRetryAndResumeControls(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-bot"}]}`))
		case "/v1/chat/completions":
			if fail.Load() {
				http.Error(w, "synthetic outage", http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, `{"model":"d06-bot","choices":[{"message":{"content":"retried"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d06EnableBots(t, d)
	now := d.app.now().UTC()
	conn := pasuConnectionView{ID: "d06-bot-conn", Revision: 1, Provider: inference.Local, EndpointID: "d06-bot-ep",
		BaseURL: server.URL + "/v1", AccountID: "d06-bot-acct", Mode: "local", Enabled: true, HasCredential: true}
	k := inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: "d06-bot", Operation: inference.BotStage}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{
		"expected_revision": 1, "revision": 2, "connections": []pasuConnectionView{conn},
		"approvals": []inference.Approval{{Route: k, Revision: 1, Approved: true, AllowGeneral: true,
			Evidence: &inference.Evidence{Route: k, EndpointID: conn.EndpointID, AccountID: conn.AccountID, Revision: 1,
				ReferenceID: "d06-bot-ref", EffectiveAt: now.Add(-time.Hour), ExpiresAt: now.Add(24 * time.Hour),
				Conditions: inference.Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"}}}},
		"credentials": map[string]string{conn.ID: "synthetic-d06-bot-key"},
	})
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/models", nil)
	botID := str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)[0].(map[string]any), "id")
	run := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{
		"input": "Retry the synthetic D06 turn.", "connection_id": conn.ID, "connection_revision": 1, "model": "d06-bot",
	}).json
	runID := str(t, run, "id")
	failed := pasuBotWaitState(t, d.staff, runID, "failed")
	if len(failed["checkpoints"].([]any)) != 0 {
		t.Fatalf("failed run wrote a checkpoint: %v", failed)
	}
	if resume := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{}); resume.code != http.StatusConflict {
		t.Fatalf("resume with zero checkpoints: %d %s", resume.code, resume.body)
	}
	fail.Store(false)
	d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+runID+"/retry", map[string]any{})
	done := pasuBotWaitState(t, d.staff, runID, "complete")
	if str(t, done, "output") != "retried" {
		t.Fatalf("retry output: %v", done)
	}
	if retry := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/retry", map[string]any{}); retry.code == http.StatusOK {
		t.Fatalf("retry succeeded after a checkpoint existed: %s", retry.body)
	}
}
