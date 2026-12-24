package coretest_test

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// autopayCheckoutBody is the pay page's processor-initializations body for a trust deposit
// with the autopay box ticked, from the pay/init answer.
func autopayCheckoutBody(t *testing.T, c *coretest.Core) map[string]any {
	t.Helper()
	init := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open})
	offer, _ := init.JSON["autopay"].(map[string]any)
	if offer == nil || offer["offered"] != true || init.JSON["trust_account_id"] == nil {
		t.Fatalf("no autopay box with the module: %s", init.Body)
	}
	return map[string]any{"processor_module_id": init.JSON["processor"], "contact_id": init.JSON["contact_id"], "matter_id": c.Open, "amount_cents": 5000,
		"destination": "trust", "trust_account_id": init.JSON["trust_account_id"], "autopay": true, "autopay_cap_cents": moduleChargeCap,
		"autopay_authorization_text": offer["authorization_text"]}
}

// TestAutopayModuleCheckout follows the client from the pay page's submission with the
// autopay box ticked to autopay on (batch 3 PRD 5.7 and 5.8): the core opens the module's
// page with start_autopay_payment and answers its authorization_url to the browser alone,
// the payer pays there, the module records the charge under its grant, and that charge
// becomes the autopay source. The module page's address is never stored or logged.
func TestAutopayModuleCheckout(t *testing.T) {
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(io.MultiWriter(prev, &logged))
	t.Cleanup(func() { log.SetOutput(prev) })

	c, pp := planModuleFixture(t)
	body := autopayCheckoutBody(t, c)
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", body)
	calls := scheduleCalls(pp, "start_autopay_payment")
	if len(calls) != 1 {
		t.Fatalf("start_autopay_payment calls: %+v", pp.Calls())
	}
	in := calls[0].Input
	if in["initialization_id"] != start.JSON["id"] || in["payment_id"] != start.JSON["payment_id"] || in["matter_id"] != c.Open ||
		in["contact_id"] != body["contact_id"] || in["amount_cents"] != float64(5000) || in["destination"] != "trust" ||
		in["trust_account_id"] != body["trust_account_id"] || !strings.HasPrefix(in["return_url"].(string), "https://") || !strings.HasSuffix(in["return_url"].(string), "/portal") {
		t.Fatalf("start_autopay_payment input: %v", in)
	}
	for k := range in {
		if strings.Contains(k, "token") || strings.Contains(k, "card") || strings.Contains(k, "authorization_text") || strings.Contains(k, "cap") {
			t.Fatalf("start_autopay_payment carried %s", k)
		}
	}
	session := pp.LastSession(start.JSON["id"].(string))
	if start.JSON["authorization_url"] != session.URL || !session.Open || start.JSON["autopay"] != true || start.JSON["status"] != "authorized" {
		t.Fatalf("the browser isn't sent to the module's page: %s, session %+v", start.Body, session)
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay`) != 0 {
		t.Fatal("autopay turned on before the module charged")
	}

	// The payer enters the card on the module's page; the module charges it and records
	// the payment completed with its charge id under the grant.
	if r := pp.Pay(start, "synthetic-checkout-charge-1"); r.Code != http.StatusCreated {
		t.Fatalf("module payment: %d %s", r.Code, r.Body)
	}
	list := c.Client.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay?status=active&matter_id="+c.Open, nil)
	rows, _ := list.JSON["data"].([]any)
	if len(rows) != 1 {
		t.Fatalf("autopay after the module payment: %s", list.Body)
	}
	row := rows[0].(map[string]any)
	if row["source_charge_id"] != "synthetic-checkout-charge-1" || row["source_payment_id"] != start.JSON["payment_id"] || row["processor"] != "synthetic-plans" ||
		row["cap_cents"] != float64(moduleChargeCap) || row["authorization_text"] != body["autopay_authorization_text"] {
		t.Fatalf("autopay source: %v", row)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE id = $1 AND reference_number = 'synthetic-checkout-charge-1' AND status = 'completed' AND destination = 'trust'`, start.JSON["payment_id"]); n != 1 {
		t.Fatalf("module payment rows: %d", n)
	}

	// An Idempotency-Key replay stays with the one initialization and payment the first
	// submission made: the module opens its page again for it (the address is fresh and
	// never kept), no second grant goes out, and the old session is ended. The same key
	// with another amount is a conflict. Once the payment is made, a replay says so.
	keyedBody := autopayCheckoutBody(t, c)
	grantsBefore := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'processor_initialization'`)
	keyed := c.Client.Do("POST", "/api/v1/payments/processor-initializations", keyedBody, "Idempotency-Key", "synthetic-checkout-key")
	first := pp.LastSession(keyed.JSON["id"].(string))
	again := c.Client.Do("POST", "/api/v1/payments/processor-initializations", keyedBody, "Idempotency-Key", "synthetic-checkout-key")
	if keyed.Code != http.StatusCreated || again.Code != http.StatusCreated || again.JSON["id"] != keyed.JSON["id"] || again.JSON["payment_id"] != keyed.JSON["payment_id"] ||
		keyed.JSON["authorization_url"] != first.URL || again.JSON["authorization_url"] != pp.LastSession(again.JSON["id"].(string)).URL {
		t.Fatalf("keyed submissions: %d %s / %d %s", keyed.Code, keyed.Body, again.Code, again.Body)
	}
	if n := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'processor_initialization'`); n != grantsBefore+1 {
		t.Fatalf("initializations after a keyed replay: %d, want %d", n, grantsBefore+1)
	}
	for _, s := range pp.Sessions() {
		if s.ID == first.ID && s.Open {
			t.Fatal("the first page stayed open after the replay opened it again")
		}
	}
	other := autopayCheckoutBody(t, c)
	other["amount_cents"] = 6000
	if r := c.Client.Do("POST", "/api/v1/payments/processor-initializations", other, "Idempotency-Key", "synthetic-checkout-key"); r.Code != http.StatusConflict {
		t.Fatalf("same key, another amount: %d %s", r.Code, r.Body)
	}
	if r := pp.Pay(again, "synthetic-checkout-keyed"); r.Code != http.StatusCreated {
		t.Fatalf("payment on the reopened page: %d %s", r.Code, r.Body)
	}
	if r := c.Client.Do("POST", "/api/v1/payments/processor-initializations", keyedBody, "Idempotency-Key", "synthetic-checkout-key"); r.Code != http.StatusConflict || r.JSON["authorization_url"] != nil {
		t.Fatalf("replay after the payment: %d %s", r.Code, r.Body)
	}

	// The module pages' addresses are in no core column and no log line.
	if holding(c, "synthetic-checkout-charge-1") == 0 {
		t.Fatal("the column scan found no stored charge id")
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
	if pp.Refused() != 0 {
		t.Fatalf("calls refused: %d", pp.Refused())
	}
}

