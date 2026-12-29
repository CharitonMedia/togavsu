package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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
	if !strings.Contains(page, "Start this step") || strings.Contains(page, "Carry on where it stopped") {
		t.Fatalf("started plan did not offer start without resume: %s", page)
	}

	boardForm(t, d.admin, "execute", "bots", url.Values{
		"stage_id": {stage1},
		"model":    {f.connID + "|1|" + pasuAssistantModelA},
	})
	page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "waits for your check") || !strings.Contains(page, "Yes, that's right") {
		t.Fatalf("review gate missing from status UI: %s", page)
	}

	rejected := d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1+"/review", map[string]any{"decision": "reject"}).json
	if rejected["state"] != "failed" {
		t.Fatalf("reject: %v", rejected)
	}
	page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "Try this step again") || strings.Contains(page, "Carry on where it stopped") {
		t.Fatalf("rejected stage offered the wrong control: %s", page)
	}
	boardForm(t, d.admin, "retry", "bots", url.Values{
		"stage_id": {stage1},
		"model":    {f.connID + "|1|" + pasuAssistantModelB},
	})
	page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "waits for your check") {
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
	if !strings.Contains(page, ">done<") {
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
	if !strings.Contains(page, "Try this step again") || strings.Contains(page, "Carry on where it stopped") {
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
	if strings.Contains(page, "Carry on where it stopped") {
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
	if !strings.Contains(page, "Carry on where it stopped") || strings.Contains(page, "Try this step again") {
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

func d06HoldAssistant(t *testing.T) (*pasuAssistantFixture, chan struct{}, chan struct{}, *atomic.Int32) {
	t.Helper()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	var calls atomic.Int32
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		n := calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			return
		case <-release:
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"Held assistant answer %d."}}]}`, n)
	}))
	t.Cleanup(provider.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	d := newDocs(t, pasuTestTrust(provider))
	matter, _ := d.matter("D06 held assistant", "avery@firm.example", nil)
	file := d.upload(d.admin, matter, "d06-hold.txt", "text/plain", []byte("Synthetic held D06 input."), nil)
	f := &pasuAssistantFixture{
		d: d, matterID: matter, fileID: str(t, file, "id"), versionID: str(t, file, "current_version_id"),
		connID: "assistant-conn", providerURL: provider.URL + "/v1", provider: &calls, lastBody: &atomic.Value{},
	}
	f.installRegistry(t)
	return f, entered, release, &calls
}

func d06SeedUnfinishedCheckpoint(t *testing.T, d *docs, runID, stageID string) {
	t.Helper()
	cpID, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.app.Pool.ExecContext(context.Background(), `UPDATE pasu_assistant_stage_states
		SET state='running', attempt=attempt+1, lease_revision=lease_revision+1, checkpoint_id=$2, updated_at=$3
		WHERE stage_id=$1`, stageID, cpID, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.app.Pool.ExecContext(context.Background(), `INSERT INTO pasu_assistant_checkpoints
		(id,run_id,stage_id,attempt,actor,created_at,outcome) VALUES ($1,$2,$3,
		(SELECT attempt FROM pasu_assistant_stage_states WHERE stage_id=$3),$4,$5,'started')`,
		cpID, runID, stageID, d.adminID, time.Now().Add(-11*time.Minute).UnixMicro()); err != nil {
		t.Fatal(err)
	}
}

func TestPGD06ConcurrentResumeDispatchesOnce(t *testing.T) {
	f, entered, release, calls := d06HoldAssistant(t)
	d := f.d
	d06EnableBots(t, d)
	_, run, stage1, _, _ := d06AssistantPlan(t, f)
	runID := str(t, run, "id")
	d06SeedUnfinishedCheckpoint(t, d, runID, stage1)
	d.restart()

	recovered := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	stage := recovered["stages"].([]any)[0].(map[string]any)
	if stage["state"] != "failed" {
		t.Fatalf("interrupted stage was not settled: %v", recovered)
	}

	var first resp
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		first = d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage1+"/resume", map[string]any{
			"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
		})
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("first resume never reached the provider")
	}

	live := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if live["stages"].([]any)[0].(map[string]any)["state"] != "running" {
		t.Fatalf("first resume did not lease the stage: %v", live)
	}
	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if strings.Contains(page, "Carry on where it stopped") {
		t.Fatalf("live running stage offered Resume: %s", page)
	}

	second := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage1+"/resume", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
	})
	if second.code != http.StatusConflict {
		t.Fatalf("concurrent resume: %d %s", second.code, second.body)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls during concurrent resume: %d", calls.Load())
	}
	close(release)
	wg.Wait()
	if first.code != http.StatusOK {
		t.Fatalf("first resume: %d %s", first.code, first.body)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider was invoked more than once: %d", calls.Load())
	}
}

func TestPGD06ExecuteRefusesUnfinishedCheckpoint(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d06EnableBots(t, d)
	_, run, stage1, _, _ := d06AssistantPlan(t, f)
	runID := str(t, run, "id")
	d06SeedUnfinishedCheckpoint(t, d, runID, stage1)
	d.restart()

	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "Carry on where it stopped") || strings.Contains(page, "Try this step again") {
		t.Fatalf("recovered unfinished checkpoint offered the wrong control: %s", page)
	}
	before := d.count(`SELECT count(*) FROM pasu_assistant_checkpoints WHERE stage_id=$1`, stage1)
	exec := pasuAssistantExecute(t, f, d.admin, stage1, pasuAssistantModelA)
	if exec.code != http.StatusConflict || !strings.Contains(strings.ToLower(fmt.Sprint(exec.json["message"])), "resume") {
		t.Fatalf("execute with unfinished checkpoint: %d %s", exec.code, exec.body)
	}
	if n := d.count(`SELECT count(*) FROM pasu_assistant_checkpoints WHERE stage_id=$1`, stage1); n != before {
		t.Fatalf("execute opened a duplicate attempt: before=%d after=%d", before, n)
	}

	resumed := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage1+"/resume", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
	})
	if resumed.code != http.StatusOK {
		t.Fatalf("resume after refused execute: %d %s", resumed.code, resumed.body)
	}
	rows, err := d.app.Pool.QueryContext(context.Background(), `SELECT outcome FROM pasu_assistant_checkpoints WHERE stage_id=$1 ORDER BY attempt`, stage1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var outcomes []string
	for rows.Next() {
		var outcome string
		if err := rows.Scan(&outcome); err != nil {
			t.Fatal(err)
		}
		outcomes = append(outcomes, outcome)
	}
	if strings.Join(outcomes, ",") == "started,review" {
		t.Fatalf("resume left duplicate unfinished outcomes: %v", outcomes)
	}
	if resumed.json["state"] != "review" {
		t.Fatalf("resumed stage: %v", resumed.json)
	}
}

func TestPGD06ReviewStageKeepsRunOpen(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d06EnableBots(t, d)
	body := proposeBody(pasuassist.DraftThenSchedule("Draft the synthetic inventory review and propose the follow-up meeting."))
	body["matter_id"] = f.matterID
	stages := body["stages"].([]any)
	stages[0].(map[string]any)["review_required"] = true
	stages[1].(map[string]any)["review_required"] = true
	plan := f.d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", body).json
	accepted := pasuAssistantAccept(t, f, plan)
	run := pasuAssistantStart(t, f, accepted)
	var stage1, stage2 string
	for _, item := range accepted["stages"].([]any) {
		st := item.(map[string]any)
		switch st["position"] {
		case float64(1):
			stage1 = str(t, st, "id")
		case float64(2):
			stage2 = str(t, st, "id")
		}
	}
	runID := str(t, run, "id")

	if exec := pasuAssistantExecute(t, f, d.admin, stage1, pasuAssistantModelA); exec.code != http.StatusOK {
		t.Fatalf("stage 1 execute: %d %s", exec.code, exec.body)
	}
	d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1+"/review", map[string]any{"decision": "approve"})
	approved := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if approved["stages"].([]any)[0].(map[string]any)["state"] != "completed" {
		t.Fatalf("stage 1 approval: %v", approved)
	}

	d06SeedUnfinishedCheckpoint(t, d, runID, stage2)
	d.restart()
	recovered := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if recovered["stages"].([]any)[0].(map[string]any)["state"] != "completed" {
		t.Fatalf("stage 1 approval did not survive restart: %v", recovered)
	}
	if recovered["stages"].([]any)[1].(map[string]any)["state"] != "failed" {
		t.Fatalf("interrupted stage 2 was not settled: %v", recovered)
	}

	resumed := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage2+"/resume", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
	})
	if resumed.code != http.StatusOK || resumed.json["state"] != "review" {
		t.Fatalf("stage 2 resume: %d %s", resumed.code, resumed.body)
	}
	after := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if after["stages"].([]any)[0].(map[string]any)["state"] != "completed" {
		t.Fatalf("stage 1 approval lost after stage 2 resume: %v", after)
	}
	if after["stages"].([]any)[1].(map[string]any)["state"] != "review" {
		t.Fatalf("stage 2 not awaiting review: %v", after)
	}
	if after["state"] == "completed" {
		t.Fatalf("run completed while stage 2 still awaited review: %v", after)
	}

	d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage2+"/review", map[string]any{"decision": "approve"})
	final := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if final["state"] != "completed" {
		t.Fatalf("run after both approvals: %v", final)
	}
}

func TestPGD06OfficeProjectIdempotencyAndFailedAttempt(t *testing.T) {
	var calls atomic.Int32
	fail := atomic.Bool{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-office"}]}`))
			return
		}
		calls.Add(1)
		if fail.Load() {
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
	officePath := "/api/v1/pasu/projects/" + str(t, office, "id")
	body := map[string]any{
		"title": "Office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}

	first := d.staff.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-office-run")
	if first.code != http.StatusCreated {
		t.Fatalf("first office run: %d %s", first.code, first.body)
	}
	replay := d.staff.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-office-run")
	if replay.code != http.StatusCreated || str(t, replay.json, "id") != str(t, first.json, "id") {
		t.Fatalf("idempotent replay: %d %s", replay.code, replay.body)
	}
	if calls.Load() != 1 {
		t.Fatalf("replay called the provider again: %d", calls.Load())
	}
	listed := d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	if len(listed["drafts"].([]any)) != 1 {
		t.Fatalf("replay created a second draft: %v", listed)
	}

	fail.Store(true)
	failed := d.staff.do("POST", officePath+"/runs", map[string]any{
		"title": "Failed office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	})
	if failed.code == http.StatusInternalServerError || failed.code == http.StatusCreated {
		t.Fatalf("provider failure: %d %s", failed.code, failed.body)
	}
	runID := ""
	if details, ok := failed.json["details"].(map[string]any); ok {
		runID = fmt.Sprint(details["run_id"])
	}
	if runID == "" || runID == "<nil>" {
		t.Fatalf("failed project run lost its durable id: %s", failed.body)
	}
	listed = d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	if len(listed["drafts"].([]any)) != 1 {
		t.Fatalf("failed run created a draft: %v", listed)
	}

	fail.Store(false)
	retried := d.staff.do("POST", officePath+"/runs", map[string]any{
		"title": "Failed office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	})
	if retried.code != http.StatusCreated {
		t.Fatalf("retry after failed project run: %d %s", retried.code, retried.body)
	}
	listed = d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	if len(listed["drafts"].([]any)) != 2 {
		t.Fatalf("retry produced duplicate drafts: %v", listed)
	}
}

// d06LessonReview says whether a model call is the review of what a finished run taught. It
// comes on its own soon after the run, so it isn't a second call for the run itself.
func d06LessonReview(r *http.Request) bool {
	raw, _ := io.ReadAll(r.Body)
	return strings.Contains(string(raw), "Review procedural cues")
}

func TestPGD06BotResumeRefusesCompletedAndContinuesUnfinished(t *testing.T) {
	var (
		hold    atomic.Bool
		entered = make(chan struct{}, 2)
		release = make(chan struct{})
		calls   atomic.Int32
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-bot"}]}`))
		case "/v1/chat/completions":
			if !d06LessonReview(r) {
				calls.Add(1)
			}
			if hold.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-release:
				}
			}
			_, _ = io.WriteString(w, `{"model":"d06-bot","choices":[{"message":{"content":"checkpoint resume"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		hold.Store(false)
		select {
		case <-release:
		default:
			close(release)
		}
	})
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

	done := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{
		"input": "Finish the synthetic D06 turn.", "connection_id": conn.ID, "connection_revision": 1, "model": "d06-bot",
	}).json
	doneID := str(t, done, "id")
	finished := pasuBotWaitState(t, d.staff, doneID, "complete")
	if len(finished["checkpoints"].([]any)) == 0 {
		t.Fatalf("completed run wrote no checkpoint: %v", finished)
	}
	if resume := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+doneID+"/resume", map[string]any{}); resume.code != http.StatusConflict {
		t.Fatalf("resume of completed bot run: %d %s", resume.code, resume.body)
	}

	hold.Store(true)
	interrupted := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{
		"input": "Resume the synthetic D06 turn.", "connection_id": conn.ID, "connection_revision": 1, "model": "d06-bot",
		"requested_action": "icm_write", "action_namespace": "user", "action_path": "outputs/d06-resume.md",
	}).json
	runID := str(t, interrupted, "id")
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("interrupted bot run never reached the provider")
	}
	deadline := time.Now().Add(5 * time.Second)
	var live map[string]any
	for time.Now().Before(deadline) {
		live = d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
		if len(live["checkpoints"].([]any)) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if live == nil || len(live["checkpoints"].([]any)) == 0 {
		t.Fatalf("running bot never wrote an unfinished checkpoint: %v", live)
	}
	if resume := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{}); resume.code != http.StatusConflict {
		t.Fatalf("resume of running bot: %d %s", resume.code, resume.body)
	}

	d.restart()
	settled := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
	if str(t, settled, "state") != "failed" {
		t.Fatalf("interrupted bot run was not settled: %v", settled)
	}
	if len(settled["checkpoints"].([]any)) == 0 {
		t.Fatalf("interrupted bot lost its unfinished checkpoint: %v", settled)
	}
	hold.Store(false)
	before := calls.Load()
	d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{})
	awaiting := pasuBotWaitState(t, d.staff, runID, "awaiting_approval")
	if awaiting["pending_approval"] == nil {
		t.Fatalf("resumed run skipped approval: %v", awaiting)
	}
	approved := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+runID+"/approve", map[string]any{
		"decision": "approve", "reason": "Verified synthetic resume output",
	}).json
	if str(t, approved, "state") != "complete" || int(approved["effect_count"].(float64)) != 1 {
		t.Fatalf("approval after resume: %v", approved)
	}
	if resume := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{}); resume.code != http.StatusConflict {
		t.Fatalf("resume after completed approval: %d %s", resume.code, resume.body)
	}
	if calls.Load() != before+1 {
		t.Fatalf("resume duplicated provider side effects: before=%d after=%d", before, calls.Load())
	}
}

func d06ProjectRunState(t *testing.T, replay resp) string {
	t.Helper()
	if details, ok := replay.json["details"].(map[string]any); ok {
		return fmt.Sprint(details["state"])
	}
	return fmt.Sprint(replay.json["state"])
}

func d06CancelableJSON(t *testing.T, c *client, ctx context.Context, path string, body any, hdr ...string) (int, string, error) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out), nil
}

func TestPGD06DisconnectedProjectRunSettlesFailedAfterRestart(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-office"}]}`))
			return
		}
		n := calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		if n == 1 {
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
		}
		fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":"Office draft"}}]}`)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d06EnableBots(t, d)
	pasuProjectSetupRoutes(t, d, server, "d06-office-conn", 1, "d06-office")
	office := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "office", "title": "D06 office project", "instructions": "Draft the synthetic office note.",
	}).json
	officePath := "/api/v1/pasu/projects/" + str(t, office, "id")
	body := map[string]any{
		"title": "Office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = d06CancelableJSON(t, d.staff, ctx, officePath+"/runs", body, "Idempotency-Key", "d06-office-disconnect")
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("keyed office project run never reached the provider")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("cancelled office project request did not return")
	}

	d.restart()
	replay := d.staff.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-office-disconnect")
	if state := d06ProjectRunState(t, replay); state == "running" {
		t.Fatalf("disconnected keyed project run stayed running after restart: %d %s", replay.code, replay.body)
	}
	if replay.code != http.StatusConflict || d06ProjectRunState(t, replay) != "failed" {
		t.Fatalf("replay after disconnect: %d %s", replay.code, replay.body)
	}

	retried := d.staff.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-office-disconnect-retry")
	if retried.code != http.StatusCreated {
		t.Fatalf("fresh key after disconnected project run: %d %s", retried.code, retried.body)
	}
	listed := d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	if len(listed["drafts"].([]any)) != 1 {
		t.Fatalf("fresh retry produced unexpected drafts: %v", listed)
	}
}

