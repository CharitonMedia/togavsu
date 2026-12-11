package coretest_test

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestAutopayModuleOccurrenceThenGrantDepositsOnce: the module reports a held charge paid
// with an occurrence event first, then records the same transaction under a grant for a
// trust deposit on the matter. The grant's report is the same money, so it returns the
// autopay deposit: one payment, one trust deposit, the charge stays paid with it. The
// same transaction reported under a grant for another amount isn't the same money: it is
// refused with 409 and records nothing.
func TestAutopayModuleOccurrenceThenGrantDepositsOnce(t *testing.T) {
	c, pp := planModuleFixture(t)
	trust, _ := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open}).JSON["trust_account_id"].(string)
	if trust == "" {
		t.Fatal("no trust account")
	}
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-grant-dedupe")
	ledger := func(tx string) int {
		return c.Count(`SELECT count(*) FROM core.trust_ledger WHERE entry_type = 'deposit' AND description = 'Payment ' || $1`, tx)
	}
	payments := func(tx string) int {
		return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1`, tx)
	}
	held := func() coretest.ScheduledInvoice {
		inv, _ := sendModuleInvoice(t, c, 3)
		all := pp.ScheduledInvoices()
		si := all[len(all)-1]
		if si.InvoiceID != inv {
			t.Fatalf("schedule: %+v", all)
		}
		return si
	}

	si := held()
	tx := "synthetic-occurrence-then-grant"
	autopayPush(t, pp, http.StatusNoContent, true, autopay, si.InvoiceID, si.ID, si.ScheduledFor, tx, si.AmountCents)
	ch := chargeOf(t, c, autopay, si.ID)
	deposit, _ := ch["payment_id"].(string)
	if ch["status"] != "paid" || deposit == "" || payments(tx) != 1 || ledger(tx) != 1 {
		t.Fatalf("the occurrence's deposit: %v, %d payments, %d trust deposits", ch, payments(tx), ledger(tx))
	}
	got, _ := modulePayment(t, c, pp, c.Open, trust, "trust", "completed", tx, si.AmountCents)
	if got == "" || payments(tx) != 1 || ledger(tx) != 1 {
		t.Fatalf("after the grant's report: %d payments, %d trust deposits; want one", payments(tx), ledger(tx))
	}
	if ch := chargeOf(t, c, autopay, si.ID); ch["status"] != "paid" || ch["payment_id"] != deposit {
		t.Fatalf("the charge after the grant's report: %v", ch)
	}

	// Another amount under a grant for the same transaction is refused and records nothing.
	si = held()
	tx = "synthetic-occurrence-then-grant-other"
	autopayPush(t, pp, http.StatusNoContent, true, autopay, si.InvoiceID, si.ID, si.ScheduledFor, tx, si.AmountCents)
	cents := si.AmountCents + 100
	init := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", map[string]any{"processor_module_id": "synthetic-plans",
		"contact_id": c.ClientContact, "matter_id": c.Open, "amount_cents": cents, "destination": "trust", "trust_account_id": trust})
	payment, _ := init.JSON["payment_id"].(string)
	grant := pp.Grant(payment)
	rec := map[string]any{"contact_id": c.ClientContact, "matter_id": c.Open, "amount_cents": cents, "destination": "trust", "trust_account_id": trust,
		"method": "card", "status": "completed", "reference_number": tx}
	if r := c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments", rec, modules.TaskAuthorizationHeader, grant); r.Code != http.StatusConflict {
		t.Fatalf("a grant's report of other money: %d %s, want 409", r.Code, r.Body)
	}
	if payments(tx) != 1 || ledger(tx) != 1 {
		t.Fatalf("after the refused report: %d payments, %d trust deposits; want one", payments(tx), ledger(tx))
	}
}