// TestAutopayModuleCheckoutFails: when the module refuses start_autopay_payment, answers
// unavailable or its answer never reaches the core, the browser gets a plain error and no
// address, nothing is charged, and the initialization's grant can't record a payment. A
// module without the operation offers no autopay box.
func TestAutopayModuleCheckoutFails(t *testing.T) {
	c, pp := planModuleFixture(t)
	cases := []struct {
		name, code string
		status     int
		set        func()
	}{
		{"refused", "module_refused", http.StatusBadGateway, func() { pp.FailNext("start_autopay_payment", "invalid_input") }},
		{"unavailable", "module_unavailable", http.StatusBadGateway, func() { pp.SetUnavailable("start_autopay_payment", true) }},
		{"lost answer", "module_unavailable", http.StatusBadGateway, func() {
			pp.SetUnavailable("start_autopay_payment", false)
			pp.LoseNextAnswer("start_autopay_payment")
		}},
	}
	for _, tc := range cases {
		tc.set()
		before := len(scheduleCalls(pp, "start_autopay_payment"))
		body := autopayCheckoutBody(t, c)
		key := "synthetic-denied-" + tc.code + "-" + tc.name
		r := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", key)
		calls := scheduleCalls(pp, "start_autopay_payment")
		if r.Code != tc.status || r.JSON["code"] != tc.code || r.JSON["authorization_url"] != nil || !strings.Contains(r.JSON["message"].(string), "Nothing was charged") {
			t.Fatalf("%s: %d %s", tc.name, r.Code, r.Body)
		}
		if len(calls) != before+1 {
			t.Fatalf("%s: start_autopay_payment calls %d, want %d", tc.name, len(calls), before+1)
		}
		details, _ := r.JSON["details"].(map[string]any)
		if details["checkout_denied"] != true {
			t.Fatalf("%s: missing durable denial: %s", tc.name, r.Body)
		}
		replay := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", key)
		if replay.Code != http.StatusConflict || replay.JSON["code"] != "checkout_denied" || len(scheduleCalls(pp, "start_autopay_payment")) != before+1 {
			t.Fatalf("%s: denied replay: %d %s", tc.name, replay.Code, replay.Body)
		}
		in := calls[len(calls)-1].Input
		payment := in["payment_id"].(string)
		grant := pp.Grant(payment)
		if grant == "" {
			t.Fatalf("%s: no grant delivered", tc.name)
		}
		pay := c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments", map[string]any{"contact_id": in["contact_id"], "matter_id": in["matter_id"],
			"amount_cents": in["amount_cents"], "destination": "trust", "trust_account_id": in["trust_account_id"], "method": "card", "status": "completed",
			"reference_number": "synthetic-stray-" + payment}, modules.TaskAuthorizationHeader, grant)
		if pay.Code != http.StatusForbidden {
			t.Fatalf("%s: a payment under the refused initialization's grant: %d %s", tc.name, pay.Code, pay.Body)
		}
		if c.Count(`SELECT count(*) FROM core.payments WHERE id = $1`, payment) != 0 || c.Count(`SELECT count(*) FROM core.invoice_autopay`) != 0 {
			t.Fatalf("%s: a payment or autopay was recorded", tc.name)
		}
	}
	// The module answers again: the next submission opens its page.
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", autopayCheckoutBody(t, c))
	if start.JSON["authorization_url"] != pp.LastSession(start.JSON["id"].(string)).URL {
		t.Fatalf("after the module came back: %s", start.Body)
	}
}