func TestPGD06CancelledBotAfterCheckpointRetriesWithoutDeadlock(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	hold := atomic.Bool{}
	hold.Store(true)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-bot"}]}`))
		case "/v1/chat/completions":
			if !d06LessonReview(r) {
				calls.Add(1)
			}
			if hold.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-release:
				}
			}
			_, _ = io.WriteString(w, `{"model":"d06-bot","choices":[{"message":{"content":"retried after cancel"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		hold.Store(false)
		select {
		case <-release:
		default:
			close(release)
		}
	})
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

	started := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{
		"input": "Cancel the synthetic D06 turn.", "connection_id": conn.ID, "connection_revision": 1, "model": "d06-bot",
	}).json
	runID := str(t, started, "id")
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("live bot run never reached the provider")
	}
	deadline := time.Now().Add(5 * time.Second)
	var live map[string]any
	for time.Now().Before(deadline) {
		live = d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
		if len(live["checkpoints"].([]any)) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if live == nil || len(live["checkpoints"].([]any)) == 0 {
		t.Fatalf("running bot never wrote a started checkpoint: %v", live)
	}

	cancelled := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+runID+"/cancel", nil).json
	if str(t, cancelled, "state") != "cancelled" {
		t.Fatalf("cancel: %v", cancelled)
	}
	page := d.staff.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "/ui/static/pasu-bots.js") {
		t.Fatalf("bots page did not load the run controls: %s", page)
	}
	js := d.staff.must(http.StatusOK, "GET", "/ui/static/pasu-bots.js", nil).body
	if !strings.Contains(js, `"Try again"`) {
		t.Fatalf("cancelled bot UI lost the retry control: %s", js)
	}
	cancelledOffersResume := strings.Contains(js, `checkpointCount ? "Carry on where it stopped"`) &&
		!strings.Contains(js, `cancelledRun`) &&
		!strings.Contains(js, `r.state === "cancelled" ?`)
	if cancelledOffersResume {
		t.Fatal("cancelled bot UI still offered Resume from checkpoint")
	}
	if strings.Contains(js, `checkpointCount ? "/resume"`) &&
		!strings.Contains(js, `cancelledRun`) &&
		!strings.Contains(js, `r.state === "cancelled" ? "/retry"`) {
		t.Fatal("cancelled bot UI still posted resume for a checkpointed cancel")
	}

	if resume := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{}); resume.code != http.StatusConflict ||
		!strings.Contains(strings.ToLower(resume.body), "retry") {
		t.Fatalf("resume of cancelled bot: %d %s", resume.code, resume.body)
	}
	hold.Store(false)
	before := calls.Load()
	retried := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/retry", map[string]any{})
	if retried.code != http.StatusOK {
		t.Fatalf("retry of cancelled checkpointed bot: %d %s", retried.code, retried.body)
	}
	done := pasuBotWaitState(t, d.staff, runID, "complete")
	if str(t, done, "output") != "retried after cancel" {
		t.Fatalf("retry output: %v", done)
	}
	if calls.Load() != before+1 {
		t.Fatalf("retry duplicated provider side effects: before=%d after=%d", before, calls.Load())
	}
}

func TestPGD06LegacyCompletedReviewRunReopensUntilApproval(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d06EnableBots(t, d)
	_, run, stage1, stage2, _ := d06AssistantPlan(t, f)
	runID := str(t, run, "id")
	if exec := pasuAssistantExecute(t, f, d.admin, stage1, pasuAssistantModelA); exec.code != http.StatusOK || exec.json["state"] != "review" {
		t.Fatalf("stage 1 execute: %d %s", exec.code, exec.body)
	}
	if _, err := d.app.Pool.ExecContext(context.Background(), `UPDATE pasu_assistant_runs
		SET state='completed', finished_at=$2, pause_reason='', updated_at=$2 WHERE id=$1`,
		runID, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	seeded := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if seeded["state"] != "completed" || seeded["stages"].([]any)[0].(map[string]any)["state"] != "review" {
		t.Fatalf("legacy fixture: %v", seeded)
	}

	d.restart()
	recovered := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if recovered["state"] != "in_progress" {
		t.Fatalf("legacy completed run with a review stage stayed %v: %v", recovered["state"], recovered)
	}
	if recovered["stages"].([]any)[0].(map[string]any)["state"] != "review" {
		t.Fatalf("review stage lost after recovery: %v", recovered)
	}

	d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1+"/review", map[string]any{"decision": "approve"})
	stillOpen := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if stillOpen["stages"].([]any)[0].(map[string]any)["state"] != "completed" {
		t.Fatalf("stage 1 approval: %v", stillOpen)
	}
	if stillOpen["state"] == "completed" {
		t.Fatalf("run completed while stage 2 was still open: %v", stillOpen)
	}
	if exec := pasuAssistantExecute(t, f, d.admin, stage2, pasuAssistantModelA); exec.code != http.StatusOK {
		t.Fatalf("stage 2 execute: %d %s", exec.code, exec.body)
	}
	final := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if final["state"] != "completed" {
		t.Fatalf("run after remaining stage finished: %v", final)
	}
}

func d06MutateBotRunState(t *testing.T, d *docs, runID, state string) {
	t.Helper()
	rows, err := d.app.pasuBotRows()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.mutateRun(t.Context(), domain.ID(d.staffID), domain.ID(runID), func(cur *pasuBotRunRecord) error {
		cur.State = state
		cur.UpdatedAt = domain.UnixMicroUTC(d.app.now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func d06RenderBotRunCards(t *testing.T, bot map[string]any, runs []map[string]any, expect []map[string]any) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatal("node is required to render shipped pasu-bots.js")
	}
	root := moduleRoot(t)
	dir := t.TempDir()
	fixture := map[string]any{"bot": bot, "runs": runs, "expect": expect}
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	fixturePath := filepath.Join(dir, "runs.json")
	if err := os.WriteFile(fixturePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node",
		nodeVisiblePath(filepath.Join(root, "internal", "core", "testdata", "pasu-bots-d06-recovery.mjs")),
		nodeVisiblePath(filepath.Join(root, "web", "static", "pasu-bots.js")),
		nodeVisiblePath(fixturePath),
	)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("pasu-bots.js renderRunCard: %v\n%s", err, out)
	}
}

func TestPGD06PausedBotRunOffersResumeFromCheckpoint(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	hold := atomic.Bool{}
	hold.Store(true)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-bot"}]}`))
		case "/v1/chat/completions":
			if !d06LessonReview(r) {
				calls.Add(1)
			}
			if hold.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-release:
				}
			}
			_, _ = io.WriteString(w, `{"model":"d06-bot","choices":[{"message":{"content":"paused resume"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		hold.Store(false)
		select {
		case <-release:
		default:
			close(release)
		}
	})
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
	bot := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)[0].(map[string]any)
	botID := str(t, bot, "id")
	botDetail := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+botID, nil).json

	started := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{
		"input": "Pause the synthetic D06 turn.", "connection_id": conn.ID, "connection_revision": 1, "model": "d06-bot",
	}).json
	runID := str(t, started, "id")
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("paused bot run never reached the provider")
	}
	deadline := time.Now().Add(5 * time.Second)
	var live map[string]any
	for time.Now().Before(deadline) {
		live = d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
		if len(live["checkpoints"].([]any)) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if live == nil || len(live["checkpoints"].([]any)) == 0 {
		t.Fatalf("running bot never wrote a started checkpoint: %v", live)
	}
	// A restart preserves the started checkpoint. Cancelling would finish it.
	d.restart()
	d06MutateBotRunState(t, d, runID, "paused")
	paused := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
	if str(t, paused, "state") != "paused" {
		t.Fatalf("paused fixture: %v", paused)
	}
	cps := paused["checkpoints"].([]any)
	if len(cps) == 0 || cps[0].(map[string]any)["status"] != "started" {
		t.Fatalf("paused run lost its unfinished checkpoint: %v", paused)
	}

	listed := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs?bot_id="+botID, nil).json
	var pausedView map[string]any
	for _, item := range listed["runs"].([]any) {
		run := item.(map[string]any)
		if str(t, run, "id") == runID {
			pausedView = run
			break
		}
	}
	if pausedView == nil {
		t.Fatalf("paused run missing from list: %v", listed)
	}
	d06RenderBotRunCards(t, botDetail, []map[string]any{pausedView}, []map[string]any{{
		"id": runID, "button": "Carry on where it stopped", "path": "/resume", "click": true,
		"absent": []string{"Try again"},
	}})

	hold.Store(false)
	before := calls.Load()
	resumed := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{})
	if resumed.code != http.StatusOK {
		t.Fatalf("resume of paused bot run: %d %s", resumed.code, resumed.body)
	}
	done := pasuBotWaitState(t, d.staff, runID, "complete")
	if str(t, done, "output") != "paused resume" {
		t.Fatalf("paused resume output: %v", done)
	}
	if calls.Load() != before+1 {
		t.Fatalf("paused resume duplicated provider side effects: before=%d after=%d", before, calls.Load())
	}
}

func TestPGD06PausedBotRunWithoutCheckpointOffersRetry(t *testing.T) {
	fail := atomic.Bool{}
	fail.Store(true)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-bot"}]}`))
			return
		}
		if fail.Load() {
			http.Error(w, "synthetic outage", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"model":"d06-bot","choices":[{"message":{"content":"paused retry"}}]}`)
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
	bot := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)[0].(map[string]any)
	botID := str(t, bot, "id")
	botDetail := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+botID, nil).json
	run := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{
		"input": "Retry the paused synthetic D06 turn.", "connection_id": conn.ID, "connection_revision": 1, "model": "d06-bot",
	}).json
	runID := str(t, run, "id")
	failed := pasuBotWaitState(t, d.staff, runID, "failed")
	if len(failed["checkpoints"].([]any)) != 0 {
		t.Fatalf("failed run wrote a checkpoint: %v", failed)
	}
	d06MutateBotRunState(t, d, runID, "paused")
	paused := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+runID, nil).json
	if str(t, paused, "state") != "paused" || len(paused["checkpoints"].([]any)) != 0 {
		t.Fatalf("paused zero-checkpoint fixture: %v", paused)
	}
	d06RenderBotRunCards(t, botDetail, []map[string]any{paused}, []map[string]any{{
		"id": runID, "button": "Try again", "path": "/retry", "click": true,
		"absent": []string{"Carry on where it stopped"},
	}})
	if resume := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/resume", map[string]any{}); resume.code != http.StatusConflict {
		t.Fatalf("resume of paused run with zero checkpoints: %d %s", resume.code, resume.body)
	}
	fail.Store(false)
	retried := d.staff.do("POST", "/api/v1/pasu/bots/runs/"+runID+"/retry", map[string]any{})
	if retried.code != http.StatusOK {
		t.Fatalf("retry of paused run with zero checkpoints: %d %s", retried.code, retried.body)
	}
	done := pasuBotWaitState(t, d.staff, runID, "complete")
	if str(t, done, "output") != "paused retry" {
		t.Fatalf("paused retry output: %v", done)
	}
}

func TestPGD06BotRecoveryMatrix(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"d06-bot"}]}`)
		case "/v1/chat/completions":
			if !d06LessonReview(r) {
				calls.Add(1)
			}
			_, _ = io.WriteString(w, `{"model":"d06-bot","choices":[{"message":{"content":"saved output"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d06EnableBots(t, d)
	pasuBotSetupModels(t, d, server, "d06-bot-conn", 1, "d06-bot")
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/models", nil)
	bot := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)[0].(map[string]any)
	botPath := "/api/v1/pasu/bots/" + str(t, bot, "id")
	detail := d.staff.must(http.StatusOK, "GET", botPath, nil).json
	run := d.staff.must(http.StatusCreated, "POST", botPath+"/runs", map[string]any{
		"input": "Save this synthetic turn.", "connection_id": "d06-bot-conn", "connection_revision": 1, "model": "d06-bot",
	}).json
	id := str(t, run, "id")
	path := "/api/v1/pasu/bots/runs/" + id
	pasuBotWaitState(t, d.staff, id, "complete")
	rows, err := d.app.pasuBotRows()
	if err != nil {
		t.Fatal(err)
	}
	saved, found, err := rows.getRun(t.Context(), domain.ID(id))
	if err != nil || !found || len(saved.Checkpoints) != 1 || saved.Checkpoints[0].Status != "complete" {
		t.Fatalf("expected one completed inference checkpoint: %+v, %v", saved.Checkpoints, err)
	}

	for _, tc := range []struct {
		state, started, finished string
	}{
		{"running", "", ""},
		{"complete", "", ""},
		{"cancelled", "retry", "retry"},
		{"paused", "resume", "retry"},
		{"failed", "resume", "retry"},
	} {
		for _, status := range []string{"complete", "cancelled", "none", "started"} {
			t.Run(tc.state+"/"+status, func(t *testing.T) {
				// Restore the same persisted run before each independent recovery decision.
				_, err := rows.mutateRun(t.Context(), domain.ID(d.staffID), saved.ID, func(cur *pasuBotRunRecord) error {
					*cur = saved
					cur.State = tc.state
					if status != "complete" {
						cur.Output = ""
						cp := saved.Checkpoints[0]
						cp.Status, cp.Output = status, ""
						cur.Checkpoints = []pasuBotCheckpointRecord{cp}
						if status == "none" {
							cur.Checkpoints = nil
						}
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				view := d.staff.must(http.StatusOK, "GET", path, nil).json
				action := tc.finished
				if status == "started" {
					action = tc.started
				}
				expect := map[string]any{"id": id}
				if action != "" {
					expect["button"] = map[string]string{"retry": "Try again", "resume": "Carry on where it stopped"}[action]
					expect["click"], expect["path"] = true, "/"+action
				}
				d06RenderBotRunCards(t, detail, []map[string]any{view}, []map[string]any{expect})
				before := calls.Load()
				for _, endpoint := range []string{"resume", "retry"} {
					if endpoint == action {
						continue
					}
					res := d.staff.do("POST", path+"/"+endpoint, map[string]any{})
					if res.code != http.StatusConflict || (action != "" && !strings.Contains(strings.ToLower(res.body), action)) {
						t.Fatalf("%s should conflict and direct to %q: %d %s", endpoint, action, res.code, res.body)
					}
				}
				if action == "" {
					return
				}
				if res := d.staff.do("POST", path+"/"+action, map[string]any{}); res.code != http.StatusOK {
					t.Fatalf("%s: %d %s", action, res.code, res.body)
				}
				done := pasuBotWaitState(t, d.staff, id, "complete")
				cps := done["checkpoints"].([]any)
				if len(cps) != 1 || cps[0].(map[string]any)["status"] != "complete" || done["output"] != "saved output" {
					t.Fatalf("recovery did not finish cleanly: %v", done)
				}
				reused := cps[0].(map[string]any)["id"] == string(saved.Checkpoints[0].ID)
				if reused != (status == "complete" || action == "resume") {
					t.Fatalf("unexpected checkpoint reuse: %v", cps)
				}
				wantCalls := int32(1)
				if status == "complete" {
					wantCalls = 0
				}
				if got := calls.Load() - before; got != wantCalls {
					t.Fatalf("provider calls = %d, want %d", got, wantCalls)
				}
			})
		}
	}
}

func d06HoldProjectWriteLock(t *testing.T, pool *sql.DB, projectID string) func() {
	t.Helper()
	tx, err := pool.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{pasuProjectsIndexKey, pasuProjectKey(domain.ID(projectID))}
	for _, key := range keys {
		if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, key); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		var value string
		if err := tx.QueryRow(`SELECT value FROM settings WHERE key = $1 FOR UPDATE`, key).Scan(&value); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	return func() { _ = tx.Rollback() }
}

func TestPGD06LockContentionDisconnectSettlesFailedOnReplay(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-office"}]}`))
			return
		}
		n := calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		if n == 1 {
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
		}
		fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":"Office draft"}}]}`)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d06EnableBots(t, d)
	pasuProjectSetupRoutes(t, d, server, "d06-office-conn", 1, "d06-office")
	office := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "office", "title": "D06 office project", "instructions": "Draft the synthetic office note.",
	}).json
	projectID := str(t, office, "id")
	officePath := "/api/v1/pasu/projects/" + projectID
	body := map[string]any{
		"title": "Office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = d06CancelableJSON(t, d.staff, ctx, officePath+"/runs", body, "Idempotency-Key", "d06-office-lock")
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("keyed office project run never reached the provider")
	}

	unlock := d06HoldProjectWriteLock(t, d.app.Pool, projectID)
	cancelledAt := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(domain.PasuInferenceAuditGrace + 8*time.Second):
		unlock()
		t.Fatal("cancelled office project request did not return after the persistence timeout")
	}
	// The HTTP client returns as soon as the request context is cancelled, while
	// the handler is still inside the detached persistence attempt. Keep the
	// write lock until that attempt has timed out and the handler has exited.
	if remain := domain.PasuInferenceAuditGrace - time.Since(cancelledAt); remain > 0 {
		time.Sleep(remain + time.Second)
	}
	unlock()

	replay := d.staff.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-office-lock")
	if state := d06ProjectRunState(t, replay); state == "running" {
		t.Fatalf("stranded keyed project run stayed running after lock contention cleared: %d %s", replay.code, replay.body)
	}
	if replay.code != http.StatusConflict || d06ProjectRunState(t, replay) != "failed" {
		t.Fatalf("replay after lock-contention disconnect: %d %s", replay.code, replay.body)
	}
	if calls.Load() != 1 {
		t.Fatalf("replay called the provider again: %d", calls.Load())
	}

	retried := d.staff.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-office-lock-retry")
	if retried.code != http.StatusCreated {
		t.Fatalf("fresh key after stranded project run: %d %s", retried.code, retried.body)
	}
	listed := d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	if len(listed["drafts"].([]any)) != 1 {
		t.Fatalf("fresh retry produced unexpected drafts: %v", listed)
	}
}

