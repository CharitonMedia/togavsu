package coretest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestPLNCoretestPlanFixtures runs the payment plan fixtures the client portal suite uses:
// offer, the client's read, authorize, one installment recorded by the plan check, another
// client kept away from a plan, and staff reading every plan.
func TestPLNCoretestPlanFixtures(t *testing.T) {
	c := coretest.New(t)
	c.EnablePaymentPlans()
	first := time.Now().AddDate(0, 0, 10).Format(time.DateOnly)
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 100000, 10000, 3, "month", first)
	if plan.Status != "offered" || plan.InstallmentCents != 30000 {
		t.Fatalf("offered plan: %+v", plan)
	}
	if got := c.GetPaymentPlan(c.Client, plan.ID); got.ID != plan.ID {
		t.Fatalf("client read: %+v", got)
	}
	if r := c.Client.Do("GET", "/portal/plans/"+plan.ID, nil); r.Code != http.StatusOK || !strings.Contains(r.Body, "authorize") {
		t.Fatalf("portal page: %d", r.Code)
	}
	plan = c.AuthorizePaymentPlan(c.Client, plan.ID)
	if plan.Status != "active" || plan.RecurringID == "" {
		t.Fatalf("authorized plan: %+v", plan)
	}
	recs := c.LawPay.Recurring()
	if len(recs) != 1 || recs[0].ID != plan.RecurringID || recs[0].MaxOccurrences != 3 {
		t.Fatalf("LawPay recurring: %+v", recs)
	}
	if charges := c.LawPay.Charges(); len(charges) != 1 || charges[0].Amount != "10000" {
		t.Fatalf("down payment charges: %+v", charges)
	}
	c.LawPay.ChargeInstallment(plan.RecurringID, first, true)
	if n := c.CheckPaymentPlans(); n != 1 {
		t.Fatalf("plan check read %d plans", n)
	}
	occ := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/payment-plans/"+plan.ID+"/occurrences", nil).Body
	if !strings.Contains(occ, `"paid"`) {
		t.Fatalf("occurrences: %s", occ)
	}
	if n := c.CheckPaymentPlans(); n != 1 || strings.Count(c.Attorney.Must(http.StatusOK, "GET", "/api/v1/payment-plans/"+plan.ID+"/occurrences", nil).Body, `"paid"`) != 1 {
		t.Fatal("a second check recorded the installment again")
	}

	matter, payer := c.Matter("Sample v. Placeholder", "avery@client.example", nil)
	other := c.OfferPaymentPlan(matter, payer, 50000, 0, 2, "month", first)
	if r := c.Client.Do("GET", "/api/v1/payment-plans/"+other.ID, nil); r.Code != http.StatusNotFound {
		t.Fatalf("client read another client's plan: %d", r.Code)
	}
	if r := c.Staff.Do("GET", "/api/v1/payment-plans/"+other.ID, nil); r.Code != http.StatusOK {
		t.Fatalf("staff read the plan: %d %s", r.Code, r.Body)
	}
}
