package coretest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// modulePayment has staff start a payment through the plan processor module on matter and
// the module record it with status and reference, as a portal or staff payment the module
// charged on its own page would be. It returns the payment id and the grant, which the
// module uses again to complete a pending payment.
func modulePayment(t *testing.T, c *coretest.Core, pp *coretest.PlanProcessor, matter, trust, destination, status, reference string, cents int64) (string, string) {
	t.Helper()
	body := map[string]any{"processor_module_id": "synthetic-plans", "contact_id": c.ClientContact, "matter_id": matter, "amount_cents": cents, "destination": destination}
	if destination == "trust" {
		body["trust_account_id"] = trust
	}
	init := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", body)
	payment, _ := init.JSON["payment_id"].(string)
	grant := pp.Grant(payment)
	if grant == "" {
		t.Fatalf("no grant for %s: %s", payment, init.Body)
	}
	rec := map[string]any{"contact_id": c.ClientContact, "matter_id": matter, "amount_cents": cents, "destination": destination, "method": "card", "status": status, "reference_number": reference}
	if destination == "trust" {
		rec["trust_account_id"] = trust
	}
	if r := c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments", rec, modules.TaskAuthorizationHeader, grant); r.Code != http.StatusCreated {
		t.Fatalf("module payment %s: %d %s", reference, r.Code, r.Body)
	}
	return payment, grant
}