func d06DraftVersionContents(t *testing.T, draft map[string]any) map[int64]string {
	t.Helper()
	out := map[int64]string{}
	versions, _ := draft["versions"].([]any)
	for _, item := range versions {
		ver, _ := item.(map[string]any)
		out[int64(num(t, ver, "version"))] = fmt.Sprint(ver["content"])
	}
	return out
}

func d06DraftVersions(t *testing.T, draft map[string]any) []map[string]any {
	t.Helper()
	raw, _ := draft["versions"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		ver, _ := item.(map[string]any)
		out = append(out, ver)
	}
	return out
}

func d06FindDraft(t *testing.T, listed map[string]any, draftID string) map[string]any {
	t.Helper()
	drafts, _ := listed["drafts"].([]any)
	for _, item := range drafts {
		draft, _ := item.(map[string]any)
		if str(t, draft, "id") == draftID {
			return draft
		}
	}
	t.Fatalf("draft %s missing from list: %v", draftID, listed)
	return nil
}

func d06AssertBodyOmits(t *testing.T, body, label string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(body, secret) {
			t.Fatalf("%s leaked %q: %s", label, secret, body)
		}
	}
}

func TestPGD06IdempotentDraftReplayHidesLaterVersionsWithoutRead(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-office"},{"id":"d06-office-v2"},{"id":"d06-office-v3"}]}`))
			return
		}
		n := calls.Add(1)
		switch n {
		case 1:
			fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":"VERSION-ONE-AUTHORIZED-CONTENT"}}]}`)
		case 2:
			fmt.Fprintf(w, `{"model":"d06-office-v2","choices":[{"message":{"role":"assistant","content":"VERSION-TWO-LATER-SECRET-CONTENT"}}]}`)
		case 3:
			fmt.Fprintf(w, `{"model":"d06-office-v3","choices":[{"message":{"role":"assistant","content":"VERSION-THREE-LATER-SECRET-CONTENT"}}]}`)
		case 5:
			fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":"VERSION-TWO-LATER-SECRET-CONTENT"}}]}`)
		case 6:
			fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":"VERSION-FOUR-WRITE-ONLY-RESUME-CONTENT"}}]}`)
		default:
			fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":"STAFF-DRAFT-CONTENT"}}]}`)
		}
	}))
	t.Cleanup(server.Close)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d06EnableBots(t, d)
	pasuProjectSetupRoutes(t, d, server, "d06-office-conn", 1, "d06-office", "d06-office-v2", "d06-office-v3")
	office := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "office", "title": "D06 replay project", "instructions": "Draft the synthetic office note.",
	}).json
	officePath := "/api/v1/pasu/projects/" + str(t, office, "id")
	body := map[string]any{
		"title": "Office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}

	writeOnly := d.token(map[string]any{"name": "d06-draft-write-only", "scopes": []string{"pasu_projects:write", "pasu_bots:write", "files:read"}})
	first := writeOnly.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-write-only-draft")
	if first.code != http.StatusCreated {
		t.Fatalf("write-only create: %d %s", first.code, first.body)
	}
	if got := d06DraftVersionContents(t, first.json)[1]; got != "VERSION-ONE-AUTHORIZED-CONTENT" {
		t.Fatalf("write-only create version 1 content: %v", first.json)
	}
	if calls.Load() != 1 {
		t.Fatalf("write-only create provider calls: %d", calls.Load())
	}
	draftID := str(t, first.json, "id")
	firstVersions := d06DraftVersions(t, first.json)
	if len(firstVersions) != 1 || int64(num(t, firstVersions[0], "version")) != 1 {
		t.Fatalf("write-only create versions: %v", first.json)
	}
	v1SHA := str(t, firstVersions[0], "sha256")
	v1Author := str(t, firstVersions[0], "author_id")
	v1Model := str(t, firstVersions[0], "model")
	v1Created := str(t, firstVersions[0], "created_at")
	v1Updated := str(t, first.json, "updated_at")

	resumed := d.staff.must(http.StatusOK, "POST", officePath+"/drafts/"+draftID+"/resume", map[string]any{
		"prompt":        "Continue the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office-v2",
	}).json
	if got := d06DraftVersionContents(t, resumed)[2]; got != "VERSION-TWO-LATER-SECRET-CONTENT" {
		t.Fatalf("staff resume version 2 content: %v", resumed)
	}
	v2 := d06DraftVersions(t, resumed)
	var v2Rec map[string]any
	for _, ver := range v2 {
		if int64(num(t, ver, "version")) == 2 {
			v2Rec = ver
		}
	}
	if v2Rec == nil {
		t.Fatalf("staff resume missing version 2: %v", resumed)
	}

	resumed3 := d.staff.must(http.StatusOK, "POST", officePath+"/drafts/"+draftID+"/resume", map[string]any{
		"prompt":        "Continue the synthetic office note again.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office-v3",
	}).json
	if got := d06DraftVersionContents(t, resumed3)[3]; got != "VERSION-THREE-LATER-SECRET-CONTENT" {
		t.Fatalf("staff resume version 3 content: %v", resumed3)
	}
	var v3Rec map[string]any
	for _, ver := range d06DraftVersions(t, resumed3) {
		if int64(num(t, ver, "version")) == 3 {
			v3Rec = ver
		}
	}
	if v3Rec == nil {
		t.Fatalf("staff resume missing version 3: %v", resumed3)
	}
	if calls.Load() != 3 {
		t.Fatalf("provider calls after versions 2 and 3: %d", calls.Load())
	}

	replay := writeOnly.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-write-only-draft")
	if replay.code != http.StatusCreated || str(t, replay.json, "id") != draftID {
		t.Fatalf("write-only replay: %d %s", replay.code, replay.body)
	}
	if calls.Load() != 3 {
		t.Fatalf("write-only replay called the provider again: %d", calls.Load())
	}
	if int64(num(t, replay.json, "current_version")) != 1 {
		t.Fatalf("write-only replay current_version: %v", replay.json)
	}
	replayedVersions := d06DraftVersions(t, replay.json)
	if len(replayedVersions) != 1 || int64(num(t, replayedVersions[0], "version")) != 1 {
		t.Fatalf("write-only replay versions: %v", replay.json)
	}
	replayed := d06DraftVersionContents(t, replay.json)
	if replayed[1] != "VERSION-ONE-AUTHORIZED-CONTENT" {
		t.Fatalf("write-only replay lost authorized version 1 content: %v", replay.json)
	}
	if str(t, replay.json, "updated_at") != v1Updated || str(t, replay.json, "created_at") != str(t, first.json, "created_at") ||
		str(t, replay.json, "state") != str(t, first.json, "state") || str(t, replay.json, "title") != str(t, first.json, "title") {
		t.Fatalf("write-only replay drifted from the version 1 snapshot: first=%v replay=%v", first.json, replay.json)
	}
	if str(t, replayedVersions[0], "sha256") != v1SHA || str(t, replayedVersions[0], "author_id") != v1Author ||
		str(t, replayedVersions[0], "model") != v1Model || str(t, replayedVersions[0], "created_at") != v1Created {
		t.Fatalf("write-only replay version 1 metadata drifted: %v", replayedVersions[0])
	}
	v2Author := str(t, v2Rec, "author_id")
	v3Author := str(t, v3Rec, "author_id")
	v2Model := str(t, v2Rec, "model")
	v3Model := str(t, v3Rec, "model")
	laterAuthors := []string{}
	if v2Author != v1Author {
		laterAuthors = append(laterAuthors, v2Author)
	}
	if v3Author != v1Author && v3Author != v2Author {
		laterAuthors = append(laterAuthors, v3Author)
	}
	laterModels := []string{}
	if v2Model != v1Model {
		laterModels = append(laterModels, v2Model)
	}
	if v3Model != v1Model && v3Model != v2Model {
		laterModels = append(laterModels, v3Model)
	}
	d06AssertBodyOmits(t, replay.body, "write-only replay",
		"VERSION-TWO-LATER-SECRET-CONTENT",
		"VERSION-THREE-LATER-SECRET-CONTENT",
		str(t, v2Rec, "sha256"),
		str(t, v3Rec, "sha256"),
		str(t, v2Rec, "created_at"),
		str(t, v3Rec, "created_at"),
		str(t, resumed, "updated_at"),
		str(t, resumed3, "updated_at"),
	)
	d06AssertBodyOmits(t, replay.body, "write-only replay later author", laterAuthors...)
	d06AssertBodyOmits(t, replay.body, "write-only replay later model", laterModels...)
	if strings.Contains(replay.body, "VERSION-TWO-LATER-SECRET-CONTENT") {
		t.Fatalf("write-only replay leaked later version content: %s", replay.body)
	}

	reader := d.token(map[string]any{"name": "d06-draft-reader", "scopes": []string{"pasu_projects:read"}})
	listed := reader.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	readerDraft := d06FindDraft(t, listed, draftID)
	if int64(num(t, readerDraft, "current_version")) != 3 || len(d06DraftVersions(t, readerDraft)) != 3 {
		t.Fatalf("reader with pasu_projects:read hid later versions: %v", readerDraft)
	}
	staffListed := d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	staffDraft := d06FindDraft(t, staffListed, draftID)
	staffContentsNow := d06DraftVersionContents(t, staffDraft)
	if int64(num(t, staffDraft, "current_version")) != 3 || staffContentsNow[1] != "VERSION-ONE-AUTHORIZED-CONTENT" ||
		staffContentsNow[2] != "VERSION-TWO-LATER-SECRET-CONTENT" || staffContentsNow[3] != "VERSION-THREE-LATER-SECRET-CONTENT" {
		t.Fatalf("staff reader hid later versions: %v", staffDraft)
	}

	staffBody := map[string]any{
		"title": "Staff note", "prompt": "Write the staff synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}
	staffFirst := d.staff.do("POST", officePath+"/runs", staffBody, "Idempotency-Key", "d06-staff-draft")
	if staffFirst.code != http.StatusCreated {
		t.Fatalf("staff create: %d %s", staffFirst.code, staffFirst.body)
	}
	staffDraftID := str(t, staffFirst.json, "id")
	d.staff.must(http.StatusOK, "POST", officePath+"/drafts/"+staffDraftID+"/resume", map[string]any{
		"prompt":        "Continue the staff synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	})
	staffReplay := d.staff.do("POST", officePath+"/runs", staffBody, "Idempotency-Key", "d06-staff-draft")
	if staffReplay.code != http.StatusCreated || str(t, staffReplay.json, "id") != staffDraftID {
		t.Fatalf("staff replay: %d %s", staffReplay.code, staffReplay.body)
	}
	staffContents := d06DraftVersionContents(t, staffReplay.json)
	if staffContents[1] == "" || staffContents[2] != "VERSION-TWO-LATER-SECRET-CONTENT" {
		t.Fatalf("staff replay hid later versions: %v", staffReplay.json)
	}

	scopedResume := writeOnly.must(http.StatusOK, "POST", officePath+"/drafts/"+draftID+"/resume", map[string]any{
		"prompt":        "Resume without project read scope.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	})
	resumeContents := d06DraftVersionContents(t, scopedResume.json)
	current := int64(num(t, scopedResume.json, "current_version"))
	if resumeContents[current] != "VERSION-FOUR-WRITE-ONLY-RESUME-CONTENT" {
		t.Fatalf("write-only resume hid the version generated by this request: %v", scopedResume.json)
	}
	if resumeContents[1] != "" || strings.Contains(scopedResume.body, "VERSION-ONE-AUTHORIZED-CONTENT") {
		t.Fatalf("write-only resume leaked a prior version: %s", scopedResume.body)
	}
	if resumeContents[2] != "" {
		t.Fatalf("write-only resume leaked a later shared version: %s", scopedResume.body)
	}
	if resumeContents[3] != "" || strings.Contains(scopedResume.body, "VERSION-THREE-LATER-SECRET-CONTENT") {
		t.Fatalf("write-only resume leaked version 3: %s", scopedResume.body)
	}
	if len(d06DraftVersions(t, scopedResume.json)) != 1 {
		t.Fatalf("write-only resume returned extra versions: %v", scopedResume.json)
	}
	d06AssertBodyOmits(t, scopedResume.body, "write-only resume",
		str(t, v2Rec, "sha256"),
		str(t, v3Rec, "sha256"),
		"VERSION-TWO-LATER-SECRET-CONTENT",
		"VERSION-THREE-LATER-SECRET-CONTENT",
	)
}

func d06OfficeDraftProject(t *testing.T, contents ...string) (*docs, string) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-office"}]}`))
			return
		}
		n := int(calls.Add(1))
		content := "STAFF-DRAFT-CONTENT"
		if n >= 1 && n <= len(contents) {
			content = contents[n-1]
		}
		fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":%q}}]}`, content)
	}))
	t.Cleanup(server.Close)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d06EnableBots(t, d)
	pasuProjectSetupRoutes(t, d, server, "d06-office-conn", 1, "d06-office")
	office := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "office", "title": "D06 write-only metadata project", "instructions": "Draft the synthetic office note.",
	}).json
	return d, "/api/v1/pasu/projects/" + str(t, office, "id")
}

