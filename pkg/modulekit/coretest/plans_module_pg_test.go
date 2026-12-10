package coretest_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// planModuleFixture installs a payment.plans.v1 provider with its setup and points
// payments.processor at it.
func planModuleFixture(t *testing.T) (*coretest.Core, *coretest.PlanProcessor) {
	t.Helper()
	c := coretest.New(t)
	pp := installPlanProcessor(t, c, "synthetic-plans")
	c.UsePlanProcessor("synthetic-plans")
	return c, pp
}

func installPlanProcessor(t *testing.T, c *coretest.Core, id string) *coretest.PlanProcessor {
	t.Helper()
	pp := coretest.NewPlanProcessor(c, id)
	c.Serve(id, pp.Handler)
	install2d(t, c, id, []string{"contracts:provide", "payments:write", "trust:write"}, coretest.PlanProcessorManifest, func(files map[string][]byte) {
		files[modulekit.ManifestFile] = []byte(strings.Replace(string(files[modulekit.ManifestFile]), "events:\n", "events:\n  - payment.processor_authorized\n", 1))
	})
	return pp
}

func planDay(days int) string { return time.Now().AddDate(0, 0, days).Format(time.DateOnly) }

// planDues are the due dates of a plan's installments, in order.
func planDues(t *testing.T, p coretest.PaymentPlan) []string {
	t.Helper()
	var out []string
	list, _ := p.Raw["installments"].([]any)
	for _, raw := range list {
		inst, _ := raw.(map[string]any)
		out = append(out, str(t, inst, "due_on"))
	}
	return out
}

func installmentStatus(t *testing.T, p coretest.PaymentPlan, number int) string {
	t.Helper()
	list, _ := p.Raw["installments"].([]any)
	for _, raw := range list {
		inst, _ := raw.(map[string]any)
		if n, _ := inst["number"].(float64); int(n) == number {
			s, _ := inst["status"].(string)
			return s
		}
	}
	t.Fatalf("no installment %d in %v", number, p.Raw["installments"])
	return ""
}

// holding counts the core columns, secret store aside, that hold text.
func holding(c *coretest.Core, text string) int {
	return c.Count(`WITH cols AS MATERIALIZED (
SELECT c.table_name, c.column_name FROM information_schema.columns c JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
WHERE c.table_schema = 'core' AND t.table_type = 'BASE TABLE' AND c.data_type IN ('text','character varying','jsonb','json') AND c.table_name NOT IN ('secrets','setting_secrets'))
SELECT count(*) FROM (SELECT (xpath('/row/n/text()', query_to_xml(format('SELECT count(*) AS n FROM core.%I WHERE %I::text LIKE %L', table_name, column_name, '%' || $1 || '%'), false, true, '')))[1]::text::int AS n FROM cols) held WHERE n > 0`, text)
}