// TestAutopayModuleCheckoutPendingGrant: while the core still waits for the module's answer
// to start_autopay_payment, the initialization's grant records nothing, even though the
// module already holds it. The same holds when the core stopped before it could deny a
// call that never got an answer: the grant stays shut until a checkout is answered.
func TestAutopayModuleCheckoutPendingGrant(t *testing.T) {
	c, pp := planModuleFixture(t)
	early := func(in map[string]any, charge string) coretest.Resp {
		payment := in["payment_id"].(string)
		grant := pp.Grant(payment)
		if grant == "" {
			t.Fatalf("no grant delivered for %s before the answer", payment)
		}
		return c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments", map[string]any{"contact_id": in["contact_id"], "matter_id": in["matter_id"],
			"amount_cents": in["amount_cents"], "destination": "trust", "trust_account_id": in["trust_account_id"], "method": "card", "status": "completed",
			"reference_number": charge}, modules.TaskAuthorizationHeader, grant)
	}

	// The module records a payment under the grant before it answers.
	var during coretest.Resp
	pp.BeforeNextCheckoutAnswer(func(in map[string]any) { during = early(in, "synthetic-early-charge") })
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", autopayCheckoutBody(t, c))
	if during.Code != http.StatusForbidden {
		t.Fatalf("a payment while the checkout waited: %d %s", during.Code, during.Body)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE id = $1`, start.JSON["payment_id"]) != 0 || c.Count(`SELECT count(*) FROM core.invoice_autopay`) != 0 {
		t.Fatal("a payment or autopay was recorded while the checkout waited")
	}
	// Once answered, the client's own payment on the page records as usual.
	if r := pp.Pay(start, "synthetic-checkout-after-answer"); r.Code != http.StatusCreated {
		t.Fatalf("payment after the answer: %d %s", r.Code, r.Body)
	}

	// The core stopped after sending the call and before it could deny it: the stored
	// checkout still waits, and its grant records nothing.
	var in map[string]any
	pp.LoseNextAnswer("start_autopay_payment")
	lost := c.Client.Do("POST", "/api/v1/payments/processor-initializations", autopayCheckoutBody(t, c))
	if lost.Code != http.StatusBadGateway {
		t.Fatalf("lost answer: %d %s", lost.Code, lost.Body)
	}
	calls := scheduleCalls(pp, "start_autopay_payment")
	in = calls[len(calls)-1].Input
	if n := c.Count(`WITH u AS (UPDATE billing_records SET body = jsonb_set(jsonb_set(jsonb_set(body::jsonb, '{revoked}', 'false'), '{status}', '"authorized"'), '{checkout,status}', '"waiting"')::text
		WHERE kind = 'processor_initialization' AND id = $1 RETURNING 1) SELECT count(*) FROM u`, in["initialization_id"]); n != 1 {
		t.Fatalf("initializations put back to waiting: %d", n)
	}
	if r := early(in, "synthetic-after-crash"); r.Code != http.StatusForbidden {
		t.Fatalf("a payment under a checkout the core never finished: %d %s", r.Code, r.Body)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE id = $1`, in["payment_id"]) != 0 {
		t.Fatal("a payment was recorded under a checkout the core never finished")
	}
}