// TestAutopayModuleReusedPaymentMustBeTheDeposit: the module reports a held charge paid
// with a transaction Togavsu already holds as another payment from the same module. That
// payment counts as the charge's trust deposit only when it is one: completed, to trust,
// on the charge's matter, for its client and amount, with its trust ledger entry posted
// and held by nothing else. A pending, failed, reversed or operating payment, one on
// another matter and one for another amount each leave the charge unpaid and flagged
// transaction_conflict, post and apply nothing, save no autopay deposit and email staff
// why. So does a pending one reported with an amount other than the schedule's, which
// would otherwise be set aside as occurrence_mismatch with its money as a deposit. A pending one the module completes later posts its own trust deposit once and
// nothing more. A payment that is the deposit is reused: the charge is marked paid with it
// and nothing is posted a second time.
func TestAutopayModuleReusedPaymentMustBeTheDeposit(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	trust, _ := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open}).JSON["trust_account_id"].(string)
	if trust == "" {
		t.Fatal("no trust account")
	}
	other := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Estate of Synthetic Reuse", "practice_area_id": c.PracticeArea,
		"billing_type": "hourly", "responsible_attorney_user_id": c.Attorney.ID}).JSON["id"].(string)
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": other, "contact_id": c.ClientContact, "role": "client", "primary": true})
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-reuse")
	ledger := func(tx string) int {
		return c.Count(`SELECT count(*) FROM core.trust_ledger WHERE entry_type = 'deposit' AND description = 'Payment ' || $1`, tx)
	}
	balance := func(inv string) float64 {
		return c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv, nil).JSON["balance_due_cents"].(float64)
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	cases := []struct {
		name, matter, destination, status, why string
		// extra is added to the charge's amount for the payment's amount, and pushed for the
		// amount the module reports (an amount other than the schedule's is set aside as
		// occurrence_mismatch, which records its money as a deposit when it may).
		extra, pushed int64
		reverse       bool
		// posted is how many trust deposits the existing payment posted itself.
		posted int
	}{
		{name: "pending", matter: c.Open, destination: "trust", status: "pending", why: "is still pending with the processor"},
		{name: "failed", matter: c.Open, destination: "trust", status: "failed", why: "failed"},
		{name: "reversed", matter: c.Open, destination: "trust", status: "completed", reverse: true, why: "was reversed", posted: 1},
		{name: "operating", matter: c.Open, destination: "operating", status: "completed", why: "went to the operating account"},
		{name: "other_matter", matter: other, destination: "trust", status: "completed", why: "is recorded on another matter", posted: 1},
		{name: "other_amount", matter: c.Open, destination: "trust", status: "completed", extra: 100, why: "not the", posted: 1},
		{name: "mismatch_pending", matter: c.Open, destination: "trust", status: "pending", extra: 100, pushed: 100, why: "is still pending with the processor"},
	}
	pending := struct{ payment, grant, invoice, scheduled string }{}
	for _, k := range cases {
		t.Run(k.name, func(t *testing.T) {
			inv, _ := sendModuleInvoice(t, c, 3)
			held := pp.ScheduledInvoices()
			si := held[len(held)-1]
			if si.InvoiceID != inv {
				t.Fatalf("%s: schedule: %+v", k.name, held)
			}
			before := balance(inv)
			tx := "synthetic-reuse-" + k.name
			payment, grant := modulePayment(t, c, pp, k.matter, trust, k.destination, k.status, tx, si.AmountCents+k.extra)
			if k.reverse {
				c.Admin.Must(http.StatusOK, "POST", "/api/v1/payments/"+payment+"/reverse", map[string]any{"reason": "Synthetic chargeback"})
			}
			if k.name == "pending" {
				pending.payment, pending.grant, pending.invoice, pending.scheduled = payment, grant, inv, si.ID
			}
			autopayPush(t, pp, http.StatusNoContent, true, autopay, inv, si.ID, si.ScheduledFor, tx, si.AmountCents+k.pushed)
			ch := chargeOf(t, c, autopay, si.ID)
			if ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" || ch["payment_id"] != nil || ch["lawpay_transaction_id"] != nil && ch["lawpay_transaction_id"] != "" {
				t.Fatalf("%s: a reused payment that isn't the deposit marked the charge: %v", k.name, ch)
			}
			if got := balance(inv); got != before {
				t.Fatalf("%s: the invoice balance moved from %v to %v", k.name, before, got)
			}
			if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_deposits WHERE transaction_id = $1`, tx); n != 0 {
				t.Fatalf("%s: an autopay deposit was saved for the payment: %d", k.name, n)
			}
			if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1`, tx); n != 1 {
				t.Fatalf("%s: payments with the transaction: %d", k.name, n)
			}
			if n := ledger(tx); n != k.posted {
				t.Fatalf("%s: trust deposits for the transaction: %d, want %d", k.name, n, k.posted)
			}
			got := attentionMails(c, c.Attorney.Email, mails)
			mails = len(c.Mail.To(c.Attorney.Email))
			if len(got) != 1 || !strings.Contains(got[0], k.why) || !strings.Contains(got[0], "isn't this charge's trust deposit") || strings.Contains(got[0], "Estate of Synthetic Reuse") {
				t.Fatalf("%s: staff email: %q", k.name, got)
			}
			if !strings.Contains(ch["attention"].(string), "isn't this charge's completed trust deposit") {
				t.Fatalf("%s: attention text: %v", k.name, ch["attention"])
			}
		})
	}

	// The module completes the pending payment later: it posts its own trust deposit once,
	// autopay records nothing more, and the charge stays flagged and unpaid.
	if pending.payment == "" {
		t.Fatal("the pending case didn't run")
	}
	before := balance(pending.invoice)
	if r := c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments/"+pending.payment+"/status", map[string]any{"status": "completed"}, modules.TaskAuthorizationHeader, pending.grant); r.Code != http.StatusOK {
		t.Fatalf("complete the pending payment: %d %s", r.Code, r.Body)
	}
	if n := ledger("synthetic-reuse-pending"); n != 1 {
		t.Fatalf("trust deposits after the pending payment completed: %d", n)
	}
	if ch := chargeOf(t, c, autopay, pending.scheduled); ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" || ch["payment_id"] != nil {
		t.Fatalf("charge after the pending payment completed: %v", ch)
	}
	if got := balance(pending.invoice); got != before || c.Count(`SELECT count(*) FROM core.invoice_autopay_deposits WHERE transaction_id = 'synthetic-reuse-pending'`) != 0 {
		t.Fatalf("the completed payment was applied by autopay: balance %v", got)
	}

	// A payment that is the charge's trust deposit is reused once.
	inv, _ := sendModuleInvoice(t, c, 3)
	held := pp.ScheduledInvoices()
	si := held[len(held)-1]
	payment, _ := modulePayment(t, c, pp, c.Open, trust, "trust", "completed", "synthetic-reuse-match", si.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv, si.ID, si.ScheduledFor, "synthetic-reuse-match", si.AmountCents)
	if ch := chargeOf(t, c, autopay, si.ID); ch["status"] != "paid" || ch["payment_id"] != payment || ch["attention_code"] != nil && ch["attention_code"] != "" {
		t.Fatalf("the matching deposit wasn't reused: %v", ch)
	}
	if ledger("synthetic-reuse-match") != 1 || c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-reuse-match'`) != 1 ||
		c.Count(`SELECT count(*) FROM core.invoice_autopay_deposits WHERE transaction_id = 'synthetic-reuse-match' AND payment_id = $1`, payment) != 1 {
		t.Fatal("the matching deposit was recorded twice")
	}
	if got := balance(inv); got != 0 {
		t.Fatalf("the matching deposit wasn't applied: balance %v", got)
	}
}
