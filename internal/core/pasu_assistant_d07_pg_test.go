package core

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasuassist"
	xhtml "golang.org/x/net/html"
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

	greeting := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{"objective": "hello there"})
	if greeting.code != http.StatusBadRequest || greeting.json["message"] != "describe the work, pin an input file, or provide the stage list" {
		t.Fatalf("greeting objective: %d %s", greeting.code, greeting.body)
	}
	listed := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	for _, row := range listed {
		if row["objective"] == "hello there" {
			t.Fatalf("greeting objective persisted a plan: %v", row)
		}
	}
}

func TestPGD07SmallTalkObjectivesRejected(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})

	smallTalk := []string{
		"Hello, how are you?",
		"What's up?",
		"How's it going?",
		"hello there",
		"hello",
	}
	for _, objective := range smallTalk {
		api := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{"objective": objective})
		if api.code != http.StatusBadRequest || api.json["message"] != "describe the work, pin an input file, or provide the stage list" {
			t.Fatalf("API small-talk %q: %d %s", objective, api.code, api.body)
		}

		key, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		form := d.admin.do("POST", "/pasu/actions/propose", url.Values{
			"view": {"bots"}, "csrf": {d.admin.csrf},
			"idempotency_key": {string(key)},
			"objective":       {objective},
			"title":           {"Keep small-talk title"},
		})
		if form.code != http.StatusBadRequest {
			t.Fatalf("form small-talk %q: %d %s", objective, form.code, form.body)
		}
		if !strings.Contains(form.body, html.EscapeString(objective)) || !strings.Contains(form.body, "Keep small-talk title") {
			t.Fatalf("form small-talk %q lost the submitted input: %s", objective, form.body)
		}
		if !strings.Contains(form.body, "describe the work, pin an input file, or provide the stage list") {
			t.Fatalf("form small-talk %q missing recoverable prompt: %s", objective, form.body)
		}
	}

	listed := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	for _, row := range listed {
		for _, objective := range smallTalk {
			if row["objective"] == objective {
				t.Fatalf("small-talk objective persisted a plan: %v", row)
			}
		}
	}

	list := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{"objective": d07ListObjective})
	if list.code != http.StatusCreated {
		t.Fatalf("list objective: %d %s", list.code, list.body)
	}
	assertDraftProposal(t, list.json, d07ListObjective)

	draft := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"objective": d07DraftObjective,
	}).json
	assertDraftProposal(t, draft, d07DraftObjective)
}

