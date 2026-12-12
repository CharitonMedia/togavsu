package coretest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// An autopay pays a matter's invoices only while the person who turned it on is still a
// client party on the matter. Once staff move that contact to another role (here witness),
// a newly sent invoice is never scheduled on the autopay, with LawPay or a payment module.
// A charge the processor already collected for them is still recorded once as a trust
// deposit on the matter in their name, set aside: applied to no invoice, and staff told.

// payerAsideDeposit checks the processor's transaction is in trust: one completed trust
// payment with that reference, on no invoice, posted as a deposit in the payer's name on
// the matter.
func payerAsideDeposit(t *testing.T, c *coretest.Core, tx string) {
	t.Helper()
	if n := c.Count(`SELECT count(*) FROM core.payments p JOIN core.trust_ledger l ON l.id = p.trust_entry_id
		WHERE p.reference_number = $1 AND p.status = 'completed' AND p.destination = 'trust' AND p.invoice_id IS NULL
		AND l.entry_type = 'deposit' AND l.client_id = $2 AND l.matter_id = $3`, tx, c.ClientContact, c.Open); n != 1 {
		t.Fatalf("set-aside trust deposits for %s: %d", tx, n)
	}
}

// payerAsideMail checks staff got the set-aside email.
func payerAsideMail(t *testing.T, c *coretest.Core, skip int) {
	t.Helper()
	c.DeliverMail()
	for _, m := range c.Mail.To(c.Attorney.Email)[skip:] {
		if strings.Contains(m.Data, "Check an autopay payment from someone no longer a client") {
			return
		}
	}
	t.Fatal("no staff email for money set aside for a payer no longer a client")
}

// TestAutopayModulePayerOffMatterSchedulesNothing: with a payment module, a payer moved
// from client to witness gets no new invoice scheduled on their autopay.
func TestAutopayModulePayerOffMatterSchedulesNothing(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-payer-off-1")
	takeClientOffMatter(t, c)
	invoice, _ := sendModuleInvoice(t, c, 10)
	if held := pp.ScheduledInvoices(); len(held) != 0 {
		t.Fatalf("an invoice was scheduled on the autopay of a payer no longer a client: %+v", held)
	}
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != 0 {
		t.Fatalf("schedule_invoice calls: %d", n)
	}
	if ch := autopayCharge(t, c, autopay, invoice); ch != nil {
		t.Fatalf("charge for the invoice: %v", ch)
	}
	c.PollAutopay()
	if held := pp.ScheduledInvoices(); len(held) != 0 {
		t.Fatalf("scheduled after a poll: %+v", held)
	}
}

// TestAutopayModulePayerOffMatterCollectedIsSetAside: a module charge scheduled while the
// payer was a client and collected after they were moved to witness is recorded once in
// trust in their name, applied to no invoice, with the charge paid and staff told.
func TestAutopayModulePayerOffMatterCollectedIsSetAside(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := moduleAutopay(t, c, pp, "synthetic-payer-off-2")
	invoice, balance := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != invoice {
		t.Fatalf("scheduled: %+v", held)
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	takeClientOffMatter(t, c)
	r, ev := pp.RunScheduledInvoice(held[0].ID, true, "")
	if r.Code != http.StatusNoContent {
		t.Fatalf("paid event for a payer no longer a client: %d %s", r.Code, r.Body)
	}
	if again := c.PushContractEvent("synthetic-plans", ev); again.Code != http.StatusNoContent {
		t.Fatalf("repeat event: %d %s", again.Code, again.Body)
	}
	tx := held[0].ID + "-tx"
	payerAsideDeposit(t, c, tx)
	if ch := autopayCharge(t, c, autopay, invoice); ch == nil || ch["status"] != "paid" || ch["lawpay_transaction_id"] != tx {
		t.Fatalf("charge after the paid event: %v", ch)
	}
	inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil)
	if int64(inv.JSON["balance_due_cents"].(float64)) != balance {
		t.Fatalf("the set-aside deposit was applied to the invoice: %s", inv.Body)
	}
	payerAsideMail(t, c, mails)
}

// lawPayAutopay has the client pay a trust deposit on the core pay page with the autopay
// box ticked. It returns the autopay id.
func lawPayAutopay(t *testing.T, c *coretest.Core) string {
	t.Helper()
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
	return autopay
}

// TestAutopayLawPayPayerOffMatterSchedulesNothing: with LawPay, a payer moved to witness
// gets no new invoice scheduled on their autopay.
func TestAutopayLawPayPayerOffMatterSchedulesNothing(t *testing.T) {
	c := coretest.New(t)
	lawPayAutopay(t, c)
	takeClientOffMatter(t, c)
	invoice, _ := sendModuleInvoice(t, c, 10)
	if sched := c.LawPay.Scheduled(); len(sched) != 0 {
		t.Fatalf("invoice %s was scheduled on the autopay of a payer no longer a client: %+v", invoice, sched)
	}
	c.PollAutopay()
	if sched := c.LawPay.Scheduled(); len(sched) != 0 {
		t.Fatalf("scheduled after a poll: %+v", sched)
	}
}

