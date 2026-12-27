package doctender

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestD08EffectiveStagesFollowOverridesAndReset(t *testing.T) {
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := reg.Set(ctx, k, v, admin); err != nil {
			t.Fatal(err)
		}
	}
	reset := func(k string) {
		t.Helper()
		if _, err := reg.Reset(ctx, k, admin); err != nil {
			t.Fatal(err)
		}
	}
	r := &Router{Settings: reg}
	set("ai.openai_api_key", "k")
	set("ai.primary_provider", "openai")
	set("ai.primary_fast_model", "fix-fast")
	set("ai.primary_strong_model", "fix-strong")
	stage := func(task string, check bool) StageChoice {
		t.Helper()
		all, err := r.EffectiveStages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range all {
			if s.Task == task && s.Check == check {
				return s
			}
		}
		t.Fatalf("missing stage %s check=%v", task, check)
		return StageChoice{}
	}
	if got := stage(TaskOCR, false); got.Model != "fix-strong" || got.Source != ChoiceInherited {
		t.Fatalf("ocr before change: %+v", got)
	}
	if got := stage(TaskLabeling, false); got.Model != domain.LabelingModel || got.Source != ChoiceInherited {
		t.Fatalf("labeling inherited: %+v", got)
	}
	if got := stage(TaskCategorizing, false); got.Model != domain.LabelingModel || got.Source != ChoiceInherited {
		t.Fatalf("categorizing inherited: %+v", got)
	}
	set("ai.primary_fast_model", "fix-fast-2")
	set("ai.primary_strong_model", "fix-strong-2")
	if got := stage(TaskOCR, false); got.Model != "fix-strong-2" || got.Source != ChoiceInherited {
		t.Fatalf("ocr after fast/strong change: %+v", got)
	}
	if got := stage(TaskLabeling, false); got.Model != domain.LabelingModel {
		t.Fatalf("changing strong rewrote inherited labeling: %+v", got)
	}
	if got := stage(TaskOCR, true); got.Model != "fix-fast-2" || got.Source != ChoiceInherited {
		t.Fatalf("ocr check after fast change: %+v", got)
	}
	set("ai.labeling_model", "fix-label")
	set("ai.categorizing_model", "fix-category")
	if got := stage(TaskLabeling, false); got.Model != "fix-label" || got.Source != ChoiceOverride {
		t.Fatalf("labeling override: %+v", got)
	}
	if got := stage(TaskCategorizing, false); got.Model != "fix-category" || got.Source != ChoiceOverride {
		t.Fatalf("categorizing override: %+v", got)
	}
	set("ai.primary_strong_model", "fix-strong-3")
	if got := stage(TaskLabeling, false); got.Model != "fix-label" || got.Source != ChoiceOverride {
		t.Fatalf("strong change dropped labeling override: %+v", got)
	}
	reset("ai.labeling_model")
	reset("ai.categorizing_model")
	if got := stage(TaskLabeling, false); got.Model != domain.LabelingModel || got.Source != ChoiceInherited {
		t.Fatalf("labeling after reset: %+v", got)
	}
	if got := stage(TaskCategorizing, false); got.Model != domain.LabelingModel || got.Source != ChoiceInherited {
		t.Fatalf("categorizing after reset: %+v", got)
	}
	set("ai.task_overrides", `{"ocr":{"provider":"openai","model":"fix-ocr-override"}}`)
	if got := stage(TaskOCR, false); got.Model != "fix-ocr-override" || got.Source != ChoiceOverride {
		t.Fatalf("ocr task override: %+v", got)
	}
	reset("ai.task_overrides")
	if got := stage(TaskOCR, false); got.Model != "fix-strong-3" || got.Source != ChoiceInherited {
		t.Fatalf("ocr after override reset: %+v", got)
	}
}