func TestPGD07CourtesyAndConciseOfficeRequests(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})

	courtesy := []string{
		"Nice to meet you",
		"Good to see you",
		"Hello, how are you?",
		"What's up?",
		"hello there",
		"hello",
		"How is your day?",
		"Hello team",
	}
	for _, objective := range courtesy {
		api := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{"objective": objective})
		if api.code != http.StatusBadRequest || api.json["message"] != "describe the work, pin an input file, or provide the stage list" {
			t.Fatalf("API courtesy %q: %d %s", objective, api.code, api.body)
		}

		key, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		form := d.admin.do("POST", "/pasu/actions/propose", url.Values{
			"view": {"bots"}, "csrf": {d.admin.csrf},
			"idempotency_key": {string(key)},
			"objective":       {objective},
			"title":           {"Keep courtesy title"},
		})
		if form.code != http.StatusBadRequest {
			t.Fatalf("form courtesy %q: %d %s", objective, form.code, form.body)
		}
		if !strings.Contains(form.body, html.EscapeString(objective)) || !strings.Contains(form.body, "Keep courtesy title") {
			t.Fatalf("form courtesy %q lost the submitted input: %s", objective, form.body)
		}
		if !strings.Contains(form.body, "describe the work, pin an input file, or provide the stage list") {
			t.Fatalf("form courtesy %q missing recoverable prompt: %s", objective, form.body)
		}
	}

	listed := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	for _, row := range listed {
		for _, objective := range courtesy {
			if row["objective"] == objective {
				t.Fatalf("courtesy objective persisted a plan: %v", row)
			}
		}
	}

	office := []string{
		"Do payroll",
		"Email team",
		d07ListObjective,
		d07DraftObjective,
	}
	for _, objective := range office {
		api := d.admin.do("POST", "/api/v1/pasu/assistant/plans", map[string]any{"objective": objective})
		if api.code != http.StatusCreated {
			t.Fatalf("API office %q: %d %s", objective, api.code, api.body)
		}
		assertDraftProposal(t, api.json, objective)

		key, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		boardForm(t, d.admin, "propose", "bots", url.Values{
			"idempotency_key": {string(key)},
			"objective":       {objective},
			"title":           {"Office " + objective},
		})
	}

	rows := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	for _, objective := range office {
		foundAPI, foundForm := false, false
		for _, row := range rows {
			if row["objective"] != objective {
				continue
			}
			assertDraftProposal(t, row, objective)
			if str(t, row, "title") == "Office "+objective {
				foundForm = true
			} else {
				foundAPI = true
			}
		}
		if !foundAPI || !foundForm {
			t.Fatalf("office objective %q missing API or form draft: %v", objective, rows)
		}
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

	greetingKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	greeting := d.admin.do("POST", "/pasu/actions/propose", url.Values{
		"view": {"bots"}, "csrf": {d.admin.csrf},
		"idempotency_key": {string(greetingKey)},
		"objective":       {"hello there"},
		"title":           {"Keep greeting title"},
	})
	if greeting.code != http.StatusBadRequest {
		t.Fatalf("greeting form propose: %d %s", greeting.code, greeting.body)
	}
	if !strings.Contains(greeting.body, "hello there") || !strings.Contains(greeting.body, "Keep greeting title") {
		t.Fatalf("failed greeting propose lost the submitted input: %s", greeting.body)
	}
	if !strings.Contains(greeting.body, "describe the work, pin an input file, or provide the stage list") {
		t.Fatalf("failed greeting propose missing recoverable prompt: %s", greeting.body)
	}
	afterGreeting := items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil))
	for _, row := range afterGreeting {
		if row["objective"] == "hello there" {
			t.Fatalf("greeting form propose persisted a plan: %v", row)
		}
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

func TestPGD07FailedProposeKeepsMatterBeyondPickerCap(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})

	oldMatter, _ := d.matter("Hidden beyond picker cap", "", map[string]any{"opened_on": "2022-04-05"})
	d.matter("Newer matter in picker", "", map[string]any{"opened_on": "2026-04-05"})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.max_page_size", map[string]any{"value": 1})

	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots", nil).body
	if strings.Contains(pasuPlanMatterSelect(page), `value="`+oldMatter+`"`) {
		t.Fatalf("initial picker already listed the matter beyond the cap: %s", pasuPlanMatterSelect(page))
	}

	failKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	failed := d.admin.do("POST", "/pasu/actions/propose", url.Values{
		"view": {"bots"}, "csrf": {d.admin.csrf},
		"idempotency_key": {string(failKey)},
		"matter_id":       {oldMatter},
		"objective":       {"hello"},
		"title":           {"Keep capped matter"},
	})
	if failed.code != http.StatusBadRequest {
		t.Fatalf("capped matter form propose: %d %s", failed.code, failed.body)
	}
	if !strings.Contains(pasuPlanMatterSelect(failed.body), `value="`+oldMatter+`" selected`) {
		t.Fatalf("failed propose dropped the selected matter beyond the picker cap: %s", pasuPlanMatterSelect(failed.body))
	}
	if !strings.Contains(failed.body, "Keep capped matter") || !strings.Contains(failed.body, "hello") {
		t.Fatalf("failed propose lost the submitted input: %s", failed.body)
	}

	closed, _ := d.matter("Closed matter beyond picker", "", map[string]any{"opened_on": "2021-04-05"})
	d.admin.must(http.StatusOK, "POST", "/api/v1/matters/"+closed+"/close", map[string]any{"reason": "done", "acknowledge": true})
	closedKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	closedFail := d.admin.do("POST", "/pasu/actions/propose", url.Values{
		"view": {"bots"}, "csrf": {d.admin.csrf},
		"idempotency_key": {string(closedKey)},
		"matter_id":       {closed},
		"objective":       {"hello"},
		"title":           {"Closed matter"},
	})
	if closedFail.code == http.StatusSeeOther {
		t.Fatalf("closed matter propose succeeded: %d %s", closedFail.code, closedFail.body)
	}
	if strings.Contains(pasuPlanMatterSelect(closedFail.body), `value="`+closed+`"`) {
		t.Fatalf("failed propose leaked a closed matter into the picker: %s", pasuPlanMatterSelect(closedFail.body))
	}

	unknown, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	unknownKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	unknownFail := d.admin.do("POST", "/pasu/actions/propose", url.Values{
		"view": {"bots"}, "csrf": {d.admin.csrf},
		"idempotency_key": {string(unknownKey)},
		"matter_id":       {string(unknown)},
		"objective":       {"hello"},
		"title":           {"Unknown matter"},
	})
	if unknownFail.code == http.StatusSeeOther {
		t.Fatalf("unknown matter propose succeeded: %d %s", unknownFail.code, unknownFail.body)
	}
	if strings.Contains(pasuPlanMatterSelect(unknownFail.body), `value="`+string(unknown)+`"`) {
		t.Fatalf("failed propose leaked an unknown matter into the picker: %s", pasuPlanMatterSelect(unknownFail.body))
	}
}