// TestAutopayLawPayPayerOffMatterCollectedIsSetAside: a LawPay charge scheduled while the
// payer was a client and collected after they were moved to witness is set aside in trust,
// and the next invoice is not scheduled.
func TestAutopayLawPayPayerOffMatterCollectedIsSetAside(t *testing.T) {
	c := coretest.New(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := lawPayAutopay(t, c)
	first, balance := sendModuleInvoice(t, c, 10)
	sched := c.LawPay.Scheduled()
	if len(sched) != 1 || sched[0].Status != "ACTIVE" {
		t.Fatalf("first invoice scheduled: %+v", sched)
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	takeClientOffMatter(t, c)
	if !c.LawPay.RunScheduled(sched[0].ID, true) {
		t.Fatal("charge not run")
	}
	c.PollAutopay()
	got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil)
	charges, _ := got.JSON["charges"].([]any)
	if len(charges) != 1 || charges[0].(map[string]any)["status"] != "paid" {
		t.Fatalf("charge after poll: %s", got.Body)
	}
	tx, _ := charges[0].(map[string]any)["lawpay_transaction_id"].(string)
	payerAsideDeposit(t, c, tx)
	inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+first, nil)
	if int64(inv.JSON["balance_due_cents"].(float64)) != balance {
		t.Fatalf("the set-aside deposit was applied to the invoice: %s", inv.Body)
	}
	payerAsideMail(t, c, mails)

	second, _ := sendModuleInvoice(t, c, 5)
	if sched = c.LawPay.Scheduled(); len(sched) != 1 {
		t.Fatalf("invoice %s was scheduled on the autopay of a payer no longer a client: %+v", second, sched)
	}
}

// payerFailureMails checks the failure of invoice's scheduled charge, run after the payer
// was moved to witness: the payer got no email naming the invoice, its amount, its date or
// a portal link after the first payerSkip, and the responsible attorney got the failure
// email after the first staffSkip, saying the payer got none.
func payerFailureMails(t *testing.T, c *coretest.Core, invoice, scheduledFor string, payerSkip, staffSkip int) {
	t.Helper()
	c.DeliverMail()
	inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil)
	number, _ := inv.JSON["number"].(string)
	if number == "" {
		t.Fatalf("invoice number: %s", inv.Body)
	}
	unfold := strings.NewReplacer("=\r\n", "", "=\n", "", "\r\n", " ", "\n", " ")
	for _, m := range c.Mail.To(c.Client.Email)[payerSkip:] {
		body := unfold.Replace(m.Data)
		for _, leak := range []string{number, scheduledFor, "autopay", "Autopay", "portal", "$"} {
			if strings.Contains(body, leak) {
				t.Fatalf("a payer no longer a client got an email with %q: %s", leak, body)
			}
		}
	}
	for _, m := range c.Mail.To(c.Attorney.Email)[staffSkip:] {
		body := unfold.Replace(m.Data)
		if strings.Contains(body, "Autopay for invoice "+number+" didn") {
			if !strings.Contains(body, "no longer a client on this matter, so Togavsu sent them no email") {
				t.Fatalf("staff failure email doesn't say the payer got none: %s", body)
			}
			return
		}
	}
	t.Fatal("no staff failure email")
}

// TestAutopayLawPayPayerOffMatterFailureEmailsStaffOnly: a LawPay charge scheduled while the
// payer was a client fails after they were moved to witness on the unwalled matter. They
// lost portal access, so they get no email with the invoice's number, amount, date or
// portal link; the responsible attorney is told.
func TestAutopayLawPayPayerOffMatterFailureEmailsStaffOnly(t *testing.T) {
	c := coretest.New(t)
	lawPayAutopay(t, c)
	invoice, _ := sendModuleInvoice(t, c, 10)
	sched := c.LawPay.Scheduled()
	if len(sched) != 1 || sched[0].Status != "ACTIVE" {
		t.Fatalf("invoice scheduled: %+v", sched)
	}
	takeClientOffMatter(t, c)
	c.DeliverMail()
	payer, staff := len(c.Mail.To(c.Client.Email)), len(c.Mail.To(c.Attorney.Email))
	if !c.LawPay.RunScheduled(sched[0].ID, false) {
		t.Fatal("charge not run")
	}
	c.PollAutopay()
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id = $1 AND status = 'failed'`, invoice) != 1 {
		t.Fatal("charge not recorded as failed")
	}
	payerFailureMails(t, c, invoice, sched[0].Start, payer, staff)
}

// TestAutopayModulePayerOffMatterFailureEmailsStaffOnly: the same with a payment module's
// scheduled charge failing after the payer was moved to witness.
func TestAutopayModulePayerOffMatterFailureEmailsStaffOnly(t *testing.T) {
	c, pp := planModuleFixture(t)
	moduleAutopay(t, c, pp, "synthetic-payer-off-fail")
	invoice, _ := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != invoice {
		t.Fatalf("scheduled: %+v", held)
	}
	takeClientOffMatter(t, c)
	c.DeliverMail()
	payer, staff := len(c.Mail.To(c.Client.Email)), len(c.Mail.To(c.Attorney.Email))
	if r, _ := pp.RunScheduledInvoice(held[0].ID, false, "Synthetic card declined"); r.Code != http.StatusNoContent {
		t.Fatalf("failed event: %d %s", r.Code, r.Body)
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id = $1 AND status = 'failed'`, invoice) != 1 {
		t.Fatal("charge not recorded as failed")
	}
	payerFailureMails(t, c, invoice, held[0].ScheduledFor, payer, staff)
}