// TestAutopayModuleCheckoutReplayLostAccess: an Idempotency-Key replay checks the caller
// again before the module's page opens. A client who lost the matter after the first
// submission gets the same answer a new submission for that matter gets, and the module
// is not asked for a page.
func TestAutopayModuleCheckoutReplayLostAccess(t *testing.T) {
	c, pp := planModuleFixture(t)
	body := autopayCheckoutBody(t, c)
	first := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", "synthetic-lost-access-key")
	if first.Code != http.StatusCreated || first.JSON["authorization_url"] == nil {
		t.Fatalf("first submission: %d %s", first.Code, first.Body)
	}
	calls := len(scheduleCalls(pp, "start_autopay_payment"))

	loseClientAccess(t, c)
	fresh := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body)
	if fresh.Code != http.StatusNotFound {
		t.Fatalf("a new submission for the lost matter: %d %s", fresh.Code, fresh.Body)
	}
	replay := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", "synthetic-lost-access-key")
	if replay.Code != fresh.Code || replay.JSON["code"] != fresh.JSON["code"] || replay.JSON["authorization_url"] != nil {
		t.Fatalf("replay after losing access: %d %s, want %d %s", replay.Code, replay.Body, fresh.Code, fresh.Body)
	}
	if n := len(scheduleCalls(pp, "start_autopay_payment")); n != calls {
		t.Fatalf("start_autopay_payment calls after the refused replay: %d, want %d", n, calls)
	}
	if !pp.LastSession(first.JSON["id"].(string)).Open {
		t.Fatal("the refused replay ended the first page")
	}
}

// checkoutPayment presents one payment for initialization start under its grant, as the
// module would, with status and charge as its reference.
func checkoutPayment(c *coretest.Core, pp *coretest.PlanProcessor, start coretest.Resp, status, charge string) coretest.Resp {
	body := map[string]any{"contact_id": start.JSON["contact_id"], "matter_id": start.JSON["matter_id"], "amount_cents": start.JSON["amount_cents"],
		"destination": start.JSON["destination"], "trust_account_id": start.JSON["trust_account_id"], "method": "card", "status": status, "reference_number": charge}
	return c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments", body, modules.TaskAuthorizationHeader, pp.Grant(start.JSON["payment_id"].(string)))
}