func d06OfficeRunBody() map[string]any {
	return map[string]any{
		"title": "Office note", "prompt": "Write the synthetic office note.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}
}

func d06OfficeResume(t *testing.T, c *client, officePath, draftID, prompt string) resp {
	t.Helper()
	return c.do("POST", officePath+"/drafts/"+draftID+"/resume", map[string]any{
		"prompt": prompt, "connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	})
}

func d06PromoteDraft(t *testing.T, d *docs, c *client, officePath, draftID string, draftVersion int64) resp {
	t.Helper()
	curVer := num(t, d.staff.must(http.StatusOK, "GET", officePath, nil).json, "version")
	return c.do("POST", officePath+"/drafts/"+draftID+"/promote", map[string]any{
		"version": curVer, "draft_version": draftVersion,
	})
}

func d06AssertPromotionPresent(t *testing.T, draft map[string]any, label string) {
	t.Helper()
	if str(t, draft, "state") != "promoted" {
		t.Fatalf("%s state: %v", label, draft)
	}
	for _, key := range []string{"promoted_file_id", "promoted_version_id", "promoted_by", "promoted_at"} {
		if str(t, draft, key) == "" {
			t.Fatalf("%s missing %s: %v", label, key, draft)
		}
	}
}

func d06AssertPromotionAbsent(t *testing.T, draft map[string]any, body, label string) {
	t.Helper()
	if str(t, draft, "state") != "draft" {
		t.Fatalf("%s leaked promoted state: %v", label, draft)
	}
	for _, key := range []string{"promoted_file_id", "promoted_version_id", "promoted_by", "promoted_at"} {
		if _, ok := draft[key]; ok && fmt.Sprint(draft[key]) != "" && fmt.Sprint(draft[key]) != "<nil>" {
			t.Fatalf("%s leaked %s: %v", label, key, draft)
		}
	}
	d06AssertBodyOmits(t, body, label, `"state":"promoted"`, `"promoted_file_id"`, `"promoted_version_id"`, `"promoted_by"`, `"promoted_at"`)
}

func TestPGD06WriteOnlyPromotionKeepsSchemaCurrentVersion(t *testing.T) {
	d, officePath := d06OfficeDraftProject(t,
		"VERSION-ONE-AUTHORIZED-CONTENT",
		"VERSION-TWO-LATER-SECRET-CONTENT",
		"VERSION-THREE-LATER-SECRET-CONTENT",
		"VERSION-FOUR-LATER-SECRET-CONTENT",
	)
	writeOnly := d.token(map[string]any{"name": "d06-promote-write-only", "scopes": []string{"pasu_projects:write", "pasu_bots:write", "files:read"}})
	promoteOnly := d.token(map[string]any{"name": "d06-promote-files-write", "scopes": []string{"pasu_projects:write", "files:write"}})
	first := writeOnly.do("POST", officePath+"/runs", d06OfficeRunBody(), "Idempotency-Key", "d06-write-only-promote")
	if first.code != http.StatusCreated {
		t.Fatalf("write-only create: %d %s", first.code, first.body)
	}
	draftID := str(t, first.json, "id")
	for _, prompt := range []string{"Continue to version 2.", "Continue to version 3.", "Continue to version 4."} {
		resumed := d06OfficeResume(t, d.staff, officePath, draftID, prompt)
		if resumed.code != http.StatusOK {
			t.Fatalf("staff resume: %d %s", resumed.code, resumed.body)
		}
	}
	staffDraft := d06FindDraft(t, d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json, draftID)
	if int64(num(t, staffDraft, "current_version")) != 4 || len(d06DraftVersions(t, staffDraft)) != 4 {
		t.Fatalf("staff four-version draft: %v", staffDraft)
	}

	promoted := d06PromoteDraft(t, d, promoteOnly, officePath, draftID, 3)
	if promoted.code != http.StatusOK {
		t.Fatalf("write-only promotion: %d %s", promoted.code, promoted.body)
	}
	draft, _ := promoted.json["draft"].(map[string]any)
	if draft == nil {
		t.Fatalf("write-only promotion missing draft: %s", promoted.body)
	}
	if got := int64(num(t, draft, "current_version")); got != 4 || got < 1 {
		t.Fatalf("write-only promotion current_version: %v", draft)
	}
	d06AssertPromotionPresent(t, draft, "write-only promotion")
	if str(t, promoted.json, "promoted_file_id") == "" || str(t, promoted.json, "promoted_version_id") == "" {
		t.Fatalf("write-only promotion omitted top-level file ids: %s", promoted.body)
	}
	d06AssertBodyOmits(t, promoted.body, "write-only promotion",
		"VERSION-ONE-AUTHORIZED-CONTENT",
		"VERSION-TWO-LATER-SECRET-CONTENT",
		"VERSION-THREE-LATER-SECRET-CONTENT",
		"VERSION-FOUR-LATER-SECRET-CONTENT",
	)

	reader := d.token(map[string]any{"name": "d06-promote-reader", "scopes": []string{"pasu_projects:read"}})
	readerDraft := d06FindDraft(t, reader.must(http.StatusOK, "GET", officePath+"/drafts", nil).json, draftID)
	if int64(num(t, readerDraft, "current_version")) != 4 || len(d06DraftVersions(t, readerDraft)) != 4 {
		t.Fatalf("reader hid versions after promotion: %v", readerDraft)
	}
	d06AssertPromotionPresent(t, readerDraft, "reader after promotion")
	staffAfter := d06FindDraft(t, d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json, draftID)
	d06AssertPromotionPresent(t, staffAfter, "staff after promotion")
	if d06DraftVersionContents(t, staffAfter)[3] != "VERSION-THREE-LATER-SECRET-CONTENT" {
		t.Fatalf("staff lost promoted version content: %v", staffAfter)
	}
}

func TestPGD06WriteOnlyResumeAfterPromotionHidesPromotionMetadata(t *testing.T) {
	d, officePath := d06OfficeDraftProject(t,
		"VERSION-ONE-AUTHORIZED-CONTENT",
		"VERSION-TWO-LATER-SECRET-CONTENT",
		"VERSION-THREE-LATER-SECRET-CONTENT",
		"VERSION-FOUR-LATER-SECRET-CONTENT",
		"VERSION-FIVE-WRITE-ONLY-RESUME-CONTENT",
	)
	writeOnly := d.token(map[string]any{"name": "d06-resume-write-only", "scopes": []string{"pasu_projects:write", "pasu_bots:write", "files:read"}})
	first := writeOnly.do("POST", officePath+"/runs", d06OfficeRunBody(), "Idempotency-Key", "d06-write-only-resume-promote")
	if first.code != http.StatusCreated {
		t.Fatalf("write-only create: %d %s", first.code, first.body)
	}
	draftID := str(t, first.json, "id")
	for _, prompt := range []string{"Continue to version 2.", "Continue to version 3.", "Continue to version 4."} {
		resumed := d06OfficeResume(t, d.staff, officePath, draftID, prompt)
		if resumed.code != http.StatusOK {
			t.Fatalf("staff resume: %d %s", resumed.code, resumed.body)
		}
	}
	promoted := d06PromoteDraft(t, d, d.staff, officePath, draftID, 3)
	if promoted.code != http.StatusOK {
		t.Fatalf("staff promotion: %d %s", promoted.code, promoted.body)
	}
	staffPromoted, _ := promoted.json["draft"].(map[string]any)
	d06AssertPromotionPresent(t, staffPromoted, "staff promotion")

	resumed := d06OfficeResume(t, writeOnly, officePath, draftID, "Resume without project read scope after promotion.")
	if resumed.code != http.StatusOK {
		t.Fatalf("write-only resume after promotion: %d %s", resumed.code, resumed.body)
	}
	if int64(num(t, resumed.json, "current_version")) != 5 {
		t.Fatalf("write-only resume current_version: %v", resumed.json)
	}
	versions := d06DraftVersions(t, resumed.json)
	if len(versions) != 1 || int64(num(t, versions[0], "version")) != 5 {
		t.Fatalf("write-only resume versions: %v", resumed.json)
	}
	if d06DraftVersionContents(t, resumed.json)[5] != "VERSION-FIVE-WRITE-ONLY-RESUME-CONTENT" {
		t.Fatalf("write-only resume hid the version generated by this request: %v", resumed.json)
	}
	d06AssertPromotionAbsent(t, resumed.json, resumed.body, "write-only resume after promotion")
	d06AssertBodyOmits(t, resumed.body, "write-only resume after promotion",
		"VERSION-ONE-AUTHORIZED-CONTENT",
		"VERSION-TWO-LATER-SECRET-CONTENT",
		"VERSION-THREE-LATER-SECRET-CONTENT",
		"VERSION-FOUR-LATER-SECRET-CONTENT",
	)

	staffAfter := d06FindDraft(t, d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json, draftID)
	if int64(num(t, staffAfter, "current_version")) != 5 || len(d06DraftVersions(t, staffAfter)) != 5 {
		t.Fatalf("staff lost versions after write-only resume: %v", staffAfter)
	}
	d06AssertPromotionPresent(t, staffAfter, "staff after write-only resume")
	reader := d.token(map[string]any{"name": "d06-resume-reader", "scopes": []string{"pasu_projects:read"}})
	readerDraft := d06FindDraft(t, reader.must(http.StatusOK, "GET", officePath+"/drafts", nil).json, draftID)
	d06AssertPromotionPresent(t, readerDraft, "reader after write-only resume")
}

func TestPGD06WriteOnlyReplayAfterPromotionKeepsOriginalSnapshot(t *testing.T) {
	d, officePath := d06OfficeDraftProject(t,
		"VERSION-ONE-AUTHORIZED-CONTENT",
		"VERSION-TWO-LATER-SECRET-CONTENT",
		"VERSION-THREE-LATER-SECRET-CONTENT",
	)
	writeOnly := d.token(map[string]any{"name": "d06-replay-write-only", "scopes": []string{"pasu_projects:write", "pasu_bots:write", "files:read"}})
	body := d06OfficeRunBody()
	first := writeOnly.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-write-only-replay-promote")
	if first.code != http.StatusCreated {
		t.Fatalf("write-only create: %d %s", first.code, first.body)
	}
	draftID := str(t, first.json, "id")
	v1Updated := str(t, first.json, "updated_at")
	firstVersions := d06DraftVersions(t, first.json)
	if len(firstVersions) != 1 {
		t.Fatalf("write-only create versions: %v", first.json)
	}
	for _, prompt := range []string{"Continue to version 2.", "Continue to version 3."} {
		resumed := d06OfficeResume(t, d.staff, officePath, draftID, prompt)
		if resumed.code != http.StatusOK {
			t.Fatalf("staff resume: %d %s", resumed.code, resumed.body)
		}
	}
	promoted := d06PromoteDraft(t, d, d.staff, officePath, draftID, 3)
	if promoted.code != http.StatusOK {
		t.Fatalf("staff promotion: %d %s", promoted.code, promoted.body)
	}
	staffPromoted, _ := promoted.json["draft"].(map[string]any)
	d06AssertPromotionPresent(t, staffPromoted, "staff promotion")

	replay := writeOnly.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-write-only-replay-promote")
	if replay.code != http.StatusCreated || str(t, replay.json, "id") != draftID {
		t.Fatalf("write-only replay after promotion: %d %s", replay.code, replay.body)
	}
	if int64(num(t, replay.json, "current_version")) != 1 {
		t.Fatalf("write-only replay current_version: %v", replay.json)
	}
	replayedVersions := d06DraftVersions(t, replay.json)
	if len(replayedVersions) != 1 || int64(num(t, replayedVersions[0], "version")) != 1 {
		t.Fatalf("write-only replay versions: %v", replay.json)
	}
	if d06DraftVersionContents(t, replay.json)[1] != "VERSION-ONE-AUTHORIZED-CONTENT" {
		t.Fatalf("write-only replay lost authorized version 1 content: %v", replay.json)
	}
	if str(t, replay.json, "updated_at") != v1Updated || str(t, replay.json, "created_at") != str(t, first.json, "created_at") ||
		str(t, replay.json, "title") != str(t, first.json, "title") {
		t.Fatalf("write-only replay drifted from the version 1 snapshot: first=%v replay=%v", first.json, replay.json)
	}
	d06AssertPromotionAbsent(t, replay.json, replay.body, "write-only replay after promotion")
	d06AssertBodyOmits(t, replay.body, "write-only replay after promotion",
		"VERSION-TWO-LATER-SECRET-CONTENT",
		"VERSION-THREE-LATER-SECRET-CONTENT",
	)

	staffAfter := d06FindDraft(t, d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json, draftID)
	if int64(num(t, staffAfter, "current_version")) != 3 || len(d06DraftVersions(t, staffAfter)) != 3 {
		t.Fatalf("staff hid later versions after replay: %v", staffAfter)
	}
	d06AssertPromotionPresent(t, staffAfter, "staff after write-only replay")
}

func TestPGD06DisconnectedStageDispatchSettlesOrOffersResume(t *testing.T) {
	f, entered, _, _ := d06HoldAssistant(t)
	d := f.d
	d06EnableBots(t, d)
	_, run, stage1, _, _ := d06AssistantPlan(t, f)
	runID := str(t, run, "id")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = d06CancelableJSON(t, d.admin, ctx, "/api/v1/pasu/assistant/stages/"+stage1+"/execute", map[string]any{
			"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
		})
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("stage dispatch never reached the provider")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("cancelled stage request did not return")
	}

	deadline := time.Now().Add(8 * time.Second)
	var live map[string]any
	var stage map[string]any
	for {
		live = d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
		stage = live["stages"].([]any)[0].(map[string]any)
		if stage["state"] != "running" || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if stage["state"] == "running" {
		if _, err := d.app.Pool.ExecContext(context.Background(), `UPDATE pasu_assistant_stage_states
			SET updated_at=$2 WHERE stage_id=$1`, stage1, time.Now().Add(-11*time.Minute).UnixMicro()); err != nil {
			t.Fatal(err)
		}
		page = d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
		if strings.Contains(page, "being worked on") || !strings.Contains(page, "Carry on where it stopped") {
			t.Fatalf("disconnected running stage stayed stuck after lease expiry: %s", page)
		}
		resumed := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage1+"/resume", map[string]any{
			"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
		})
		if resumed.code != http.StatusOK {
			t.Fatalf("resume after expired disconnected lease: %d %s", resumed.code, resumed.body)
		}
		return
	}
	if stage["state"] != "failed" {
		t.Fatalf("disconnected stage settled to unexpected state: %v", live)
	}
	if strings.Contains(page, "being worked on") {
		t.Fatalf("disconnected stage stayed on dispatching: %s", page)
	}
	if !strings.Contains(page, "Try this step again") && !strings.Contains(page, "Carry on where it stopped") {
		t.Fatalf("disconnected stage offered no recovery control: %s", page)
	}
}

func TestPGD06ExpiredRunningLeaseOffersResumeWithoutRestart(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d06EnableBots(t, d)
	_, run, stage1, _, _ := d06AssistantPlan(t, f)
	runID := str(t, run, "id")

	started := pasuAssistantExecute(t, f, d.admin, stage1, pasuAssistantModelA)
	if started.code != http.StatusOK {
		t.Fatalf("first execute: %d %s", started.code, started.body)
	}

	cpID, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	expiredAt := time.Now().Add(-11 * time.Minute).UnixMicro()
	if _, err := d.app.Pool.ExecContext(context.Background(), `UPDATE pasu_assistant_stage_states
		SET state='running', attempt=attempt+1, lease_revision=lease_revision+1, checkpoint_id=$2, updated_at=$3
		WHERE stage_id=$1`, stage1, cpID, expiredAt); err != nil {
		t.Fatal(err)
	}
	if _, err := d.app.Pool.ExecContext(context.Background(), `INSERT INTO pasu_assistant_checkpoints
		(id,run_id,stage_id,attempt,actor,created_at,outcome) VALUES ($1,$2,$3,
		(SELECT attempt FROM pasu_assistant_stage_states WHERE stage_id=$3),$4,$5,'started')`,
		cpID, runID, stage1, d.adminID, expiredAt); err != nil {
		t.Fatal(err)
	}

	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if strings.Contains(page, "being worked on") || !strings.Contains(page, "Carry on where it stopped") {
		t.Fatalf("expired running lease stayed stuck on dispatching: %s", page)
	}
	resumed := d.admin.do("POST", "/api/v1/pasu/assistant/stages/"+stage1+"/resume", map[string]any{
		"connection_id": f.connID, "connection_revision": 1, "model": pasuAssistantModelA,
	})
	if resumed.code != http.StatusOK {
		t.Fatalf("resume of expired running lease: %d %s", resumed.code, resumed.body)
	}
}

func TestPGD06LiveRunningStageHidesResume(t *testing.T) {
	f, entered, release, _ := d06HoldAssistant(t)
	d := f.d
	d06EnableBots(t, d)
	_, run, stage1, _, _ := d06AssistantPlan(t, f)
	runID := str(t, run, "id")

	done := make(chan resp, 1)
	go func() {
		done <- pasuAssistantExecute(t, f, d.admin, stage1, pasuAssistantModelA)
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("live stage never reached the provider")
	}

	live := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID, nil).json
	if live["stages"].([]any)[0].(map[string]any)["state"] != "running" {
		t.Fatalf("live stage was not running: %v", live)
	}
	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(page, "being worked on") || strings.Contains(page, "Carry on where it stopped") {
		t.Fatalf("live running stage offered Resume: %s", page)
	}
	close(release)
	got := <-done
	if got.code != http.StatusOK {
		t.Fatalf("live execute: %d %s", got.code, got.body)
	}
}

func d06LoadProjectRecord(t *testing.T, d *docs, projectID string) pasuProjectRecord {
	t.Helper()
	store, err := d.app.pasuProjectRowsForContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rec, found, err := store.getProject(context.Background(), domain.ID(projectID))
	if err != nil || !found {
		t.Fatalf("load project %s: found=%v err=%v", projectID, found, err)
	}
	return rec
}

func d06ProjectRunByKey(t *testing.T, rec pasuProjectRecord, key string) pasuProjectRunRecord {
	t.Helper()
	for _, run := range rec.Runs {
		if run.IdempotencyKey == key {
			return run
		}
	}
	t.Fatalf("run with idempotency key %q missing: %+v", key, rec.Runs)
	return pasuProjectRunRecord{}
}

func d06HoldFirstOfficeCall(t *testing.T) (*docs, string, <-chan struct{}, chan struct{}, *atomic.Int32) {
	t.Helper()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"d06-office"}]}`))
			return
		}
		n := calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		if n == 1 {
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
		}
		fmt.Fprintf(w, `{"model":"d06-office","choices":[{"message":{"role":"assistant","content":"Office draft %d"}}]}`, n)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d06EnableBots(t, d)
	pasuProjectSetupRoutes(t, d, server, "d06-office-conn", 1, "d06-office")
	runtime := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runtime", nil).json
	policy := runtime["policy"].(map[string]any)
	d.admin.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/policy", map[string]any{
		"expected_version":          policy["version"],
		"max_concurrent_jobs":       4,
		"max_cpu_percent":           100,
		"memory_budget_mb":          policy["memory_budget_mb"],
		"memory_warn_mb":            policy["memory_warn_mb"],
		"vram_budget_mb":            policy["vram_budget_mb"],
		"max_tokens_per_run":        policy["max_tokens_per_run"],
		"max_run_seconds":           policy["max_run_seconds"],
		"max_personal_bots_warning": policy["max_personal_bots_warning"],
		"allowed_tools":             policy["allowed_tools"],
		"allowed_scopes":            policy["allowed_scopes"],
		"allow_background":          policy["allow_background"],
	})
	office := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "office", "title": "D06 concurrent office project", "instructions": "Draft the synthetic office note.",
	}).json
	return d, "/api/v1/pasu/projects/" + str(t, office, "id"), entered, release, &calls
}

func TestPGD06ConcurrentProjectRunKeepsInFlightDraft(t *testing.T) {
	d, officePath, entered, release, calls := d06HoldFirstOfficeCall(t)
	projectID := strings.TrimPrefix(officePath, "/api/v1/pasu/projects/")
	bodyA := map[string]any{
		"title": "Office note A", "prompt": "Write the synthetic office note A.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}
	bodyB := map[string]any{
		"title": "Office note B", "prompt": "Write the synthetic office note B.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}

	doneA := make(chan resp, 1)
	go func() {
		doneA <- d.staff.do("POST", officePath+"/runs", bodyA, "Idempotency-Key", "d06-run-a")
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("run A never reached the provider")
	}

	runB := d.staff.do("POST", officePath+"/runs", bodyB, "Idempotency-Key", "d06-run-b")
	if runB.code != http.StatusCreated {
		t.Fatalf("concurrent valid run B: %d %s", runB.code, runB.body)
	}
	if calls.Load() != 2 {
		t.Fatalf("provider calls after run B: %d", calls.Load())
	}

	failed := d.staff.do("POST", officePath+"/runs", map[string]any{
		"title": "Office note invalid", "prompt": "",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}, "Idempotency-Key", "d06-run-invalid")
	if failed.code == http.StatusCreated {
		t.Fatalf("invalid prompt unexpectedly created a draft: %s", failed.body)
	}
	if calls.Load() != 2 {
		t.Fatalf("invalid prompt called the provider: %d", calls.Load())
	}

	close(release)
	runA := <-doneA
	if runA.code != http.StatusCreated {
		t.Fatalf("run A after concurrent bookkeeping: %d %s", runA.code, runA.body)
	}
	if str(t, runA.json, "title") != "Office note A" {
		t.Fatalf("run A draft title: %v", runA.json)
	}

	listed := d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	drafts, _ := listed["drafts"].([]any)
	if len(drafts) != 2 {
		t.Fatalf("expected drafts from run A and run B, got %v", listed)
	}
	titles := map[string]bool{}
	for _, item := range drafts {
		draft, _ := item.(map[string]any)
		titles[str(t, draft, "title")] = true
	}
	if !titles["Office note A"] || !titles["Office note B"] {
		t.Fatalf("concurrent drafts lost: %v", listed)
	}

	rec := d06LoadProjectRecord(t, d, projectID)
	gotA := d06ProjectRunByKey(t, rec, "d06-run-a")
	gotB := d06ProjectRunByKey(t, rec, "d06-run-b")
	gotInvalid := d06ProjectRunByKey(t, rec, "d06-run-invalid")
	if gotA.State != "completed" || gotA.DraftID == "" {
		t.Fatalf("run A bookkeeping: %+v", gotA)
	}
	if gotB.State != "completed" || gotB.DraftID == "" || string(gotB.DraftID) != str(t, runB.json, "id") {
		t.Fatalf("run B bookkeeping: %+v draft=%v", gotB, runB.json)
	}
	if gotInvalid.State != "failed" {
		t.Fatalf("invalid request bookkeeping: %+v", gotInvalid)
	}

	replayB := d.staff.do("POST", officePath+"/runs", bodyB, "Idempotency-Key", "d06-run-b")
	if replayB.code != http.StatusCreated || str(t, replayB.json, "id") != str(t, runB.json, "id") {
		t.Fatalf("run B replay lost the completed draft: %d %s", replayB.code, replayB.body)
	}
	replayInvalid := d.staff.do("POST", officePath+"/runs", map[string]any{
		"title": "Office note invalid", "prompt": "",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}, "Idempotency-Key", "d06-run-invalid")
	if replayInvalid.code != http.StatusConflict || d06ProjectRunState(t, replayInvalid) != "failed" {
		t.Fatalf("invalid request replay lost failed bookkeeping: %d %s", replayInvalid.code, replayInvalid.body)
	}
}

func TestPGD06ProjectInstructionEditRejectsInFlightDraft(t *testing.T) {
	d, officePath, entered, release, _ := d06HoldFirstOfficeCall(t)
	projectID := strings.TrimPrefix(officePath, "/api/v1/pasu/projects/")
	body := map[string]any{
		"title": "Office note C", "prompt": "Write the synthetic office note C.",
		"connection_id": "d06-office-conn", "connection_revision": 1, "model": "d06-office",
	}

	doneC := make(chan resp, 1)
	go func() {
		doneC <- d.staff.do("POST", officePath+"/runs", body, "Idempotency-Key", "d06-run-c")
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("run C never reached the provider")
	}

	cur := d.staff.must(http.StatusOK, "GET", officePath, nil).json
	d.staff.must(http.StatusOK, "PATCH", officePath, map[string]any{
		"version": num(t, cur, "version"), "instructions": "Draft a different synthetic office note.",
	})

	close(release)
	runC := <-doneC
	if runC.code == http.StatusCreated {
		t.Fatalf("stale run C saved a draft after the instructions changed: %s", runC.body)
	}

	listed := d.staff.must(http.StatusOK, "GET", officePath+"/drafts", nil).json
	if drafts, _ := listed["drafts"].([]any); len(drafts) != 0 {
		t.Fatalf("stale run C persisted a draft: %v", listed)
	}
	rec := d06LoadProjectRecord(t, d, projectID)
	gotC := d06ProjectRunByKey(t, rec, "d06-run-c")
	if gotC.State != "failed" {
		t.Fatalf("stale run C bookkeeping: %+v", gotC)
	}
}