func TestPGD07FailedProposeMatterSwitchUsesEditableSelection(t *testing.T) {
	f := pasuAssistantSetup(t)
	d := f.d
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})

	matterA := f.matterID
	matterB, _ := d.matter("D07 correction matter B", "", map[string]any{"opened_on": "2026-05-06"})

	seedKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	boardForm(t, d.admin, "propose", "bots", url.Values{
		"idempotency_key": {string(seedKey)},
		"matter_id":       {matterA},
		"objective":       {d07ListObjective},
		"title":           {"Seed plan for decide form"},
	})

	initial := d.admin.must(http.StatusOK, "GET", "/pasu?view=bots&matter_id="+matterA, nil).body
	assertProposeFormHasSingleMatter(t, initial, matterA)
	if !strings.Contains(pasuPlanMatterSelect(initial), `value="`+matterA+`" selected`) {
		t.Fatalf("initial bots page did not select matter A: %s", pasuPlanMatterSelect(initial))
	}
	decideFields := pasuFormFields(t, initial, "/pasu/actions/decide")
	if got := decideFields.Get("matter_id"); got != matterA {
		t.Fatalf("decide form lost page matter context: %v", decideFields["matter_id"])
	}

	failKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	failed := d.admin.do("POST", "/pasu/actions/propose", url.Values{
		"view": {"bots"}, "csrf": {d.admin.csrf},
		"idempotency_key": {string(failKey)},
		"matter_id":       {matterA},
		"objective":       {"hello"},
		"title":           {"Keep matter A until corrected"},
	})
	if failed.code != http.StatusBadRequest {
		t.Fatalf("failed propose with matter A: %d %s", failed.code, failed.body)
	}
	assertProposeFormHasSingleMatter(t, failed.body, matterA)
	if !strings.Contains(pasuPlanMatterSelect(failed.body), `value="`+matterA+`" selected`) {
		t.Fatalf("failed propose dropped matter A from the picker: %s", pasuPlanMatterSelect(failed.body))
	}

	corrected := pasuProposeFormFields(t, failed.body)
	switchPasuProposeMatter(t, corrected, matterB)
	corrected.Set("objective", d07ListObjective)
	corrected.Set("title", "Corrected to matter B")
	d.admin.must(http.StatusSeeOther, "POST", "/pasu/actions/propose", corrected)

	var planB map[string]any
	for _, row := range items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil)) {
		if str(t, row, "title") == "Corrected to matter B" {
			planB = row
			break
		}
	}
	if planB == nil {
		t.Fatal("corrected proposal to matter B did not persist")
	}
	if planB["matter_id"] != matterB {
		t.Fatalf("corrected proposal belonged to %v, want matter B %s", planB["matter_id"], matterB)
	}

	failOfficeKey, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	failedOffice := d.admin.do("POST", "/pasu/actions/propose", url.Values{
		"view": {"bots"}, "csrf": {d.admin.csrf},
		"idempotency_key": {string(failOfficeKey)},
		"matter_id":       {matterB},
		"objective":       {"hello"},
		"title":           {"Keep matter B until office"},
	})
	if failedOffice.code != http.StatusBadRequest {
		t.Fatalf("failed propose with matter B: %d %s", failedOffice.code, failedOffice.body)
	}
	assertProposeFormHasSingleMatter(t, failedOffice.body, matterB)

	office := pasuProposeFormFields(t, failedOffice.body)
	switchPasuProposeMatter(t, office, "")
	office.Set("objective", d07DraftObjective)
	office.Set("title", "Corrected to general office")
	d.admin.must(http.StatusSeeOther, "POST", "/pasu/actions/propose", office)

	var officePlan map[string]any
	for _, row := range items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans", nil)) {
		if str(t, row, "title") == "Corrected to general office" {
			officePlan = row
			break
		}
	}
	if officePlan == nil {
		t.Fatal("corrected proposal to general office did not persist")
	}
	if officePlan["matter_id"] != nil {
		t.Fatalf("corrected office proposal belonged to %v, want general office", officePlan["matter_id"])
	}
}