// checkoutSetAside checks a checkout payment set aside after its client lost access: the
// money recorded once as a completed trust deposit, no autopay, the initialization marked,
// one set-aside line in the payment error log and one email and notice to the responsible attorney.
func checkoutSetAside(t *testing.T, c *coretest.Core, start coretest.Resp, charge string, mails int) {
	t.Helper()
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE id = $1 AND reference_number = $2 AND status = 'completed' AND destination = 'trust'`, start.JSON["payment_id"], charge); n != 1 {
		t.Fatalf("the charge the module collected was not kept as a trust deposit: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay`); n != 0 {
		t.Fatalf("autopay turned on for a client who lost access: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'processor_initialization' AND id = $1 AND body::jsonb ? 'set_aside_at'`, start.JSON["id"]); n != 1 {
		t.Fatalf("initialization not set aside: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'payment_error_log' AND body LIKE '%set it aside for staff%' AND body LIKE '%' || $1 || '%'`, charge); n != 1 {
		t.Fatalf("set-aside log rows: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'payment_error_log' AND body LIKE '%PAY-AUTOPAY-SAVE%'`); n != 0 {
		t.Fatalf("autopay was tried for a set-aside payment: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.notifications WHERE kind = 'invoice_autopay_attention' AND link = '/billing/payments' AND user_id = $1`, c.Attorney.ID); n != 1 {
		t.Fatalf("attorney notices: %d", n)
	}
	c.DeliverMail()
	told := 0
	for _, m := range c.Mail.To(c.Attorney.Email)[mails:] {
		if strings.Contains(m.Data, "Check a payment from a client who lost access") && strings.Contains(m.Data, charge) {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("staff emails: %d", told)
	}
}

// TestAutopayModuleCheckoutLostAccessBeforePayment: a client who lost the matter after
// the module's page opened can't have a new payment recorded through the grant: a pending
// one is refused and nothing is written. The module's completed charge is money already
// collected, so it is kept once as a trust deposit but set aside: no autopay, the
// initialization is marked, and the responsible attorney is told by email and notice.
func TestAutopayModuleCheckoutLostAccessBeforePayment(t *testing.T) {
	c, pp := planModuleFixture(t)
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", autopayCheckoutBody(t, c))
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	loseClientAccess(t, c)
	if r := checkoutPayment(c, pp, start, "pending", "synthetic-lost-access-charge"); r.Code != http.StatusForbidden {
		t.Fatalf("pending payment after losing access: %d %s", r.Code, r.Body)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE id = $1`, start.JSON["payment_id"]); n != 0 {
		t.Fatalf("a payment was recorded for a client who lost access: %d", n)
	}
	if r := pp.Pay(start, "synthetic-lost-access-charge"); r.Code != http.StatusCreated {
		t.Fatalf("completed module payment after losing access: %d %s", r.Code, r.Body)
	}
	if r := checkoutPayment(c, pp, start, "completed", "synthetic-lost-access-charge"); r.Code != http.StatusCreated {
		t.Fatalf("repeat of the completed payment: %d %s", r.Code, r.Body)
	}
	checkoutSetAside(t, c, start, "synthetic-lost-access-charge", mails)
}

// TestAutopayModuleCheckoutLostAccessBeforeCompletion: a pending payment recorded while the
// client could still pay, completed by the module after the client lost access, is kept
// as the trust deposit and set aside in the same way, with no autopay.
func TestAutopayModuleCheckoutLostAccessBeforeCompletion(t *testing.T) {
	c, pp := planModuleFixture(t)
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", autopayCheckoutBody(t, c))
	if r := checkoutPayment(c, pp, start, "pending", "synthetic-ach-charge"); r.Code != http.StatusCreated {
		t.Fatalf("pending payment: %d %s", r.Code, r.Body)
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	loseClientAccess(t, c)
	grant := pp.Grant(start.JSON["payment_id"].(string))
	done := func() coretest.Resp {
		return c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments/"+start.JSON["payment_id"].(string)+"/status", map[string]any{"status": "completed"},
			modules.TaskAuthorizationHeader, grant)
	}
	if r := done(); r.Code != http.StatusOK {
		t.Fatalf("completing the pending payment after losing access: %d %s", r.Code, r.Body)
	}
	if r := done(); r.Code != http.StatusOK {
		t.Fatalf("repeat completion: %d %s", r.Code, r.Body)
	}
	checkoutSetAside(t, c, start, "synthetic-ach-charge", mails)
}

// TestAutopayModuleCheckoutConcurrentKey: first submissions with one Idempotency-Key sent
// at the same moment make one initialization, one grant and one call to the module. The
// others get a conflict while that call still waits; once it is answered, a replay
// returns the same initialization.
func TestAutopayModuleCheckoutConcurrentKey(t *testing.T) {
	const racers = 4
	c, pp := planModuleFixture(t)
	body := autopayCheckoutBody(t, c)
	before := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'processor_initialization'`)
	finished := make(chan struct{}, racers)
	// The first call to reach the module waits until every other submission has answered.
	pp.BeforeNextCheckoutAnswer(func(map[string]any) {
		for range racers - 1 {
			<-finished
		}
	})
	start := make(chan struct{})
	answers := make([]coretest.Resp, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			answers[i] = c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", "synthetic-race-key")
			finished <- struct{}{}
		}()
	}
	close(start)
	wg.Wait()

	created, conflicts := 0, 0
	var init string
	for _, r := range answers {
		switch r.Code {
		case http.StatusCreated:
			created++
			init, _ = r.JSON["id"].(string)
		case http.StatusConflict:
			conflicts++
			if r.JSON["authorization_url"] != nil {
				t.Fatalf("a conflict carried a page: %s", r.Body)
			}
		default:
			t.Fatalf("concurrent submission: %d %s", r.Code, r.Body)
		}
	}
	if n := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'processor_initialization'`); n != before+1 {
		t.Fatalf("initializations from %d concurrent submissions with one key: %d, want 1", racers, n-before)
	}
	if n := len(scheduleCalls(pp, "start_autopay_payment")); n != 1 || created != 1 || conflicts != racers-1 {
		t.Fatalf("start_autopay_payment calls %d, created %d, conflicts %d", n, created, conflicts)
	}
	grants := 0
	for _, call := range scheduleCalls(pp, "start_autopay_payment") {
		if pp.Grant(call.Input["payment_id"].(string)) != "" {
			grants++
		}
	}
	if grants != 1 {
		t.Fatalf("grants: %d", grants)
	}
	again := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", "synthetic-race-key")
	if again.Code != http.StatusCreated || again.JSON["id"] != init || again.JSON["authorization_url"] != pp.LastSession(init).URL {
		t.Fatalf("replay once the first page opened: %d %s", again.Code, again.Body)
	}
}

// TestAutopayModuleCheckoutReplayRacesPayment: the module records the checkout's payment,
// pending or completed, after an Idempotency-Key replay has read the initialization and
// before it locks it to open the module's page again. The replay checks for the payment
// under the initialization's row lock, the one the module's createPayment and
// updatePaymentStatus take, so it sees the payment, answers that it was made, and changes
// nothing: no second start_autopay_payment call goes out, and the grant the payment still
// needs is not revoked even when the module would have refused to open a page.
func TestAutopayModuleCheckoutReplayRacesPayment(t *testing.T) {
	cases := []struct {
		name, status, charge string
		refuse               bool
	}{
		{"pending payment, module would refuse the page", "pending", "synthetic-race-pending", true},
		{"completed payment, module would open a page", "completed", "synthetic-race-completed", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, pp := planModuleFixture(t)
			body := autopayCheckoutBody(t, c)
			key := "synthetic-race-key-" + tc.status
			first := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", key)
			if first.Code != http.StatusCreated || first.JSON["authorization_url"] == nil {
				t.Fatalf("first submission: %d %s", first.Code, first.Body)
			}
			id, payment := first.JSON["id"].(string), first.JSON["payment_id"].(string)
			grant := pp.Grant(payment)
			if grant == "" {
				t.Fatal("no grant delivered")
			}
			calls := len(scheduleCalls(pp, "start_autopay_payment"))

			// The module records the payment on the page that is still open, at the point
			// between the replay's first reads and its locked transaction.
			var during coretest.Resp
			var fired atomic.Bool
			billing.OnAutopayReopenForTest(func(init domain.ID) {
				if string(init) != id || fired.Swap(true) {
					return
				}
				during = c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments", map[string]any{"contact_id": first.JSON["contact_id"],
					"matter_id": first.JSON["matter_id"], "amount_cents": first.JSON["amount_cents"], "destination": "trust",
					"trust_account_id": first.JSON["trust_account_id"], "method": "card", "status": tc.status, "reference_number": tc.charge},
					modules.TaskAuthorizationHeader, grant)
			})
			t.Cleanup(func() { billing.OnAutopayReopenForTest(nil) })
			if tc.refuse {
				pp.FailNext("start_autopay_payment", "invalid_input")
			}
			replay := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", key)
			billing.OnAutopayReopenForTest(nil)
			if !fired.Load() || during.Code != http.StatusCreated {
				t.Fatalf("the module's %s payment during the replay: fired %v, %d %s", tc.status, fired.Load(), during.Code, during.Body)
			}
			if msg, _ := replay.JSON["message"].(string); replay.Code != http.StatusConflict || replay.JSON["authorization_url"] != nil || !strings.Contains(msg, "already made") {
				t.Fatalf("replay after the module recorded the payment: %d %s", replay.Code, replay.Body)
			}
			if n := len(scheduleCalls(pp, "start_autopay_payment")); n != calls {
				t.Fatalf("start_autopay_payment calls after the replay: %d, want %d (a second checkout opened)", n, calls)
			}
			if n := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'processor_initialization' AND id = $1 AND body::jsonb->>'status' = 'authorized'
				AND body::jsonb->>'revoked' = 'false' AND body::jsonb->'checkout'->>'status' = 'answered'`, id); n != 1 {
				t.Fatalf("the replay changed the initialization or revoked its grant: %d", n)
			}

			// The grant still carries the payment to the end: a pending one completes.
			if tc.status == "pending" {
				done := c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments/"+payment+"/status", map[string]any{"status": "completed"},
					modules.TaskAuthorizationHeader, grant)
				if done.Code != http.StatusOK {
					t.Fatalf("completing the pending payment after the replay: %d %s", done.Code, done.Body)
				}
			}
			if n := c.Count(`SELECT count(*) FROM core.payments WHERE id = $1 AND reference_number = $2 AND status = 'completed' AND destination = 'trust'`, payment, tc.charge); n != 1 {
				t.Fatalf("completed payment rows: %d", n)
			}
			if n := c.Count(`SELECT count(*) FROM core.invoice_autopay WHERE source_charge_id = $1`, tc.charge); n != 1 {
				t.Fatalf("autopay from the module's charge: %d", n)
			}
		})
	}
}