// TestPLN58ModulePlanLifecycle runs a plan on a payment.plans.v1 module end to end:
// create, authorize on the module's page, installments paid and failed, a card change,
// an unclear card change that staff check, cancel, and event dedupe. The module page's
// address is never stored or logged (PRD 5.8, 5.9).
func TestPLN58ModulePlanLifecycle(t *testing.T) {
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(io.MultiWriter(prev, &logged))
	t.Cleanup(func() { log.SetOutput(prev) })

	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 90000, 15000, 3, "month", planDay(10))
	if plan.Raw["processor"] != "synthetic-plans" || plan.Status != "offered" || plan.InstallmentCents != 25000 {
		t.Fatalf("offered module plan: %v", plan.Raw)
	}
	if len(pp.Calls()) != 0 {
		t.Fatal("offering a plan called the module")
	}

	// The portal page loads no payment fields; its post sends the browser to the module.
	page := c.Client.Must(http.StatusOK, "GET", "/portal/plans/"+plan.ID, nil)
	if strings.Contains(page.Body, "hostedfields") || strings.Contains(page.Body, "card-number") || !strings.Contains(page.Body, "plan-module-form") {
		t.Fatalf("portal page for a module plan: %s", page.Body)
	}
	unticked := c.Client.Do("POST", "/portal/plans/"+plan.ID, url.Values{"idempotency_key": {"pln58-unticked"}})
	if unticked.Code < 400 || len(pp.Calls()) != 0 {
		t.Fatalf("authorize without the box: %d, calls %d", unticked.Code, len(pp.Calls()))
	}
	posted := c.Client.Do("POST", "/portal/plans/"+plan.ID, url.Values{"idempotency_key": {"pln58-authorize"}, "authorize": {"true"}})
	session := pp.LastSession(plan.ID)
	if posted.Code != http.StatusSeeOther || posted.Loc != session.URL || !session.Open {
		t.Fatalf("authorize post: %d %q, session %+v", posted.Code, posted.Loc, session)
	}
	calls := pp.Calls()
	in := calls[0].Input
	if len(calls) != 1 || calls[0].Operation != "create_plan" || in["plan_id"] != plan.ID || in["matter_id"] != c.Open || in["payer_contact_id"] != c.ClientContact ||
		in["total_cents"] != float64(90000) || in["down_payment_cents"] != float64(15000) || in["installment_cents"] != float64(25000) ||
		in["installment_count"] != float64(3) || in["interval"] != "month" || in["destination"] != "trust" || in["return_url"] != "https://firm.example/portal/plans/"+plan.ID {
		t.Fatalf("create_plan call: %+v", calls)
	}
	for k := range in {
		if strings.Contains(k, "token") || strings.Contains(k, "card") || strings.Contains(k, "authoriz") {
			t.Fatalf("create_plan sent %s", k)
		}
	}
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "offered" || got.Raw["authorization_text"] == nil || got.Raw["authorization_url"] != nil {
		t.Fatalf("plan after the module call: %v", got.Raw)
	}

	// The browser brings nothing back the core trusts; the event activates the plan.
	paymentsBefore := c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans'`)
	finished, ev := pp.Finish(session.ID, "active", &coretest.PlanDownPayment{TransactionID: "synthetic-tx-down", AmountCents: 15000, PaidAt: time.Now().UTC().Format(time.RFC3339)})
	if finished.Code != http.StatusNoContent {
		t.Fatalf("authorization finished: %d %s", finished.Code, finished.Body)
	}
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "active" || got.RecurringID != pp.RecurringID(plan.ID) || got.Raw["down_payment_id"] == nil {
		t.Fatalf("active module plan: %v", got.Raw)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-tx-down'`) != 1 {
		t.Fatal("down payment not recorded once")
	}
	if again := c.PushContractEvent("synthetic-plans", ev); again.Code != http.StatusNoContent {
		t.Fatalf("repeat event_id: %d %s", again.Code, again.Body)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans'`) != paymentsBefore+1 || c.Count(`SELECT count(*) FROM core.payment_plan_module_events`) != 1 {
		t.Fatal("a repeated event recorded again")
	}

	// Installments: one paid, one failed. A repeat of the paid transaction under a new
	// event_id records no second payment.
	dues := planDues(t, got)
	paid, _ := pp.Occurrence(plan.ID, true, coretest.PlanOccurrence{ProviderOccurrenceID: "synthetic-occ-1", DueOn: dues[0], AmountCents: 25000, Attempts: 1, TransactionID: "synthetic-tx-1"})
	if paid.Code != http.StatusNoContent {
		t.Fatalf("occurrence paid: %d %s", paid.Code, paid.Body)
	}
	pp.Occurrence(plan.ID, true, coretest.PlanOccurrence{ProviderOccurrenceID: "synthetic-occ-1", DueOn: dues[0], AmountCents: 25000, Attempts: 1, TransactionID: "synthetic-tx-1"})
	if c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-tx-1'`) != 1 {
		t.Fatal("installment payment not recorded once")
	}
	failed, _ := pp.Occurrence(plan.ID, false, coretest.PlanOccurrence{ProviderOccurrenceID: "synthetic-occ-2", DueOn: dues[1], AmountCents: 25000, Attempts: 1, Reason: "Synthetic card declined."})
	if failed.Code != http.StatusNoContent {
		t.Fatalf("occurrence failed: %d %s", failed.Code, failed.Body)
	}
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "past_due" || installmentStatus(t, got, 1) != "paid" || installmentStatus(t, got, 2) != "failed" || got.Raw["paid_cents"] != float64(40000) {
		t.Fatalf("plan after installments: %v", got.Raw)
	}
	if strings.Contains(c.Attorney.Must(http.StatusOK, "GET", "/billing/plans/"+plan.ID, nil).Body, "/take?occurrence_id=") {
		t.Fatal("a module plan offers Take this payment")
	}
	// The processor retries on its own and reports the same occurrence paid.
	pp.Occurrence(plan.ID, true, coretest.PlanOccurrence{ProviderOccurrenceID: "synthetic-occ-2", DueOn: dues[1], AmountCents: 25000, Attempts: 2, TransactionID: "synthetic-tx-2"})
	if got = c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "active" || installmentStatus(t, got, 2) != "paid" {
		t.Fatalf("plan after the processor's own retry: %v", got.Raw)
	}

	// Card change on the module's page.
	method := c.Client.Do("POST", "/portal/plans/"+plan.ID+"/method", url.Values{"idempotency_key": {"pln58-method"}})
	change := pp.LastSession(plan.ID)
	if method.Code != http.StatusSeeOther || method.Loc != change.URL || change.Operation != "update_method" {
		t.Fatalf("method post: %d %q %+v", method.Code, method.Loc, change)
	}
	if last := pp.Calls()[len(pp.Calls())-1]; last.Input["recurring_id"] != got.RecurringID || last.Input["return_url"] != "https://firm.example/portal/plans/"+plan.ID {
		t.Fatalf("update_method call: %+v", last)
	}
	if r, _ := pp.Finish(change.ID, "updated", nil); r.Code != http.StatusNoContent {
		t.Fatalf("method finished: %d %s", r.Code, r.Body)
	}
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'payment_plan.method_changed' AND record_id = $1`, plan.ID) != 1 {
		t.Fatal("method change not recorded")
	}

	// An unclear card change: the plan keeps its method, staff are told, and no new
	// method session opens until staff mark the plan checked.
	r := c.Client.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/method", map[string]any{})
	if r.Code != http.StatusOK || r.JSON["authorization_url"] == nil {
		t.Fatalf("method JSON: %d %s", r.Code, r.Body)
	}
	recurring := c.GetPaymentPlan(c.Attorney, plan.ID).RecurringID
	if r, _ := pp.Finish(pp.LastSession(plan.ID).ID, "outcome_unknown", nil); r.Code != http.StatusNoContent {
		t.Fatalf("unclear method: %d %s", r.Code, r.Body)
	}
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	attention, _ := got.Raw["attention"].(string)
	if got.Status != "active" || got.RecurringID != recurring || !strings.Contains(attention, "couldn't say whether the client's new card") {
		t.Fatalf("plan after an unclear method change: %v", got.Raw)
	}
	before := len(pp.Calls())
	if r := c.Client.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/method", map[string]any{}); r.Code != http.StatusConflict || len(pp.Calls()) != before {
		t.Fatalf("method while unclear: %d, calls %d", r.Code, len(pp.Calls())-before)
	}
	staffPage := c.Attorney.Must(http.StatusOK, "GET", "/billing/plans/"+plan.ID, nil).Body
	if !strings.Contains(staffPage, "plan-attention") || !strings.Contains(staffPage, "Mark as checked") {
		t.Fatal("staff plan page doesn't show the attention or Mark as checked")
	}
	if r := c.Client.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil); r.Code != http.StatusForbidden && r.Code != http.StatusNotFound {
		t.Fatalf("client marked the plan checked: %d", r.Code)
	}
	checked := c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)
	if checked.JSON["attention"] != nil {
		t.Fatalf("checked plan: %s", checked.Body)
	}

	// Cancel: the module confirms, then the core marks the plan cancelled.
	cancelled := c.Client.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/cancel", nil)
	if cancelled.JSON["status"] != "cancelled" || !pp.Cancelled(plan.ID) {
		t.Fatalf("cancel: %s", cancelled.Body)
	}
	if last := pp.Calls()[len(pp.Calls())-1]; last.Operation != "cancel_plan" || last.Input["recurring_id"] != recurring {
		t.Fatalf("cancel_plan call: %+v", last)
	}
	if pp.Refused() != 0 {
		t.Fatalf("the module refused %d core calls", pp.Refused())
	}

	// The module's page address is never stored or logged, and no event carries it. The
	// scan itself finds text that is stored.
	if holding(c, "synthetic-tx-down") == 0 {
		t.Fatal("the column scan found no stored transaction id")
	}
	for _, s := range pp.Sessions() {
		if n := holding(c, s.URL); n != 0 {
			t.Errorf("%d core columns hold the module page address %s", n, s.URL)
		}
		if strings.Contains(logged.String(), s.URL) {
			t.Errorf("the log holds the module page address %s", s.URL)
		}
	}
	if holding(c, "plans.synthetic-processor.test") != 0 {
		t.Error("a core column holds the module's page host")
	}
}

// TestPLN58ModulePlanUnclearOutcomes: an unclear setup keeps the down payment and blocks
// a second session until staff check it; a lost answer is sent again with the same
// request_id; a cancel the module doesn't know keeps the plan's status and flags it.
func TestPLN58ModulePlanUnclearOutcomes(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 10000, 2, "month", planDay(10))

	// The answer to create_plan is lost: the core says so and calls again with the same
	// request_id, which the module answers from its kept result.
	pp.LoseNextAnswer("create_plan")
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code < 500 || r.JSON["code"] != "module_unavailable" {
		t.Fatalf("lost answer: %d %s", r.Code, r.Body)
	}
	r := c.AuthorizeModulePlan(c.Client, plan.ID)
	calls := pp.Calls()
	if r.Code != http.StatusOK || len(calls) != 2 || calls[0].RequestID != calls[1].RequestID || r.JSON["authorization_url"] != pp.LastSession(plan.ID).URL {
		t.Fatalf("retry after a lost answer: %d %s %+v", r.Code, r.Body, calls)
	}
	if len(pp.Sessions()) != 1 {
		t.Fatal("the retry opened a second session")
	}

	// The processor can't say whether the plan was set up.
	if r, _ := pp.Finish(pp.LastSession(plan.ID).ID, "outcome_unknown", &coretest.PlanDownPayment{TransactionID: "synthetic-tx-unclear", AmountCents: 10000, PaidAt: time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusNoContent {
		t.Fatalf("unclear setup: %d %s", r.Code, r.Body)
	}
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	attention, _ := got.Raw["attention"].(string)
	if got.Status != "offered" || !strings.Contains(attention, "couldn't say whether the plan was set up") {
		t.Fatalf("plan after an unclear setup: %v", got.Raw)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-tx-unclear'`) != 1 {
		t.Fatal("the down payment of an unclear setup isn't recorded")
	}
	before := len(pp.Calls())
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusConflict || len(pp.Calls()) != before {
		t.Fatalf("authorize while unclear: %d", r.Code)
	}
	if body := c.Attorney.Must(http.StatusOK, "GET", "/practice/matters/"+c.Open+"?tab=time", nil).Body; !strings.Contains(body, "couldn&#39;t say whether the plan was set up") {
		t.Fatal("the Billing tab doesn't flag the plan")
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)
	c.Attorney.Must(http.StatusConflict, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)

	// The module already holds a charged down payment and refuses a new session.
	pp.FailNext("create_plan", "already_active")
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusConflict || r.JSON["code"] != "already_active" {
		t.Fatalf("already_active: %d %s", r.Code, r.Body)
	}
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize after staff checked: %d %s", r.Code, r.Body)
	}
	if r, _ := pp.Finish(pp.LastSession(plan.ID).ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("finish: %d %s", r.Code, r.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "active" {
		t.Fatalf("plan after the second session: %v", got.Raw)
	}

	// A cancel the module doesn't know: the plan keeps its status and is flagged.
	pp.FailNext("cancel_plan", "not_found")
	if r := c.Attorney.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/cancel", nil); r.Code < 400 {
		t.Fatalf("cancel not_found: %d %s", r.Code, r.Body)
	}
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	attention, _ = got.Raw["attention"].(string)
	if got.Status != "active" || !strings.Contains(attention, "didn't know this plan") {
		t.Fatalf("plan after an unknown cancel: %v", got.Raw)
	}

	// A plan_id the core doesn't have, or one the module never received, answers not_found.
	if r, _ := pp.PushEvent("plan.occurrence_paid", map[string]any{"kind": "plan", "plan_id": "01900000-0000-7000-8000-000000000000", "recurring_id": "x", "autopay_id": nil, "invoice_id": nil, "scheduled_id": nil,
		"provider_occurrence_id": "synthetic-occ-x", "due_on": planDay(10), "amount_cents": 100, "attempts": 1, "transaction_id": "synthetic-tx-x", "paid_at": time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusNotFound {
		t.Fatalf("event for an unknown plan: %d %s", r.Code, r.Body)
	}
	other := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	before = len(pp.Calls())
	if r := c.Attorney.Do("POST", "/api/v1/payment-plans/"+other.ID+"/withdraw", nil); r.Code != http.StatusOK || len(pp.Calls()) != before {
		t.Fatalf("withdraw a plan the module never received: %d, calls %d", r.Code, len(pp.Calls())-before)
	}

	// Kind autopay goes to invoice autopay, where an autopay_id the core doesn't have
	// answers not_found and records nothing.
	r, _ = pp.PushEvent("plan.occurrence_paid", map[string]any{"kind": "autopay", "plan_id": nil, "recurring_id": nil, "autopay_id": "synthetic-autopay", "invoice_id": "synthetic-invoice", "scheduled_id": "synthetic-scheduled",
		"provider_occurrence_id": "synthetic-occ-a", "due_on": planDay(10), "amount_cents": 100, "attempts": 1, "transaction_id": "synthetic-tx-a", "paid_at": time.Now().UTC().Format(time.RFC3339)})
	if r.Code != http.StatusNotFound || !strings.Contains(r.Body, "not_found") || c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-tx-a'`) != 0 {
		t.Fatalf("autopay occurrence: %d %s", r.Code, r.Body)
	}
}

// TestPLN58ModuleSessionEndClearsFlagOnRollback: withdrawing an offered plan ends the
// module's open session first. When the module answers that cancel with not_found, the
// cancel_not_found flag the core set is cleared again on its own, so a withdraw whose own
// write then fails and rolls back still leaves the offered plan with nothing to check.
func TestPLN58ModuleSessionEndClearsFlagOnRollback(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}

	// The withdraw's own write fails: a trigger refuses the plan's move to withdrawn.
	super := planSuperuser(t, c)
	for _, q := range []string{
		`CREATE FUNCTION core.plan_test_refuse_withdraw() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic plan write failure'; END $$`,
		`CREATE TRIGGER plan_test_refuse_withdraw BEFORE UPDATE ON core.payment_plans FOR EACH ROW WHEN (NEW.status = 'withdrawn') EXECUTE FUNCTION core.plan_test_refuse_withdraw()`,
	} {
		if _, err := super.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	pp.FailNext("cancel_plan", "not_found")
	if r := c.Attorney.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/withdraw", nil); r.Code < 500 {
		t.Fatalf("withdraw with a failing write: %d %s", r.Code, r.Body)
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plans WHERE id = $1 AND status = 'offered' AND attention = ''`, plan.ID); n != 1 {
		t.Fatalf("plan after the rolled-back withdraw: %v", c.GetPaymentPlan(c.Attorney, plan.ID).Raw)
	}

	if _, err := super.Exec(`DROP TRIGGER plan_test_refuse_withdraw ON core.payment_plans`); err != nil {
		t.Fatal(err)
	}
	if r := c.Attorney.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/withdraw", nil); r.Code != http.StatusOK {
		t.Fatalf("withdraw: %d %s", r.Code, r.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "withdrawn" || got.Raw["attention"] != nil && got.Raw["attention"] != "" {
		t.Fatalf("plan after withdraw: %v", got.Raw)
	}
}

// planSuperuser opens the test's database as the superuser, for a trigger that makes a
// write fail.
func planSuperuser(t *testing.T, c *coretest.Core) *sql.DB {
	t.Helper()
	app, err := url.Parse(c.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(testkit.AdminURL(t))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = app.Path
	super, err := db.OpenPostgres(u.String(), "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = super.Close() })
	return super
}

// TestPLN58ModulePlanStaysWithItsModule: changing payments.processor doesn't move a live
// plan; calls and events still go to the recorded module, a push from the new module is
// refused, and when the recorded module loses its setup the plan says so, refuses changes
// and is never treated as cancelled.
func TestPLN58ModulePlanStaysWithItsModule(t *testing.T) {
	c, first := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	c.AuthorizeModulePlan(c.Client, plan.ID)
	if r, _ := first.Finish(first.LastSession(plan.ID).ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("finish: %d %s", r.Code, r.Body)
	}
	dues := planDues(t, c.GetPaymentPlan(c.Attorney, plan.ID))

	second := installPlanProcessor(t, c, "synthetic-plans-two")
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "synthetic-plans-two"})
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Raw["processor"] != "synthetic-plans" || got.Status != "active" {
		t.Fatalf("plan after the setting changed: %v", got.Raw)
	}
	if r := c.Client.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/method", map[string]any{}); r.Code != http.StatusOK {
		t.Fatalf("method after the setting changed: %d %s", r.Code, r.Body)
	}
	if len(second.Calls()) != 0 || first.Calls()[len(first.Calls())-1].Operation != "update_method" {
		t.Fatal("the method call didn't go to the recorded module")
	}
	if r, _ := first.Occurrence(plan.ID, true, coretest.PlanOccurrence{ProviderOccurrenceID: "first-occ-1", DueOn: dues[0], AmountCents: 30000, Attempts: 1, TransactionID: "first-tx-1"}); r.Code != http.StatusNoContent {
		t.Fatalf("recorded module's event: %d %s", r.Code, r.Body)
	}
	// The new module can't report on a plan recorded with the old one.
	if r, _ := second.PushEvent("plan.occurrence_paid", map[string]any{"kind": "plan", "plan_id": plan.ID, "recurring_id": "x", "autopay_id": nil, "invoice_id": nil, "scheduled_id": nil,
		"provider_occurrence_id": "second-occ", "due_on": dues[1], "amount_cents": 30000, "attempts": 1, "transaction_id": "second-tx", "paid_at": time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusForbidden {
		t.Fatalf("push from the new module: %d %s", r.Code, r.Body)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'second-tx'`) != 0 {
		t.Fatal("the new module's push was recorded")
	}
	// A new plan goes to the new module.
	if fresh := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10)); fresh.Raw["processor"] != "synthetic-plans-two" {
		t.Fatalf("new plan's processor: %v", fresh.Raw["processor"])
	}

	// The recorded module loses its setup.
	c.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/synthetic-plans/disable", nil)
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	attention, _ := got.Raw["attention"].(string)
	if got.Status != "active" || !strings.Contains(attention, "payment module, synthetic-plans, can't be reached") {
		t.Fatalf("plan with an unreachable module: %v", got.Raw)
	}
	if !strings.Contains(c.Attorney.Must(http.StatusOK, "GET", "/practice/matters/"+c.Open+"?tab=time", nil).Body, "synthetic-plans, can&#39;t be reached") {
		t.Fatal("the Billing tab doesn't say the module can't be reached")
	}
	before := len(first.Calls())
	cancel := c.Client.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/cancel", nil)
	method := c.Client.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/method", map[string]any{})
	if cancel.Code != http.StatusConflict || cancel.JSON["code"] != "module_unreachable" || method.Code != http.StatusConflict || len(first.Calls()) != before {
		t.Fatalf("changes with an unreachable module: cancel %d %s, method %d", cancel.Code, cancel.Body, method.Code)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "active" {
		t.Fatalf("an unreachable module's plan was treated as cancelled: %v", got.Raw)
	}
	pending := coretest.PlanOccurrence{ProviderOccurrenceID: "first-occ-2", DueOn: dues[1], AmountCents: 30000, Attempts: 1, TransactionID: "first-tx-2"}
	r, ev := first.Occurrence(plan.ID, true, pending)
	if r.Code == http.StatusNoContent || c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'first-tx-2'`) != 0 {
		t.Fatalf("push from a module without its setup: %d %s", r.Code, r.Body)
	}
	// Back with its setup, the module's retry of the same event is recorded once.
	c.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/synthetic-plans/enable", nil)
	if again := c.PushContractEvent("synthetic-plans", ev); again.Code != http.StatusNoContent {
		t.Fatalf("retried push: %d %s", again.Code, again.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "completed" || got.Raw["attention"] != nil {
		t.Fatalf("plan after the retried push: %v", got.Raw)
	}
}

// TestPLN58ModulePlanWalls: walls and roles apply before the core calls the module, and
// a module can push events only for plans recorded with it.
func TestPLN58ModulePlanWalls(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Wall(c.Open, c.Attorney, c.Client)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	for _, path := range []string{"", "/occurrences"} {
		if r := c.Staff.Do("GET", "/api/v1/payment-plans/"+plan.ID+path, nil); r.Code != http.StatusNotFound {
			t.Fatalf("staff outside the wall read %s: %d", path, r.Code)
		}
	}
	for _, path := range []string{"/withdraw", "/checked"} {
		if r := c.Staff.Do("POST", "/api/v1/payment-plans/"+plan.ID+path, nil); r.Code < 400 {
			t.Fatalf("staff outside the wall posted %s: %d", path, r.Code)
		}
	}
	if r := c.Staff.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/authorize", map[string]any{"authorize": true}); r.Code < 400 {
		t.Fatalf("staff outside the wall authorized: %d %s", r.Code, r.Body)
	}
	if r := c.Staff.Do("GET", "/billing/plans/"+plan.ID+"/phone", nil); r.Code < 400 {
		t.Fatalf("staff outside the wall opened phone enrollment: %d", r.Code)
	}
	if len(pp.Calls()) != 0 {
		t.Fatal("a refused caller reached the module")
	}
	// Phone enrollment by the attorney inside the wall sends the attorney to the module,
	// which sends the browser back to the staff plan page.
	r := c.Attorney.Do("POST", "/billing/plans/"+plan.ID+"/phone", url.Values{"idempotency_key": {"pln58-phone"}, "authorize": {"true"}})
	session := pp.LastSession(plan.ID)
	if r.Code != http.StatusSeeOther || r.Loc != session.URL || session.ReturnURL != "https://firm.example/billing/plans/"+plan.ID {
		t.Fatalf("phone enrollment: %d %q %+v", r.Code, r.Loc, session)
	}
	// An agent's token can't authorize, and a module token can't push without its setup.
	agent := c.AgentToken(coretest.Attorney, "payments:write", "payments:read")
	if r := agent.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/authorize", map[string]any{"authorize": true}); r.Code != http.StatusForbidden {
		t.Fatalf("agent authorized: %d %s", r.Code, r.Body)
	}
	c.Handle("synthetic-not-plans", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, "synthetic-not-plans", []string{"contracts:provide", "payments:write"}, "")
	if r := c.ModuleClient("synthetic-not-plans").Do("POST", "/api/v1/modules/contracts/payment.plans.v1/events", map[string]any{"contract": "payment.plans.v1", "event": "plan.authorization_finished",
		"event_id": "01900000-0000-7000-8000-000000000001", "occurred_at": time.Now().UTC().Format(time.RFC3339), "data": map[string]any{"session_id": session.ID, "plan_id": plan.ID, "operation": "create_plan", "outcome": "active", "recurring_id": "x"}}); r.Code != http.StatusForbidden {
		t.Fatalf("push from a module without the setup: %d %s", r.Code, r.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "offered" {
		t.Fatalf("plan after a refused push: %v", got.Raw)
	}
	if r, _ := pp.Finish(session.ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("finish on a walled plan: %d %s", r.Code, r.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "active" || got.Raw["authorized_kind"] != "staff_phone" {
		t.Fatalf("walled plan after the event: %v", got.Raw)
	}
}

// lastPlanCall is the newest call the core made to the plan processor.
func lastPlanCall(t *testing.T, pp *coretest.PlanProcessor) coretest.PlanCall {
	t.Helper()
	calls := pp.Calls()
	if len(calls) == 0 {
		t.Fatal("the core made no call to the plan processor")
	}
	return calls[len(calls)-1]
}

// TestPLN58ModuleCancelRetryStaysWithItsIntent: withdraw's cancel_plan reaches the module
// but its answer is lost, so the plan stays offered. The client then authorizes and the
// module activates a schedule. A later cancel is a new intent: it sends a new request_id,
// never the old one whose kept answer said cancelled before any schedule existed, and the
// core marks the plan cancelled only once the module confirms (PRD 5.8, PLN-08).
func TestPLN58ModuleCancelRetryStaysWithItsIntent(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	first := pp.LastSession(plan.ID)

	pp.LoseNextAnswer("cancel_plan")
	if r := c.Attorney.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/withdraw", nil); r.Code < 500 || r.JSON["code"] != "module_unavailable" {
		t.Fatalf("withdraw with a lost cancel answer: %d %s", r.Code, r.Body)
	}
	lost := lastPlanCall(t, pp)
	if lost.Operation != "cancel_plan" || pp.LastSession(plan.ID).Open {
		t.Fatalf("withdraw's cancel_plan: %+v, session %+v", lost, pp.LastSession(plan.ID))
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "offered" {
		t.Fatalf("plan after a lost cancel answer: %v", got.Raw)
	}

	// The client authorizes again: the new create_plan retires the waiting cancel.
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize again: %d %s", r.Code, r.Body)
	}
	second := pp.LastSession(plan.ID)
	if second.ID == first.ID || !second.Open || second.Operation != "create_plan" {
		t.Fatalf("second session: %+v", second)
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plan_module_calls WHERE request_id = $1 AND status = 'abandoned'`, lost.RequestID); n != 1 {
		t.Fatalf("the lost cancel_plan call is still waiting (%d abandoned)", n)
	}
	if r, _ := pp.Finish(second.ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("finish: %d %s", r.Code, r.Body)
	}
	active := c.GetPaymentPlan(c.Attorney, plan.ID)
	if active.Status != "active" || active.RecurringID == "" || active.RecurringID != pp.RecurringID(plan.ID) {
		t.Fatalf("plan after the module set up the schedule: %v", active.Raw)
	}

	// Staff cancel. The first try gets no answer and nothing changes.
	pp.FailNext("cancel_plan", "unavailable")
	if r := c.Attorney.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/cancel", nil); r.Code < 500 {
		t.Fatalf("cancel with no answer: %d %s", r.Code, r.Body)
	}
	try := lastPlanCall(t, pp)
	if try.Operation != "cancel_plan" || try.RequestID == lost.RequestID || try.Input["recurring_id"] != active.RecurringID {
		t.Fatalf("staff cancel reused the old request_id or lost the schedule: %+v, old %s", try, lost.RequestID)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "active" || pp.Cancelled(plan.ID) {
		t.Fatalf("plan cancelled with no answer from the module: %v", got.Raw)
	}

	// The next try is the same intent and sends the same request_id; the module cancels
	// the schedule and confirms, and only then is the plan cancelled.
	cancelled := c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/cancel", nil)
	if again := lastPlanCall(t, pp); again.RequestID != try.RequestID {
		t.Fatalf("a retry of the same cancel sent a new request_id: %s, then %s", try.RequestID, again.RequestID)
	}
	if cancelled.JSON["status"] != "cancelled" || !pp.Cancelled(plan.ID) {
		t.Fatalf("cancel: %s, processor cancelled %v", cancelled.Body, pp.Cancelled(plan.ID))
	}
}