func assertProposeFormHasSingleMatter(t *testing.T, page, want string) {
	t.Helper()
	form := pasuFindForm(t, page, "/pasu/actions/propose")
	hidden := 0
	var walkHidden func(*xhtml.Node)
	walkHidden = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "input" && pasuHTMLAttr(n, "name") == "matter_id" && pasuHTMLAttr(n, "type") == "hidden" {
			hidden++
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walkHidden(c)
		}
	}
	walkHidden(form)
	if hidden != 0 {
		t.Fatalf("propose form emitted %d hidden matter_id inputs: %s", hidden, page)
	}
	fields := pasuFormFieldsFromNode(form)
	if got := fields["matter_id"]; len(got) != 1 || got[0] != want {
		t.Fatalf("propose form matter_id values %v, want [%s]", got, want)
	}
}

func pasuProposeFormFields(t *testing.T, page string) url.Values {
	t.Helper()
	return pasuFormFields(t, page, "/pasu/actions/propose")
}

func switchPasuProposeMatter(t *testing.T, fields url.Values, matter string) {
	t.Helper()
	vals := fields["matter_id"]
	if len(vals) == 0 {
		t.Fatal("propose form submitted no matter_id")
	}
	vals[len(vals)-1] = matter
	fields["matter_id"] = vals
}

func pasuFormFields(t *testing.T, page, action string) url.Values {
	t.Helper()
	return pasuFormFieldsFromNode(pasuFindForm(t, page, action))
}

func pasuFindForm(t *testing.T, page, action string) *xhtml.Node {
	t.Helper()
	doc, err := xhtml.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	var form *xhtml.Node
	var find func(*xhtml.Node)
	find = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "form" && pasuHTMLAttr(n, "action") == action {
			form = n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	if form == nil {
		t.Fatalf("no form posting to %s", action)
	}
	return form
}

func pasuFormFieldsFromNode(form *xhtml.Node) url.Values {
	v := url.Values{}
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			name := pasuHTMLAttr(n, "name")
			switch n.Data {
			case "input":
				if name == "" {
					break
				}
				typ := pasuHTMLAttr(n, "type")
				if typ == "submit" || typ == "button" || typ == "image" || typ == "file" {
					break
				}
				if (typ == "checkbox" || typ == "radio") && !pasuHTMLHasAttr(n, "checked") {
					break
				}
				v.Add(name, pasuHTMLAttr(n, "value"))
			case "textarea":
				if name != "" {
					v.Add(name, pasuHTMLText(n))
				}
			case "select":
				if name != "" {
					v.Add(name, pasuSelectedOption(n))
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(form)
	return v
}

func pasuSelectedOption(sel *xhtml.Node) string {
	var first, selected string
	var sawFirst, sawSelected bool
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "option" {
			val := pasuHTMLAttr(n, "value")
			if !sawFirst {
				first, sawFirst = val, true
			}
			if pasuHTMLHasAttr(n, "selected") {
				selected, sawSelected = val, true
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(sel)
	if sawSelected {
		return selected
	}
	return first
}

func pasuHTMLAttr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func pasuHTMLHasAttr(n *xhtml.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func pasuHTMLText(n *xhtml.Node) string {
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func pasuPlanMatterSelect(body string) string {
	i := strings.Index(body, `id="pasu-plan-matter"`)
	if i < 0 {
		return body
	}
	sel := body[i:]
	if j := strings.Index(sel, "</select>"); j >= 0 {
		return sel[:j]
	}
	return sel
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