// A previously opened payment can complete while a replacement page is being opened.
func TestAutopayModuleCheckoutPaymentDuringReplacement(t *testing.T) {
	for _, status := range []string{"pending", "completed"} {
		t.Run(status, func(t *testing.T) {
			c, pp := planModuleFixture(t)
			body := autopayCheckoutBody(t, c)
			key := "synthetic-replacement-" + status
			first := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", key)
			if first.Code != http.StatusCreated {
				t.Fatal(first.Code, first.Body)
			}
			var during coretest.Resp
			pp.BeforeNextCheckoutAnswer(func(map[string]any) {
				during = checkoutPayment(c, pp, first, status, "synthetic-replacement-charge-"+status)
			})
			replay := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", key)
			if during.Code != http.StatusCreated {
				t.Fatalf("callback during replacement: %d %s", during.Code, during.Body)
			}
			if replay.Code != http.StatusConflict || replay.JSON["authorization_url"] != nil {
				t.Fatalf("replay after payment: %d %s", replay.Code, replay.Body)
			}
			if status == "pending" {
				done := c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments/"+first.JSON["payment_id"].(string)+"/status", map[string]any{"status": "completed"}, modules.TaskAuthorizationHeader, pp.Grant(first.JSON["payment_id"].(string)))
				if done.Code != http.StatusOK {
					t.Fatal(done.Code, done.Body)
				}
			}
			if c.Count(`SELECT count(*) FROM core.payments WHERE id = $1 AND status = 'completed'`, first.JSON["payment_id"]) != 1 {
				t.Fatal("payment was lost")
			}
		})
	}
}

