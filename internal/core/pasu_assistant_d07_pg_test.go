package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasuassist"
)

const (
	d07ListObjective  = "List three items for an inventory test"
	d07DraftObjective = "Draft three synthetic inventory review steps using only the supplied description."
)

func TestPGD07ObjectiveOnlyProposals(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d

	list := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{"objective": d07ListObjective})
	if list.code != http.StatusCreated {
		t.Fatalf("list objective: %d %s", list.code, list.body)
	}
	assertDraftProposal(t, list.json, d07ListObjective)

	draft := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"objective": d07DraftObjective,
	}).json
	assertDraftProposal(t, draft, d07DraftObjective)

	reloaded := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans/"+str(t, list.json, "id"), nil).json
	assertDraftProposal(t, reloaded, d07ListObjective)

	vague := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{"objective": "hello"})
	if vague.code != http.StatusBadRequest || vague.json["message"] != "describe the work, pin an input file, or provide the stage list" {
		t.Fatalf("vague objective: %d %s", vague.code, vague.body)
	}
}

func TestPGD07DraftAndDependentScheduling(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	fixture := pasuassist.DraftThenSchedule("Review the synthetic inventory and propose the follow-up meeting.")
	body := proposeBody(fixture)
	body["matter_id"] = f.matterID

	plan := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", body).json
	assertDraftThenSchedule(t, plan)
	planID := str(t, plan, "id")

	reloaded := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans/"+planID, nil).json
	assertDraftThenSchedule(t, reloaded)
	if reloaded["state"] != "proposed" {
		t.Fatalf("reloaded state: %v", reloaded["state"])
	}

	accepted := d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/plans/"+planID+"/decision",
		map[string]any{"version": num(t, plan, "version"), "decision": "accept"}).json
	if accepted["state"] != "accepted" {
		t.Fatalf("accept: %v", accepted)
	}
	afterAccept := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans/"+planID, nil).json
	if afterAccept["state"] != "accepted" {
		t.Fatalf("accepted state after reload: %v", afterAccept["state"])
	}

	rejectPlan := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", body).json
	rejected := d.admin.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/plans/"+str(t, rejectPlan, "id")+"/decision",
		map[string]any{"version": num(t, rejectPlan, "version"), "decision": "reject"}).json
	if rejected["state"] != "rejected" {
		t.Fatalf("reject: %v", rejected)
	}
	afterReject := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans/"+str(t, rejectPlan, "id"), nil).json
	if afterReject["state"] != "rejected" {
		t.Fatalf("rejected state after reload: %v", afterReject["state"])
	}

	badDep := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"objective": fixture.Objective,
		"matter_id": f.matterID,
		"stages": []map[string]any{
			{"kind": "draft", "title": "Draft", "instructions": "Draft the inventory review.", "depends_on": []int{2}},
			{"kind": "scheduling_proposal", "title": "Schedule", "instructions": "Propose the follow-up meeting."},
		},
	})
	if badDep.code != http.StatusBadRequest || badDep.json["message"] != "a dependency names an earlier stage position only, without duplicates" {
		t.Fatalf("invalid dependency: %d %s", badDep.code, badDep.body)
	}
}