func TestD08CallRecordsAndSpendReconcile(t *testing.T) {
	e := newEnvWithLaya(t, false)
	e.set("ai.primary_fast_model", "fix-fast")
	e.set("ai.primary_strong_model", "fix-strong")
	h := e.handler(t)

	beforePage := e.call(h, e.admin, "GET", "/admin/doc-tender", "")
	if beforePage.Code != 200 || !strings.Contains(beforePage.Body.String(), `id="effective-models"`) {
		t.Fatalf("admin page missing effective models: %d", beforePage.Code)
	}
	if !strings.Contains(beforePage.Body.String(), "fix-strong") || !strings.Contains(beforePage.Body.String(), domain.LabelingModel) {
		t.Fatalf("effective models not rendered:\n%s", beforePage.Body.String())
	}

	first := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	assertCallModel(t, e, first.ID, TaskLabeling, domain.LabelingModel)
	assertCallModel(t, e, first.ID, TaskCategorizing, domain.LabelingModel)
	hist := callModels(t, e, first.ID)

	e.set("ai.primary_fast_model", "fix-fast-2")
	e.set("ai.primary_strong_model", "fix-strong-2")
	if rt, err := e.router.Route(e.ctx, TaskLabeling, false); err != nil || rt.Model != domain.LabelingModel {
		t.Fatalf("labeling after strong change: %v %v", rt, err)
	}
	if rt, err := e.router.Route(e.ctx, TaskOCR, false); err != nil || rt.Model != "fix-strong-2" {
		t.Fatalf("ocr after strong change: %v %v", rt, err)
	}

	e.set("ai.labeling_model", "fix-label")
	e.set("ai.categorizing_model", "fix-category")
	second := e.upload(e.staff, e.open, "letter.txt", "text/plain", []byte("LETTER TO THE COURT\nSigned by Casey Sample on 2026-10-05.\n"))
	e.drain()
	assertCallModel(t, e, second.ID, TaskLabeling, "fix-label")
	assertCallModel(t, e, second.ID, TaskCategorizing, "fix-category")

	if _, err := e.reg.Reset(e.ctx, "ai.labeling_model", e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.Reset(e.ctx, "ai.categorizing_model", e.admin); err != nil {
		t.Fatal(err)
	}
	third := e.upload(e.staff, e.open, "notice.txt", "text/plain", []byte(motion))
	e.drain()
	assertCallModel(t, e, third.ID, TaskLabeling, domain.LabelingModel)
	assertCallModel(t, e, third.ID, TaskCategorizing, domain.LabelingModel)
	if got := callModels(t, e, first.ID); strings.Join(got, ",") != strings.Join(hist, ",") {
		t.Fatalf("historical call records changed: %v then %v", hist, got)
	}

	afterPage := e.call(h, e.admin, "GET", "/admin/doc-tender", "")
	if !strings.Contains(afterPage.Body.String(), domain.LabelingModel) || !strings.Contains(afterPage.Body.String(), "inherited") {
		t.Fatalf("admin page after reset:\n%s", afterPage.Body.String())
	}

	// Unpriced calls keep their tokens and are not reported as zero spend.
	unpriced := fileSpend(t, e, first.ID)
	if unpriced.PromptTokens == 0 || unpriced.UnpricedCalls == 0 || unpriced.CostCents != 0 {
		t.Fatalf("unpriced file %+v", unpriced)
	}
	page := e.call(h, e.admin, "GET", "/admin/doc-tender", "")
	if !strings.Contains(page.Body.String(), "unpriced") {
		t.Fatalf("spend page hides unpriced work:\n%s", page.Body.String())
	}

	e.set("ai.model_prices", `{"`+domain.LabelingModel+`":{"input":0,"output":0},"fix-strong":{"input":0,"output":0},"fix-strong-2":{"input":0,"output":0},"fix-fast":{"input":0,"output":0},"fix-fast-2":{"input":0,"output":0}}`)
	freeFile := e.upload(e.staff, e.second, "free.txt", "text/plain", []byte(motion))
	e.drain()
	free := fileSpend(t, e, freeFile.ID)
	if free.FreeCalls == 0 || free.CostCents != 0 {
		t.Fatalf("free file %+v", free)
	}

	e.set("ai.model_prices", `{"`+domain.LabelingModel+`":{"input":1000000,"output":2000000},"fix-strong-2":{"input":1000000,"output":2000000},"fix-label":{"input":1000000,"output":2000000},"fix-category":{"input":1000000,"output":2000000}}`)
	pricedFile := e.upload(e.staff, e.second, "priced.txt", "text/plain", []byte(motion))
	e.drain()
	priced := fileSpend(t, e, pricedFile.ID)
	if priced.PricedCalls == 0 || priced.CostCents == 0 {
		t.Fatalf("priced file %+v", priced)
	}
	assertLoggedCost(t, e, pricedFile.ID)

	e.set("ai.model_prices", `{"fix-strong-2":{"input":1000000,"output":2000000}}`)
	mixedFile := e.upload(e.staff, e.second, "mixed.pdf", "application/pdf", scannedPDF(t, 1))
	e.drain()
	mixed := fileSpend(t, e, mixedFile.ID)
	if mixed.UnpricedCalls == 0 || mixed.PricedCalls == 0 {
		t.Fatalf("mixed file %+v", mixed)
	}
	if mixed.CostCents == 0 {
		t.Fatal("mixed spend hid the priced OCR cost")
	}
	secondSpend, err := e.svc.Spend(e.ctx, e.admin, SpendQuery{MatterID: e.second})
	if err != nil {
		t.Fatal(err)
	}
	var sawMixed bool
	for _, row := range secondSpend {
		if row.Pricing == "mixed, includes unpriced" || (row.UnpricedCalls > 0 && row.PricedCalls > 0) {
			sawMixed = true
		}
	}
	if !sawMixed {
		t.Fatalf("second matter spend did not reconcile mixed pricing: %+v", secondSpend)
	}

	rows, err := e.svc.Spend(e.ctx, e.admin, SpendQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var callSum, costSum int64
	for _, row := range rows {
		callSum += int64(row.Calls)
		costSum += row.CostCents
	}
	var logCalls, logCost int64
	if err := e.pool.QueryRowContext(e.ctx, `SELECT COUNT(*), COALESCE(SUM(cost_cents),0) FROM ai_call_log`).Scan(&logCalls, &logCost); err != nil {
		t.Fatal(err)
	}
	if callSum != logCalls || costSum != logCost {
		t.Fatalf("spend calls/cost %d/%d, log %d/%d", callSum, costSum, logCalls, logCost)
	}

	skipped := e.upload(e.staff, e.closed, "closed.txt", "text/plain", []byte(motion))
	e.drain()
	if e.aiCalls("file_id = ?", string(skipped.ID)) != 0 {
		t.Fatal("closed matter made a model call")
	}
	st, err := e.svc.Status(e.ctx, e.attorney, skipped.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != StatusMatterClosed {
		t.Fatalf("skipped file status %s, want closed hold", st.Status)
	}
	n, err := e.svc.SkippedClosed(e.ctx)
	if err != nil || n == 0 {
		t.Fatalf("skipped closed count %d %v", n, err)
	}
	closedPage := e.call(h, e.admin, "GET", "/admin/doc-tender", "")
	if !strings.Contains(closedPage.Body.String(), "skipped") || strings.Contains(strings.ToLower(closedPage.Body.String()), "skipped work passed") {
		t.Fatalf("admin page treats skipped work as passed:\n%s", closedPage.Body.String())
	}

	api := e.call(h, e.admin, "GET", "/api/v1/reports/doc-tender-spend", "")
	var report struct {
		Rows []SpendRow `json:"rows"`
	}
	if err := json.Unmarshal(api.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Rows) == 0 {
		t.Fatal("spend API returned no rows")
	}
}

func TestD08PriceCallKinds(t *testing.T) {
	cost, kind, err := PriceCall(`{}`, "m", 1000, 2000)
	if err != nil || cost != 0 || kind != PricingUnpriced {
		t.Fatalf("unpriced: %d %s %v", cost, kind, err)
	}
	cost, kind, err = PriceCall(`{"m":{"input":0,"output":0}}`, "m", 1000, 2000)
	if err != nil || cost != 0 || kind != PricingFree {
		t.Fatalf("free: %d %s %v", cost, kind, err)
	}
	cost, kind, err = PriceCall(`{"m":{"input":300,"output":1500}}`, "m", 1000, 2000)
	if err != nil || cost != 3 || kind != PricingPriced {
		t.Fatalf("priced: %d %s %v", cost, kind, err)
	}
}

func assertCallModel(t *testing.T, e *env, file domain.ID, task, model string) {
	t.Helper()
	var got string
	err := e.pool.QueryRowContext(e.ctx, `SELECT model FROM ai_call_log WHERE file_id = $1 AND task = $2 ORDER BY created_at DESC LIMIT 1`, string(file), task).Scan(&got)
	if err != nil || got != model {
		t.Fatalf("%s model %q (%v), want %s", task, got, err, model)
	}
}

func callModels(t *testing.T, e *env, file domain.ID) []string {
	t.Helper()
	rows, err := e.pool.QueryContext(e.ctx, `SELECT task, model FROM ai_call_log WHERE file_id = $1 ORDER BY created_at, id`, string(file))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var task, model string
		if err := rows.Scan(&task, &model); err != nil {
			t.Fatal(err)
		}
		out = append(out, task+"="+model)
	}
	return out
}

func fileSpend(t *testing.T, e *env, file domain.ID) SpendRow {
	t.Helper()
	prices, err := e.svc.prices(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := e.pool.QueryContext(e.ctx, `SELECT model, prompt_tokens, completion_tokens, cost_cents FROM ai_call_log WHERE file_id = $1`, string(file))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var acc SpendRow
	for rows.Next() {
		var model string
		var prompt, completion int
		var cost int64
		if err := rows.Scan(&model, &prompt, &completion, &cost); err != nil {
			t.Fatal(err)
		}
		acc.Calls++
		acc.PromptTokens += prompt
		acc.CompletionTokens += completion
		acc.CostCents += cost
		switch {
		case cost > 0:
			acc.PricedCalls++
		case prices.kind(model) == PricingFree:
			acc.FreeCalls++
		default:
			acc.UnpricedCalls++
		}
	}
	return acc
}

func assertLoggedCost(t *testing.T, e *env, file domain.ID) {
	t.Helper()
	rows, err := e.pool.QueryContext(e.ctx, `SELECT model, prompt_tokens, completion_tokens, cost_cents FROM ai_call_log WHERE file_id = $1`, string(file))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	prices, err := e.svc.prices(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var model string
		var prompt, completion int
		var cost int64
		if err := rows.Scan(&model, &prompt, &completion, &cost); err != nil {
			t.Fatal(err)
		}
		if want := prices.costCents(model, prompt, completion); cost != want {
			t.Fatalf("%s cost %d for %d/%d tokens, want %d", model, cost, prompt, completion, want)
		}
		n++
	}
	if n == 0 {
		t.Fatal("no priced calls")
	}
}