func TestAutopayModuleCheckoutRefusedReplacementKeepsGrant(t *testing.T) {
	c, pp := planModuleFixture(t)
	body := autopayCheckoutBody(t, c)
	key := "synthetic-refused-replacement"
	first := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", key)
	if first.Code != http.StatusCreated {
		t.Fatal(first.Code, first.Body)
	}
	pp.FailNext("start_autopay_payment", "invalid_input")
	again := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body, "Idempotency-Key", key)
	details, _ := again.JSON["details"].(map[string]any)
	if again.Code != http.StatusBadGateway || again.JSON["code"] != "module_unavailable" || details["checkout_denied"] == true || strings.Contains(again.Body, "Nothing was charged") || again.JSON["authorization_url"] != nil {
		t.Fatal(again.Code, again.Body)
	}
	if r := checkoutPayment(c, pp, first, "completed", "synthetic-previous-page-charge"); r.Code != http.StatusCreated {
		t.Fatal(r.Code, r.Body)
	}
}

// A simulated database failure after the provider answers leaves a durable request.
// The next attempt must reuse that request, not create another payment or grant.
func TestAutopayModuleCheckoutRecoversInterruptedAnswer(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		name := "first"
		if reopen {
			name = "replacement"
		}
		t.Run(name, func(t *testing.T) {
			c, pp := planModuleFixture(t)
			body := autopayCheckoutBody(t, c)
			key := "synthetic-recover-checkout"
			path := "/api/v1/payments/processor-initializations"
			if reopen {
				if first := c.Client.Do("POST", path, body, "Idempotency-Key", key); first.Code != http.StatusCreated {
					t.Fatalf("first checkout: %d %s", first.Code, first.Body)
				}
			}
			allow := c.RefuseUpdates("billing_records", "NEW.kind = 'processor_initialization' AND NEW.body::jsonb->'checkout'->>'status' = 'answered'")
			failed := c.Client.Do("POST", path, body, "Idempotency-Key", key)
			if failed.Code < 400 {
				t.Fatalf("final write did not fail: %d", failed.Code)
			}
			allow()
			calls := scheduleCalls(pp, "start_autopay_payment")
			last := calls[len(calls)-1]
			replay := c.Client.Do("POST", path, body, "Idempotency-Key", key)
			if replay.Code != http.StatusCreated || replay.JSON["id"] != last.Input["initialization_id"] || replay.JSON["payment_id"] != last.Input["payment_id"] {
				t.Fatalf("checkout not recovered: %d %s", replay.Code, replay.Body)
			}
			calls = scheduleCalls(pp, "start_autopay_payment")
			if len(calls) < 2 || calls[len(calls)-1].RequestID != last.RequestID {
				t.Fatal("recovery allocated a fresh provider request")
			}
			if r := pp.Pay(replay, "synthetic-recovered-checkout"); r.Code != http.StatusCreated {
				t.Fatalf("recovered grant did not record payment: %d %s", r.Code, r.Body)
			}
		})
	}
}

// loseClientAccess takes the client user's party on the open matter off the client role,
// so the client can no longer reach the matter. The core refuses that change while a
// payment is pending, so the role is written straight to the practice store.
func loseClientAccess(t *testing.T, c *coretest.Core) {
	t.Helper()
	parties := c.Admin.Must(http.StatusOK, "GET", "/api/v1/matter-parties?matter_id="+c.Open, nil).JSON["data"].([]any)
	for _, raw := range parties {
		party := raw.(map[string]any)
		if party["contact_id"] == c.ClientContact && party["role"] == "client" {
			c.SetPartyRole(party["id"].(string), "witness")
			return
		}
	}
	t.Fatal("no client party for the client user on the open matter")
}