// TestPLN58ModuleMethodRetryStaysWithItsIntent: a card change that gets no answer is sent
// again with the same request_id only while it means the same thing. Once the session it
// opened has finished, or the plan's status changes, the next card change sends a new
// request_id and gets a working page (PRD 5.8, PLN-06).
func TestPLN58ModuleMethodRetryStaysWithItsIntent(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	c.AuthorizeModulePlan(c.Client, plan.ID)
	if r, _ := pp.Finish(pp.LastSession(plan.ID).ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("finish: %d %s", r.Code, r.Body)
	}
	method := func() coretest.Resp {
		return c.Client.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/method", map[string]any{})
	}

	// Same intent: a lost answer is followed by a retry with the same request_id.
	pp.LoseNextAnswer("update_method")
	if r := method(); r.Code < 500 {
		t.Fatalf("card change with a lost answer: %d %s", r.Code, r.Body)
	}
	lost := lastPlanCall(t, pp)
	opened := pp.LastSession(plan.ID)
	r := method()
	if again := lastPlanCall(t, pp); r.Code != http.StatusOK || again.RequestID != lost.RequestID || r.JSON["authorization_url"] != opened.URL {
		t.Fatalf("retry of the same card change: %d %s, %s then %s", r.Code, r.Body, lost.RequestID, again.RequestID)
	}

	// The session the lost call opened ends before the client tries again.
	pp.LoseNextAnswer("update_method")
	if r := method(); r.Code < 500 {
		t.Fatalf("card change with a lost answer: %d %s", r.Code, r.Body)
	}
	lost = lastPlanCall(t, pp)
	opened = pp.LastSession(plan.ID)
	if opened.Operation != "update_method" || !opened.Open {
		t.Fatalf("session the lost call opened: %+v", opened)
	}
	if r, _ := pp.Finish(opened.ID, "ended", nil); r.Code != http.StatusNoContent {
		t.Fatalf("session ended: %d %s", r.Code, r.Body)
	}
	r = method()
	next := pp.LastSession(plan.ID)
	if again := lastPlanCall(t, pp); r.Code != http.StatusOK || again.RequestID == lost.RequestID || next.ID == opened.ID || !next.Open || r.JSON["authorization_url"] != next.URL {
		t.Fatalf("card change after the session ended: %d %s, request %s then %s, session %+v", r.Code, r.Body, lost.RequestID, again.RequestID, next)
	}

	// The plan's status changes while a card change waits for an answer.
	pp.LoseNextAnswer("update_method")
	if r := method(); r.Code < 500 {
		t.Fatalf("card change with a lost answer: %d %s", r.Code, r.Body)
	}
	lost = lastPlanCall(t, pp)
	dues := planDues(t, c.GetPaymentPlan(c.Attorney, plan.ID))
	if r, _ := pp.Occurrence(plan.ID, false, coretest.PlanOccurrence{ProviderOccurrenceID: "synthetic-occ-intent-1", DueOn: dues[0], AmountCents: 30000, Attempts: 1, Reason: "Synthetic card declined."}); r.Code != http.StatusNoContent {
		t.Fatalf("occurrence failed: %d %s", r.Code, r.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "past_due" {
		t.Fatalf("plan after a failed installment: %v", got.Raw)
	}
	r = method()
	if again := lastPlanCall(t, pp); r.Code != http.StatusOK || again.RequestID == lost.RequestID || r.JSON["authorization_url"] != pp.LastSession(plan.ID).URL {
		t.Fatalf("card change after the status changed: %d %s, request %s then %s", r.Code, r.Body, lost.RequestID, again.RequestID)
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plan_module_calls WHERE plan_id = $1 AND status = 'abandoned' AND operation = 'update_method'`, plan.ID); n != 2 {
		t.Fatalf("abandoned card changes: %d, want 2", n)
	}
	if pp.Refused() != 0 {
		t.Fatalf("the module refused %d core calls", pp.Refused())
	}
}

// changeModulePlan changes an offered plan's terms through the JSON API.
func changeModulePlan(t *testing.T, c *coretest.Core, id string, total, down int64) {
	t.Helper()
	c.Attorney.Must(http.StatusOK, "PATCH", "/api/v1/payment-plans/"+id, map[string]any{"payer_contact_id": c.ClientContact, "total_cents": total,
		"down_payment_cents": down, "installment_count": 2, "interval": "month", "first_on": planDay(10), "destination": "trust"})
}

// pushAgain pushes an authorization_finished envelope's data once more under a new event_id.
func pushAgain(t *testing.T, pp *coretest.PlanProcessor, ev modulekit.BindingContractEvent) {
	t.Helper()
	var data map[string]any
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		t.Fatal(err)
	}
	if r, _ := pp.PushEvent(ev.Event, data); r.Code != http.StatusNoContent {
		t.Fatalf("push again: %d %s", r.Code, r.Body)
	}
}

func planAttentionLine(p coretest.PaymentPlan) string {
	s, _ := p.Raw["attention"].(string)
	return s
}

// TestPLN58ModuleEarlierSessionActive: the client finishes the module's page for a plan,
// but the push arrives only after staff changed the offer, which ended that session. The
// late active outcome doesn't start the plan on terms the client never authorized and
// that have no authorization record (PRD 5.5): the plan stays offered with no schedule,
// the charged down payment is recorded once without becoming the plan's own, and staff
// see the attention line. A finish of the session for the current offer still starts it
// (PRD 5.8, PLN-03).
func TestPLN58ModuleEarlierSessionActive(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 10000, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	old := pp.LastSession(plan.ID)
	changeModulePlan(t, c, plan.ID, 80000, 20000)
	if last := lastPlanCall(t, pp); last.Operation != "cancel_plan" {
		t.Fatalf("the change didn't end the module's session: %+v", last)
	}
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Raw["authorization_text"] != nil {
		t.Fatalf("the change kept the old authorization: %v", got.Raw)
	}
	// The client authorizes the new offer before the old push arrives.
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize the new offer: %d %s", r.Code, r.Body)
	}
	current := pp.LastSession(plan.ID)

	r, ev := pp.Finish(old.ID, "active", &coretest.PlanDownPayment{TransactionID: "synthetic-tx-old-down", AmountCents: 10000, PaidAt: time.Now().UTC().Format(time.RFC3339)})
	if r.Code != http.StatusNoContent {
		t.Fatalf("late finish: %d %s", r.Code, r.Body)
	}
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "offered" || got.RecurringID != "" || got.Raw["down_payment_id"] != nil || !strings.Contains(planAttentionLine(got), "finished an earlier version of this plan") {
		t.Fatalf("plan after a late finish of the earlier offer: %v", got.Raw)
	}
	pushAgain(t, pp, ev)
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-tx-old-down'`); n != 1 {
		t.Fatalf("earlier down payment recorded %d times, want 1", n)
	}
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.plan_activated' AND record_id = $1`, plan.ID) != 0 {
		t.Fatal("the late finish activated the plan")
	}
	if body := c.Attorney.Must(http.StatusOK, "GET", "/practice/matters/"+c.Open+"?tab=time", nil).Body; !strings.Contains(body, "finished an earlier version of this plan") {
		t.Fatal("the Billing tab doesn't flag the plan")
	}

	// The session for the current offer still starts the plan, with its own down payment.
	if r, _ := pp.Finish(current.ID, "active", &coretest.PlanDownPayment{TransactionID: "synthetic-tx-new-down", AmountCents: 20000, PaidAt: time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusNoContent {
		t.Fatalf("current finish: %d %s", r.Code, r.Body)
	}
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "active" || got.RecurringID == "" || got.RecurringID != pp.RecurringID(plan.ID) || got.Raw["authorization_text"] == nil || got.Raw["total_cents"] != float64(80000) {
		t.Fatalf("plan after the current session finished: %v", got.Raw)
	}
	down, _ := got.Raw["down_payment_id"].(string)
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE id = $1 AND reference_number = 'synthetic-tx-new-down'`, down); n != 1 {
		t.Fatalf("the plan's down payment isn't the current session's: %v", got.Raw)
	}
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.plan_activated' AND record_id = $1`, plan.ID) != 1 {
		t.Fatal("the current session didn't activate the plan once")
	}
	// The earlier version stays flagged until staff check it.
	if !strings.Contains(planAttentionLine(got), "finished an earlier version of this plan") {
		t.Fatalf("the flag didn't survive the plan starting: %v", got.Raw)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)
	if got = c.GetPaymentPlan(c.Attorney, plan.ID); planAttentionLine(got) != "" {
		t.Fatalf("flag after Mark as checked: %v", got.Raw)
	}

	// A withdrawn offer: its late finish starts nothing either, and the flag stays.
	other := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, other.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	session := pp.LastSession(other.ID)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+other.ID+"/withdraw", nil)
	if r, _ := pp.Finish(session.ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("late finish after withdraw: %d %s", r.Code, r.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, other.ID); got.Status != "withdrawn" || got.RecurringID != "" || !strings.Contains(planAttentionLine(got), "earlier version") {
		t.Fatalf("withdrawn plan after a late finish: %v", got.Raw)
	}
}

// pushPlanOccurrence pushes an installment for plan on the schedule recurring, which may
// not be the one the processor now holds for the plan, and returns the envelope.
func pushPlanOccurrence(t *testing.T, pp *coretest.PlanProcessor, plan, recurring string, paid bool, occurrence, tx string, cents int64) modulekit.BindingContractEvent {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	data := map[string]any{"kind": "plan", "plan_id": plan, "recurring_id": recurring, "autopay_id": nil, "invoice_id": nil, "scheduled_id": nil,
		"provider_occurrence_id": occurrence, "due_on": planDay(10), "amount_cents": cents, "attempts": 1, "transaction_id": nil}
	event := "plan.occurrence_paid"
	if paid {
		data["transaction_id"], data["paid_at"] = tx, now
	} else {
		event = "plan.occurrence_failed"
		data["failed_at"], data["reason"] = now, "Synthetic card declined."
	}
	r, ev := pp.PushEvent(event, data)
	if r.Code != http.StatusNoContent {
		t.Fatalf("push %s on %s: %d %s", event, recurring, r.Code, r.Body)
	}
	return ev
}

// planNotices counts the attention notices the matter's attorney got for plan.
func planNotices(c *coretest.Core, plan string) int {
	return c.Count(`SELECT count(*) FROM core.notifications WHERE kind = 'payment_plan_attention' AND link = $1 AND user_id = $2`, "/billing/plans/"+plan, c.Attorney.ID)
}

// TestPLN58ModuleEarlierScheduleWhileOffered: the client authorizes an offer, staff change
// its terms, and the module still finishes the old session as active and runs its
// schedule. The old schedule's installments, paid or failed, never start the current
// offer, which the client never authorized and which has no authorization record (PRD
// 5.5, PLN-03): the plan stays offered with no schedule, money is recorded once and not
// as an installment, the plan is flagged and staff are told. While the current session's
// setup is unclear, an installment on the old schedule still starts nothing, and one on
// a schedule the core hasn't set aside starts the plan (PRD 5.8).
func TestPLN58ModuleEarlierScheduleWhileOffered(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 10000, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	old := pp.LastSession(plan.ID)
	changeModulePlan(t, c, plan.ID, 80000, 20000)
	if r, _ := pp.Finish(old.ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("late finish: %d %s", r.Code, r.Body)
	}
	oldSchedule := pp.RecurringID(plan.ID)
	notices := planNotices(c, plan.ID)

	paid := pushPlanOccurrence(t, pp, plan.ID, oldSchedule, true, "synthetic-occ-old-1", "synthetic-tx-old-occ-1", 25000)
	pushAgain(t, pp, paid)
	pushPlanOccurrence(t, pp, plan.ID, oldSchedule, false, "synthetic-occ-old-2", "", 25000)
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "offered" || got.RecurringID != "" || got.Raw["authorization_text"] != nil || !strings.Contains(planAttentionLine(got), "isn't part of this plan") {
		t.Fatalf("offered plan after the old schedule's installments: %v", got.Raw)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-tx-old-occ-1'`); n != 1 {
		t.Fatalf("old installment recorded %d times, want 1", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id = $1`, plan.ID); n != 0 {
		t.Fatalf("the old schedule's installments count toward the plan: %d", n)
	}
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.plan_activated' AND record_id = $1`, plan.ID) != 0 {
		t.Fatal("the old schedule activated the plan")
	}
	// Each push tells staff, the repeat under a new event_id included.
	if n := planNotices(c, plan.ID); n != notices+3 {
		t.Fatalf("staff notices for the old schedule's installments: %d, want 3", n-notices)
	}

	// The scenario again, with the client authorizing the current offer before the old
	// push arrives, and the current session's setup unclear.
	other := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, other.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	earlier := pp.LastSession(other.ID)
	changeModulePlan(t, c, other.ID, 70000, 0)
	if r := c.AuthorizeModulePlan(c.Client, other.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize the new offer: %d %s", r.Code, r.Body)
	}
	current := pp.LastSession(other.ID)
	if r, _ := pp.Finish(earlier.ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("late finish: %d %s", r.Code, r.Body)
	}
	earlierSchedule := pp.RecurringID(other.ID)
	if r, _ := pp.Finish(current.ID, "outcome_unknown", nil); r.Code != http.StatusNoContent {
		t.Fatalf("unclear current setup: %d %s", r.Code, r.Body)
	}
	pushPlanOccurrence(t, pp, other.ID, earlierSchedule, true, "synthetic-occ-earlier-1", "synthetic-tx-earlier-occ-1", 35000)
	got = c.GetPaymentPlan(c.Attorney, other.ID)
	if got.Status != "offered" || got.RecurringID != "" || !strings.Contains(planAttentionLine(got), "couldn't say whether the plan was set up") {
		t.Fatalf("unclear plan after the earlier schedule's installment: %v", got.Raw)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-tx-earlier-occ-1'`); n != 1 {
		t.Fatalf("earlier installment recorded %d times, want 1", n)
	}
	pushPlanOccurrence(t, pp, other.ID, "synthetic-recurring-current", true, "synthetic-occ-current-1", "synthetic-tx-current-occ-1", 35000)
	got = c.GetPaymentPlan(c.Attorney, other.ID)
	if got.Status != "active" || got.RecurringID != "synthetic-recurring-current" || installmentStatus(t, got, 1) != "paid" {
		t.Fatalf("unclear plan after its own schedule's installment: %v", got.Raw)
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id = $1`, other.ID); n != 1 {
		t.Fatalf("plan installments: %d, want 1", n)
	}
}

// TestPLN58ModuleEarlierScheduleWhileActive: after the current session starts the plan
// with its own schedule, installments the module still runs on an earlier version's
// schedule don't count toward the plan: the installment count, status, completion and
// schedule id stay as they are, the money is recorded once, the plan is flagged and staff
// are told. A card change from a session the core didn't open is set aside the same way.
// A card change the core opened that comes back on a new schedule id moves the plan to
// it, and a cancel answer for another schedule isn't taken as the plan's cancel (PRD 5.8).
func TestPLN58ModuleEarlierScheduleWhileActive(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 10000, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	old := pp.LastSession(plan.ID)
	changeModulePlan(t, c, plan.ID, 60000, 0)
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize the new offer: %d %s", r.Code, r.Body)
	}
	current := pp.LastSession(plan.ID)
	if r, _ := pp.Finish(old.ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("late finish: %d %s", r.Code, r.Body)
	}
	oldSchedule := pp.RecurringID(plan.ID)
	if r, _ := pp.Finish(current.ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("current finish: %d %s", r.Code, r.Body)
	}
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	own := got.RecurringID
	if got.Status != "active" || own == "" || own == oldSchedule || own != pp.RecurringID(plan.ID) {
		t.Fatalf("plan after the current session: %v (old schedule %s)", got.Raw, oldSchedule)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)
	notices := planNotices(c, plan.ID)

	// The plan's own first installment counts.
	pushPlanOccurrence(t, pp, plan.ID, own, true, "synthetic-occ-own-1", "synthetic-tx-own-1", 30000)
	// The old schedule's installments don't, paid twice over (a repeat under a new
	// event_id) or failed.
	paid := pushPlanOccurrence(t, pp, plan.ID, oldSchedule, true, "synthetic-occ-old-1", "synthetic-tx-old-1", 30000)
	pushAgain(t, pp, paid)
	pushPlanOccurrence(t, pp, plan.ID, oldSchedule, true, "synthetic-occ-old-2", "synthetic-tx-old-2", 30000)
	pushPlanOccurrence(t, pp, plan.ID, oldSchedule, false, "synthetic-occ-old-3", "", 30000)
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "active" || got.RecurringID != own || installmentStatus(t, got, 1) != "paid" || installmentStatus(t, got, 2) == "paid" || !strings.Contains(planAttentionLine(got), "isn't part of this plan") {
		t.Fatalf("active plan after the old schedule's installments: %v", got.Raw)
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id = $1`, plan.ID); n != 1 {
		t.Fatalf("plan installments: %d, want 1", n)
	}
	for _, tx := range []string{"synthetic-tx-old-1", "synthetic-tx-old-2", "synthetic-tx-own-1"} {
		if n := c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = $1`, tx); n != 1 {
			t.Fatalf("%s recorded %d times, want 1", tx, n)
		}
	}
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.plan_activated' AND record_id = $1`, plan.ID) != 1 {
		t.Fatal("the plan was activated more than once")
	}
	if n := planNotices(c, plan.ID); n != notices+4 {
		t.Fatalf("staff notices for the old schedule's installments: %d, want 4", n-notices)
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plan_module_events WHERE plan_id = $1 AND set_aside AND recurring_id = $2`, plan.ID, oldSchedule); n != 5 {
		t.Fatalf("set-aside events on the old schedule: %d, want 5 (its finish and four installments)", n)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)

	// A card change finished for a session the core didn't open changes nothing.
	if r, _ := pp.PushEvent("plan.authorization_finished", map[string]any{"session_id": "synthetic-session-unknown", "plan_id": plan.ID, "operation": "update_method", "outcome": "updated",
		"recurring_id": oldSchedule, "down_payment": nil, "reason": nil, "finished_at": time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusNoContent {
		t.Fatalf("unknown card change: %d %s", r.Code, r.Body)
	}
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.RecurringID != own || !strings.Contains(planAttentionLine(got), "isn't part of this plan") || c.Count(`SELECT count(*) FROM core.events WHERE action = 'payment_plan.method_changed' AND record_id = $1`, plan.ID) != 0 {
		t.Fatalf("plan after an unknown card change: %v", got.Raw)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)

	// The plan's second installment completes it; an old installment after that leaves it
	// completed.
	pushPlanOccurrence(t, pp, plan.ID, own, true, "synthetic-occ-own-2", "synthetic-tx-own-2", 30000)
	pushPlanOccurrence(t, pp, plan.ID, oldSchedule, false, "synthetic-occ-old-4", "", 30000)
	if got = c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "completed" || got.RecurringID != own {
		t.Fatalf("plan after its own last installment: %v", got.Raw)
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id = $1`, plan.ID); n != 2 {
		t.Fatalf("plan installments: %d, want 2", n)
	}

	// A cancel answer about another schedule isn't the plan's cancel.
	running := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	c.AuthorizeModulePlan(c.Client, running.ID)
	if r, _ := pp.Finish(pp.LastSession(running.ID).ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("finish: %d %s", r.Code, r.Body)
	}
	// A card change the core opened for the plan's schedule may come back on a new
	// schedule id; the plan follows it, and that schedule's installments count.
	before := c.GetPaymentPlan(c.Attorney, running.ID).RecurringID
	if r := c.Client.Do("POST", "/api/v1/payment-plans/"+running.ID+"/method", map[string]any{}); r.Code != http.StatusOK {
		t.Fatalf("card change: %d %s", r.Code, r.Body)
	}
	if r, _ := pp.Finish(pp.LastSession(running.ID).ID, "updated", nil); r.Code != http.StatusNoContent {
		t.Fatalf("card change finished: %d %s", r.Code, r.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, running.ID); got.RecurringID == before || got.RecurringID != pp.RecurringID(running.ID) || planAttentionLine(got) != "" {
		t.Fatalf("plan after a card change on a new schedule id: %v", got.Raw)
	}
	pp.Occurrence(running.ID, true, coretest.PlanOccurrence{ProviderOccurrenceID: "synthetic-occ-running-1", DueOn: planDay(10), AmountCents: 30000, Attempts: 1, TransactionID: "synthetic-tx-running-1"})
	if got := c.GetPaymentPlan(c.Attorney, running.ID); got.Status != "active" || installmentStatus(t, got, 1) != "paid" {
		t.Fatalf("plan after an installment on its new schedule id: %v", got.Raw)
	}
	if _, err := planSuperuser(t, c).Exec(`UPDATE core.payment_plans SET recurring_id = 'synthetic-recurring-elsewhere' WHERE id = $1`, running.ID); err != nil {
		t.Fatal(err)
	}
	if r := c.Attorney.Do("POST", "/api/v1/payment-plans/"+running.ID+"/cancel", nil); r.Code != http.StatusBadGateway || r.JSON["code"] != "cancel_not_confirmed" {
		t.Fatalf("cancel answered for another schedule: %d %s", r.Code, r.Body)
	}
	if got := c.GetPaymentPlan(c.Attorney, running.ID); got.Status != "active" {
		t.Fatalf("plan after a cancel answered for another schedule: %v", got.Raw)
	}
}

// TestPLN58ModuleEarlierSessionSetupFailed: a late setup_failed from a session the core
// ended for a change of terms doesn't mark the new offer setup failed. Its down payment
// is recorded once and the plan is flagged, the flag stays through another change, and
// the client can still authorize. A setup_failed for the current offer still counts
// (PRD 5.8).
func TestPLN58ModuleEarlierSessionSetupFailed(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 10000, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	old := pp.LastSession(plan.ID)
	changeModulePlan(t, c, plan.ID, 70000, 15000)

	r, ev := pp.Finish(old.ID, "setup_failed", &coretest.PlanDownPayment{TransactionID: "synthetic-tx-old-failed", AmountCents: 10000, PaidAt: time.Now().UTC().Format(time.RFC3339)})
	if r.Code != http.StatusNoContent {
		t.Fatalf("late setup_failed: %d %s", r.Code, r.Body)
	}
	pushAgain(t, pp, ev)
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "offered" || got.Raw["down_payment_id"] != nil || !strings.Contains(planAttentionLine(got), "finished an earlier version of this plan") {
		t.Fatalf("plan after a late setup_failed of the earlier offer: %v", got.Raw)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-tx-old-failed'`); n != 1 {
		t.Fatalf("earlier down payment recorded %d times, want 1", n)
	}

	// Another change keeps the flag; the client can still authorize the newest offer.
	changeModulePlan(t, c, plan.ID, 75000, 15000)
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); !strings.Contains(planAttentionLine(got), "earlier version") {
		t.Fatalf("a change of terms cleared the flag: %v", got.Raw)
	}
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize while flagged: %d %s", r.Code, r.Body)
	}
	if r, _ := pp.Finish(pp.LastSession(plan.ID).ID, "setup_failed", &coretest.PlanDownPayment{TransactionID: "synthetic-tx-new-failed", AmountCents: 15000, PaidAt: time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusNoContent {
		t.Fatalf("current setup_failed: %d %s", r.Code, r.Body)
	}
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "setup_failed" || got.Raw["down_payment_id"] == nil {
		t.Fatalf("plan after the current session's setup_failed: %v", got.Raw)
	}
}

// planOccurrenceCount counts the installments recorded as plan's own.
func planOccurrenceCount(c *coretest.Core, plan string) int {
	return c.Count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id = $1`, plan)
}

// TestPLN58ModuleUnclearSetupInstallments: after create_plan ends with an unclear setup,
// the core records every installment of the plan as it arrives (payment.plans.v1). Which
// installments count depends on the unclear session alone, never on the plan's attention
// flag: Mark as checked, which staff click once they've checked with the module, doesn't
// change it. An installment on the unclear session's schedule starts the offered plan and
// counts, before or after Mark as checked and whatever other flag the plan has; a schedule
// the core set aside, one with no id, and the schedule of a session the core has since
// ended for a change of terms or a withdraw are still set aside (PRD 5.8).
func TestPLN58ModuleUnclearSetupInstallments(t *testing.T) {
	c, pp := planModuleFixture(t)

	// Checked, with an earlier version's schedule set aside on the way.
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 10000, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	old := pp.LastSession(plan.ID)
	changeModulePlan(t, c, plan.ID, 60000, 0)
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize the new offer: %d %s", r.Code, r.Body)
	}
	unclear := pp.LastSession(plan.ID)
	if r, _ := pp.Finish(old.ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("late finish: %d %s", r.Code, r.Body)
	}
	oldSchedule := pp.RecurringID(plan.ID)
	if r, _ := pp.Finish(unclear.ID, "outcome_unknown", nil); r.Code != http.StatusNoContent {
		t.Fatalf("unclear setup: %d %s", r.Code, r.Body)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "offered" || planAttentionLine(got) != "" {
		t.Fatalf("plan after Mark as checked: %v", got.Raw)
	}
	// The module holds a schedule, so the client's retry opens no session.
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusConflict || r.JSON["code"] != "already_active" {
		t.Fatalf("retry after Mark as checked: %d %s", r.Code, r.Body)
	}
	// The earlier version's schedule is still set aside, and flags the plan.
	pushPlanOccurrence(t, pp, plan.ID, oldSchedule, true, "synthetic-occ-unclear-old-1", "synthetic-tx-unclear-old-1", 30000)
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "offered" || got.RecurringID != "" || planOccurrenceCount(c, plan.ID) != 0 || !strings.Contains(planAttentionLine(got), "isn't part of this plan") {
		t.Fatalf("checked plan after the earlier schedule's installment: %v", got.Raw)
	}
	// The unclear session's schedule starts the plan and its installments count.
	pushPlanOccurrence(t, pp, plan.ID, "synthetic-recurring-unclear", true, "synthetic-occ-unclear-1", "synthetic-tx-unclear-1", 30000)
	got = c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "active" || got.RecurringID != "synthetic-recurring-unclear" || installmentStatus(t, got, 1) != "paid" || planOccurrenceCount(c, plan.ID) != 1 {
		t.Fatalf("checked plan after its own schedule's installment: %v", got.Raw)
	}
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.plan_activated' AND record_id = $1`, plan.ID) != 1 {
		t.Fatal("the installment didn't activate the plan once")
	}
	if n := c.Count(`SELECT count(*) FROM core.payment_plan_module_events WHERE plan_id = $1 AND set_aside AND recurring_id = 'synthetic-recurring-unclear'`, plan.ID); n != 0 {
		t.Fatalf("the unclear session's installment was set aside: %d", n)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/checked", nil)
	pushPlanOccurrence(t, pp, plan.ID, "synthetic-recurring-unclear", true, "synthetic-occ-unclear-2", "synthetic-tx-unclear-2", 30000)
	if got = c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "completed" || planOccurrenceCount(c, plan.ID) != 2 || planAttentionLine(got) != "" {
		t.Fatalf("plan after its second installment: %v", got.Raw)
	}

	// The same while the unclear flag is still set: the plan starts and keeps the flag.
	flagged := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, flagged.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	if r, _ := pp.Finish(pp.LastSession(flagged.ID).ID, "outcome_unknown", nil); r.Code != http.StatusNoContent {
		t.Fatalf("unclear setup: %d %s", r.Code, r.Body)
	}
	pushPlanOccurrence(t, pp, flagged.ID, "synthetic-recurring-flagged", false, "synthetic-occ-flagged-1", "", 30000)
	got = c.GetPaymentPlan(c.Attorney, flagged.ID)
	if got.RecurringID != "synthetic-recurring-flagged" || installmentStatus(t, got, 1) != "failed" || planOccurrenceCount(c, flagged.ID) != 1 ||
		!strings.Contains(planAttentionLine(got), "couldn't say whether the plan was set up") {
		t.Fatalf("flagged plan after its own schedule's failed installment: %v", got.Raw)
	}

	// An ended session's schedule is set aside after Mark as checked, and so is an
	// installment that names no schedule.
	ended := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, ended.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	if r, _ := pp.Finish(pp.LastSession(ended.ID).ID, "outcome_unknown", nil); r.Code != http.StatusNoContent {
		t.Fatalf("unclear setup: %d %s", r.Code, r.Body)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+ended.ID+"/checked", nil)
	pushPlanOccurrence(t, pp, ended.ID, "", true, "synthetic-occ-ended-0", "synthetic-tx-ended-0", 30000)
	if got = c.GetPaymentPlan(c.Attorney, ended.ID); got.Status != "offered" || planOccurrenceCount(c, ended.ID) != 0 {
		t.Fatalf("plan after an installment with no schedule: %v", got.Raw)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+ended.ID+"/checked", nil)
	changeModulePlan(t, c, ended.ID, 70000, 0)
	pushPlanOccurrence(t, pp, ended.ID, "synthetic-recurring-ended", true, "synthetic-occ-ended-1", "synthetic-tx-ended-1", 35000)
	got = c.GetPaymentPlan(c.Attorney, ended.ID)
	if got.Status != "offered" || got.RecurringID != "" || planOccurrenceCount(c, ended.ID) != 0 || !strings.Contains(planAttentionLine(got), "isn't part of this plan") {
		t.Fatalf("changed plan after the ended session's installment: %v", got.Raw)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-tx-ended-1'`); n != 1 {
		t.Fatalf("the ended session's installment recorded %d times, want 1", n)
	}
	withdrawn := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, withdrawn.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	if r, _ := pp.Finish(pp.LastSession(withdrawn.ID).ID, "outcome_unknown", nil); r.Code != http.StatusNoContent {
		t.Fatalf("unclear setup: %d %s", r.Code, r.Body)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+withdrawn.ID+"/checked", nil)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+withdrawn.ID+"/withdraw", nil)
	pushPlanOccurrence(t, pp, withdrawn.ID, "synthetic-recurring-withdrawn", true, "synthetic-occ-withdrawn-1", "synthetic-tx-withdrawn-1", 30000)
	if got = c.GetPaymentPlan(c.Attorney, withdrawn.ID); got.Status != "withdrawn" || got.RecurringID != "" || planOccurrenceCount(c, withdrawn.ID) != 0 {
		t.Fatalf("withdrawn plan after the ended session's installment: %v", got.Raw)
	}
}

// TestPLN58ModuleUnclearOutcomeOnlyFromOwnSession: only the finish of a plan's own
// create_plan session can record that its setup was unclear, so a finish naming that
// session for another plan, or as a card change, never lets an installment start it. The
// plan's own unclear finish still does (PRD 5.8).
func TestPLN58ModuleUnclearOutcomeOnlyFromOwnSession(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	session := pp.LastSession(plan.ID)
	other := c.OfferPaymentPlan(c.Open, c.ClientContact, 50000, 0, 2, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, other.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	finish := func(planID, operation string) {
		t.Helper()
		if r, _ := pp.PushEvent("plan.authorization_finished", map[string]any{"session_id": session.ID, "plan_id": planID, "operation": operation, "outcome": "outcome_unknown",
			"recurring_id": nil, "down_payment": nil, "reason": "Synthetic processor reported outcome_unknown.", "finished_at": time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusNoContent {
			t.Fatalf("finish for %s as %s: %d %s", planID, operation, r.Code, r.Body)
		}
	}
	finish(other.ID, "create_plan")
	finish(plan.ID, "update_method")
	pushPlanOccurrence(t, pp, plan.ID, "synthetic-recurring-foreign", true, "synthetic-occ-foreign-1", "synthetic-tx-foreign-1", 30000)
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "offered" || got.RecurringID != "" || planOccurrenceCount(c, plan.ID) != 0 {
		t.Fatalf("plan after finishes that aren't its own unclear setup: %v", got.Raw)
	}
	if got := c.GetPaymentPlan(c.Attorney, other.ID); got.Status != "offered" || strings.Contains(planAttentionLine(got), "couldn't say whether the plan was set up") {
		t.Fatalf("other plan after a finish naming a session it didn't open: %v", got.Raw)
	}
	finish(plan.ID, "create_plan")
	pushPlanOccurrence(t, pp, plan.ID, "synthetic-recurring-own", true, "synthetic-occ-own-unclear-1", "synthetic-tx-own-unclear-1", 30000)
	if got := c.GetPaymentPlan(c.Attorney, plan.ID); got.Status != "active" || got.RecurringID != "synthetic-recurring-own" || planOccurrenceCount(c, plan.ID) != 1 {
		t.Fatalf("plan after its own unclear setup and installment: %v", got.Raw)
	}
}

// TestPLN08ModuleChargeReportedAfterCancel: the module charged an installment just before
// the plan was cancelled and reports it after the cancel. Its push is still recorded: the
// installment, one payment and its trust deposit, with the plan kept cancelled
// (PRD 5.6, 5.8).
func TestPLN08ModuleChargeReportedAfterCancel(t *testing.T) {
	c, pp := planModuleFixture(t)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 90000, 0, 3, "month", planDay(10))
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	if r, _ := pp.Finish(pp.LastSession(plan.ID).ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("finish: %d %s", r.Code, r.Body)
	}
	dues := planDues(t, c.GetPaymentPlan(c.Attorney, plan.ID))
	if got := c.Attorney.Must(http.StatusOK, "POST", "/api/v1/payment-plans/"+plan.ID+"/cancel", nil); got.JSON["status"] != "cancelled" || !pp.Cancelled(plan.ID) {
		t.Fatalf("cancel: %s", got.Body)
	}
	paid, _ := pp.Occurrence(plan.ID, true, coretest.PlanOccurrence{ProviderOccurrenceID: "synthetic-late-occ", DueOn: dues[0], AmountCents: 30000, Attempts: 1, TransactionID: "synthetic-late-tx"})
	if paid.Code != http.StatusNoContent {
		t.Fatalf("installment reported after the cancel: %d %s", paid.Code, paid.Body)
	}
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	if got.Status != "cancelled" || installmentStatus(t, got, 1) != "paid" || got.Raw["paid_cents"] != float64(30000) {
		t.Fatalf("plan after a late installment: %v", got.Raw)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE source = 'synthetic-plans' AND reference_number = 'synthetic-late-tx' AND trust_entry_id IS NOT NULL`) != 1 {
		t.Fatal("the late installment isn't one trust deposit")
	}
}
