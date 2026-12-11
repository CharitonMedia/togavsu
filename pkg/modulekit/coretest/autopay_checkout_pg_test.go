package coretest_test

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"strings"
	"testing"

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

	// An answer that carries the address isn't kept for an Idempotency-Key replay: the
	// repeat runs again and opens a new page.
	keyed := c.Client.Do("POST", "/api/v1/payments/processor-initializations", autopayCheckoutBody(t, c), "Idempotency-Key", "synthetic-checkout-key")
	again := c.Client.Do("POST", "/api/v1/payments/processor-initializations", autopayCheckoutBody(t, c), "Idempotency-Key", "synthetic-checkout-key")
	if keyed.Code != http.StatusCreated || again.Code != http.StatusCreated || again.JSON["id"] == keyed.JSON["id"] ||
		keyed.JSON["authorization_url"] != pp.LastSession(keyed.JSON["id"].(string)).URL || again.JSON["authorization_url"] != pp.LastSession(again.JSON["id"].(string)).URL {
		t.Fatalf("keyed submissions: %d %s / %d %s", keyed.Code, keyed.Body, again.Code, again.Body)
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
		r := c.Client.Do("POST", "/api/v1/payments/processor-initializations", autopayCheckoutBody(t, c))
		calls := scheduleCalls(pp, "start_autopay_payment")
		if r.Code != tc.status || r.JSON["code"] != tc.code || r.JSON["authorization_url"] != nil || !strings.Contains(r.JSON["message"].(string), "Nothing was charged") {
			t.Fatalf("%s: %d %s", tc.name, r.Code, r.Body)
		}
		if len(calls) != before+1 {
			t.Fatalf("%s: start_autopay_payment calls %d, want %d", tc.name, len(calls), before+1)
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