func TestPGD07BotsFormKeepsInputAndPersists(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})

	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	for _, want := range []string{"document_summary", "scheduling_proposal", "draft", "stage_kind"} {
		if !strings.Contains(page, want) {
			t.Fatalf("bots form missing %q: %s", want, page)
		}
	}

	proposeKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	boardForm(t, d.admin, "propose", "bots", url.Values{
		"idempotency_key": {string(proposeKey)},
		"objective":       {d07ListObjective},
		"title":           {"Inventory list"},
	})
	rows := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	if len(rows) != 1 || str(t, rows[0], "title") != "Inventory list" || rows[0]["objective"] != d07ListObjective {
		t.Fatalf("form propose did not persist the inventory plan: %v", rows)
	}
	assertDraftProposal(t, rows[0], d07ListObjective)
	listed := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if !strings.Contains(listed, "Inventory list") || !strings.Contains(listed, d07ListObjective) {
		t.Fatalf("bots tab did not show the persisted plan: %s", listed)
	}

	draftKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	boardForm(t, d.admin, "propose", "bots", url.Values{
		"idempotency_key": {string(draftKey)},
		"objective":       {d07DraftObjective},
		"title":           {"Inventory draft"},
	})
	afterDraft := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	var drafted map[string]any
	for _, row := range afterDraft {
		if str(t, row, "title") == "Inventory draft" {
			drafted = row
			break
		}
	}
	if drafted == nil {
		t.Fatalf("form draft objective did not persist: %v", afterDraft)
	}
	assertDraftProposal(t, drafted, d07DraftObjective)

	failKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	failed := d.admin.do("POST", "/pasu/actions/propose", url.Values{
		"view": {"bots"}, "csrf": {d.admin.csrf},
		"idempotency_key": {string(failKey)},
		"objective":       {"hello"},
		"title":           {"Keep this title"},
	})
	if failed.code != http.StatusBadRequest {
		t.Fatalf("vague form propose: %d %s", failed.code, failed.body)
	}
	if !strings.Contains(failed.body, "hello") || !strings.Contains(failed.body, "Keep this title") {
		t.Fatalf("failed propose lost the submitted input: %s", failed.body)
	}
	if !strings.Contains(failed.body, "describe the work, pin an input file, or provide the stage list") {
		t.Fatalf("failed propose missing recoverable prompt: %s", failed.body)
	}

	stageKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	boardForm(t, d.admin, "propose", "bots", url.Values{
		"idempotency_key":    {string(stageKey)},
		"matter_id":          {f.matterID},
		"objective":          {"Review the synthetic inventory and propose the follow-up meeting."},
		"title":              {"Inventory schedule"},
		"stage_kind":         {"draft", "scheduling_proposal"},
		"stage_title":        {"Draft", "Schedule"},
		"stage_instructions": {"Draft the inventory review.", "Propose the follow-up meeting."},
		"stage_depends_on":   {"", "1"},
	})
	all := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	var staged map[string]any
	for _, row := range all {
		if str(t, row, "title") == "Inventory schedule" {
			staged = row
			break
		}
	}
	if staged == nil {
		t.Fatalf("form stages did not persist: %v", all)
	}
	assertDraftThenSchedule(t, staged)
}

func assertDraftProposal(t *testing.T, plan map[string]any, objective string) {
	t.Helper()
	if plan["objective"] != objective || plan["state"] != "proposed" {
		t.Fatalf("proposal: %v", plan)
	}
	stages, _ := plan["stages"].([]any)
	if len(stages) != 1 {
		t.Fatalf("expected one draft stage: %v", plan["stages"])
	}
	st := stages[0].(map[string]any)
	if st["kind"] != "draft" {
		t.Fatalf("stage kind: %v", st)
	}
}

func assertDraftThenSchedule(t *testing.T, plan map[string]any) {
	t.Helper()
	stages, _ := plan["stages"].([]any)
	if len(stages) != 2 {
		t.Fatalf("expected draft then scheduling: %v", plan["stages"])
	}
	first := stages[0].(map[string]any)
	second := stages[1].(map[string]any)
	if first["kind"] != "draft" || second["kind"] != "scheduling_proposal" {
		t.Fatalf("stage kinds: %v %v", first, second)
	}
	deps, _ := second["depends_on"].([]any)
	if len(deps) != 1 || fmt.Sprint(deps[0]) != "1" {
		t.Fatalf("scheduling dependency: %v", second["depends_on"])
	}
}

func proposeBody(in pasuassist.ProposeInput) map[string]any {
	raw, err := json.Marshal(in)
	if err != nil {
		panic(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		panic(err)
	}
	return body
}
