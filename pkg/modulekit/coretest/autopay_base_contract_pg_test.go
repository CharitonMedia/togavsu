package coretest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestAutopayModuleBaseContractEnrolls: a processor module that provides the five base
// payment.plans.v1 operations and not the optional start_autopay_payment still gets new
// invoice autopay, through the processor authorization grant the base contract describes.
// The pay page offers the autopay box, the processor initialization is authorized with the
// box ticked and answers no module page, the core makes no start_autopay_payment call,
// the module records the charge under its grant with its charge id, autopay turns on with
// that charge as its source, and a sent invoice is scheduled on the module from it.
func TestAutopayModuleBaseContractEnrolls(t *testing.T) {
	c := coretest.New(t)
	pp := coretest.NewPlanProcessor(c, "synthetic-plans").WithoutCheckout()
	c.Serve("synthetic-plans", pp.Handler)
	install2d(t, c, "synthetic-plans", []string{"contracts:provide", "payments:write", "trust:write"}, coretest.PlanProcessorBaseManifest, func(files map[string][]byte) {
		files[modulekit.ManifestFile] = []byte(strings.Replace(string(files[modulekit.ManifestFile]), "events:\n", "events:\n  - payment.processor_authorized\n", 1))
	})
	c.UsePlanProcessor("synthetic-plans")

	body := autopayCheckoutBody(t, c)
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", body)
	if start.JSON["autopay"] != true || start.JSON["status"] != "authorized" {
		t.Fatalf("initialization with the autopay box: %s", start.Body)
	}
	if _, ok := start.JSON["authorization_url"]; ok {
		t.Fatalf("a base contract module answered a page address: %s", start.Body)
	}
	if n := len(scheduleCalls(pp, "start_autopay_payment")); n != 0 {
		t.Fatalf("start_autopay_payment calls to a module that doesn't provide it: %d", n)
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay`) != 0 {
		t.Fatal("autopay turned on before the module charged")
	}

	// The module takes the payment as for any module payment and records it completed
	// under the grant, with its own charge id as the reference_number.
	if r := pp.Pay(start, "synthetic-base-charge-1"); r.Code != http.StatusCreated {
		t.Fatalf("module payment: %d %s", r.Code, r.Body)
	}
	list := c.Client.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay?status=active&matter_id="+c.Open, nil)
	rows, _ := list.JSON["data"].([]any)
	if len(rows) != 1 {
		t.Fatalf("autopay after the module payment: %s", list.Body)
	}
	row := rows[0].(map[string]any)
	if row["source_charge_id"] != "synthetic-base-charge-1" || row["source_payment_id"] != start.JSON["payment_id"] || row["processor"] != "synthetic-plans" ||
		row["cap_cents"] != float64(moduleChargeCap) || row["authorization_text"] != body["autopay_authorization_text"] {
		t.Fatalf("autopay source: %v", row)
	}
	autopay := row["id"].(string)

	invoice, balance := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != invoice || held[0].AmountCents != balance || held[0].SourceChargeID != "synthetic-base-charge-1" ||
		held[0].AutopayID != autopay || held[0].ScheduledFor <= time.Now().UTC().Format(time.DateOnly) {
		t.Fatalf("scheduled on the module: %+v for %d", held, balance)
	}
	if ch := autopayCharge(t, c, autopay, invoice); ch == nil || ch["status"] != "scheduled" || ch["processor"] != "synthetic-plans" {
		t.Fatalf("core's charge: %v", ch)
	}
	if pp.Refused() != 0 {
		t.Fatalf("calls refused: %d", pp.Refused())
	}
}
