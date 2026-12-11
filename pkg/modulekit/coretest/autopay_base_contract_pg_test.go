package coretest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestPayPageOffersNoAutopayWithoutModulePage: a processor module that provides the five
// base payment.plans.v1 operations and not start_autopay_payment gets no autopay box. The
// pay page has no card or bank account fields for a module, and an ordinary module payment
// on it gives the client none either, so the only place a client can pay a module is the
// page start_autopay_payment opens. Driven by the client's pay page, the box stays hidden,
// the page says the module handles the payment as it does for any module, and nothing is
// sent; it never tells the client the module has a payment that was never made. A
// submission with autopay set anyway is refused before anything is stored or granted.
func TestPayPageOffersNoAutopayWithoutModulePage(t *testing.T) {
	c := coretest.New(t)
	pp := coretest.NewPlanProcessor(c, "synthetic-plans").WithoutCheckout()
	c.Serve("synthetic-plans", pp.Handler)
	install2d(t, c, "synthetic-plans", []string{"contracts:provide", "payments:write", "trust:write"}, coretest.PlanProcessorBaseManifest, func(files map[string][]byte) {
		files[modulekit.ManifestFile] = []byte(strings.Replace(string(files[modulekit.ManifestFile]), "events:\n", "events:\n  - payment.processor_authorized\n", 1))
	})
	c.UsePlanProcessor("synthetic-plans")

	run := driveClientPayPage(t, c)
	if !run.Before.AutopayHidden || run.After != nil || run.Before.Loaded != 0 {
		t.Fatalf("autopay box with a module that has no page for it: %+v, after %+v", run.Before, run.After)
	}
	if !strings.Contains(run.Before.Error, "selected payment processor module") || strings.Contains(run.Before.Error, "has your payment") {
		t.Fatalf("pay page with the module: %q", run.Before.Error)
	}
	if init := run.answer("/api/v1/portal/pay/init"); init == nil || init.JSON["processor"] != "synthetic-plans" {
		t.Fatalf("pay init from the page: %+v", run.Log)
	} else if offer, _ := init.JSON["autopay"].(map[string]any); offer != nil && offer["offered"] == true {
		t.Fatalf("autopay offered: %s", init.Body)
	}
	if run.answer("/api/v1/payments/processor-initializations") != nil {
		t.Fatalf("the page sent a processor initialization: %+v", run.Log)
	}

	init := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open})
	forced := c.Client.Do("POST", "/api/v1/payments/processor-initializations", map[string]any{"processor_module_id": "synthetic-plans",
		"contact_id": init.JSON["contact_id"], "matter_id": c.Open, "amount_cents": 5000, "destination": "trust", "trust_account_id": init.JSON["trust_account_id"],
		"autopay": true, "autopay_cap_cents": moduleChargeCap, "autopay_authorization_text": "Synthetic terms"})
	if forced.Code != http.StatusConflict || forced.JSON["code"] != "autopay_unavailable" {
		t.Fatalf("autopay forced on a module without its page: %d %s", forced.Code, forced.Body)
	}
	if n := c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'processor_initialization'`); n != 0 {
		t.Fatalf("processor initializations stored: %d", n)
	}
	if n := len(scheduleCalls(pp, "start_autopay_payment")); n != 0 || pp.Refused() != 0 {
		t.Fatalf("calls to the module: %d start_autopay_payment, %d refused", n, pp.Refused())
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay`) != 0 {
		t.Fatal("autopay turned on")
	}
}
