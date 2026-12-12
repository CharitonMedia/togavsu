package coretest_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestAutopayFixturesOnPostgres shows the client-portal lane's autopay fixtures: the
// client ticks the box on the core pay page, a sent invoice is scheduled at the stand-in
// LawPay, RunScheduled and PollAutopay record it, and the client's own stop cancels what
// is still scheduled (PLN-10, PLN-12, MOD-CPT-02).
func TestAutopayFixturesOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.LawPay.ConfigureTrust()
	init := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open})
	offer, _ := init.JSON["autopay"].(map[string]any)
	if offer == nil || offer["offered"] != true {
		t.Fatalf("no autopay box: %s", init.Body)
	}
	paid := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": "synthetic-card-token", "session_token": init.JSON["session_token"],
		"amount_cents": 5000, "autopay": true, "autopay_cap_cents": offer["default_cap_cents"], "autopay_authorization_text": offer["authorization_text"]})
	autopay, _ := paid.JSON["autopay_id"].(string)
	if autopay == "" {
		t.Fatalf("autopay not on: %s", paid.Body)
	}

	send := func() float64 {
		c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": c.Open, "worked_on": time.Now().UTC().Format(time.DateOnly),
			"increments": 10, "description": "Synthetic drafting", "activity_type_id": c.Activity, "billable": true, "rate_cents": 30000})
		drafts := c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": c.Open})
		id := drafts.JSON["data"].([]any)[0].(map[string]any)["id"].(string)
		c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/approve", nil)
		return c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"}).JSON["balance_due_cents"].(float64)
	}
	balance := send()
	sched := c.LawPay.Scheduled()
	if len(sched) != 1 || float64(sched[0].AmountCents) != balance || sched[0].Status != "ACTIVE" || sched[0].ChargeID != paid.JSON["lawpay_transaction_id"] {
		t.Fatalf("scheduled %+v for %v", sched, balance)
	}
	if !c.LawPay.RunScheduled(sched[0].ID, true) {
		t.Fatal("charge not run")
	}
	c.PollAutopay()
	got := c.Client.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil)
	charges, _ := got.JSON["charges"].([]any)
	if len(charges) != 1 || charges[0].(map[string]any)["status"] != "paid" {
		t.Fatalf("charge after poll: %s", got.Body)
	}

	send()
	if sched = c.LawPay.Scheduled(); len(sched) != 2 || sched[1].Status != "ACTIVE" {
		t.Fatalf("second invoice %+v", sched)
	}
	c.Client.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
	if sched = c.LawPay.Scheduled(); sched[1].Status != "CANCELED" {
		t.Fatalf("after stop %+v", sched)
	}
}
