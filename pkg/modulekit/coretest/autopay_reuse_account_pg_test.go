package coretest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestAutopayModuleReusedPaymentInAnotherTrustAccount: the module reports a held charge
// paid with a transaction Togavsu already holds as a completed trust deposit on the
// charge's matter, for its client and amount, but in another trust account than the one
// the autopay's source payment went to. That payment isn't the charge's deposit: the
// charge stays scheduled and is flagged transaction_conflict, it isn't marked paid,
// nothing is posted, saved or applied (an application would draw from the other account),
// and staff are emailed why.
func TestAutopayModuleReusedPaymentInAnotherTrustAccount(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-account")
	second, _ := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/trust-accounts", map[string]any{"bank": "Synthetic Bank", "name": "Second IOLTA", "iolta": true, "last_four": "5353"}).JSON["id"].(string)
	if second == "" {
		t.Fatal("no second trust account")
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))
	inv, before := sendModuleInvoice(t, c, 3)
	held := pp.ScheduledInvoices()
	si := held[len(held)-1]
	if si.InvoiceID != inv {
		t.Fatalf("schedule: %+v", held)
	}
	const tx = "synthetic-reuse-account"
	payment, _ := modulePayment(t, c, pp, c.Open, second, "trust", "completed", tx, si.AmountCents)
	if n := c.Count(`SELECT count(*) FROM core.payments p JOIN core.trust_ledger l ON l.id = p.trust_entry_id WHERE p.id = $1 AND l.trust_account_id = $2 AND p.status = 'completed'`, payment, second); n != 1 {
		t.Fatalf("the payment isn't a completed deposit in the second trust account: %d", n)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv, si.ID, si.ScheduledFor, tx, si.AmountCents)
	ch := chargeOf(t, c, autopay, si.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" || ch["payment_id"] != nil || ch["lawpay_transaction_id"] != nil && ch["lawpay_transaction_id"] != "" {
		t.Fatalf("a payment in another trust account was reused as the charge's deposit: %v", ch)
	}
	if got := int64(c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv, nil).JSON["balance_due_cents"].(float64)); got != before {
		t.Fatalf("the invoice balance moved from %d to %d", before, got)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_deposits WHERE transaction_id = $1`, tx); n != 0 {
		t.Fatalf("an autopay deposit was saved for the payment: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1`, tx); n != 1 {
		t.Fatalf("payments with the transaction: %d", n)
	}
	got := attentionMails(c, c.Attorney.Email, mails)
	if len(got) != 1 || !strings.Contains(got[0], "another trust account") || !strings.Contains(got[0], "isn't this charge's trust deposit") {
		t.Fatalf("staff email: %q", got)
	}
}

// TestAutopayModuleSetAsideDepositStaysSetAside: the module reports a held charge paid in
// a way that doesn't match its schedule, so its money is one set-aside trust deposit on
// the matter and the charge is flagged occurrence_mismatch. A later report of the same
// charge with the same transaction, now matching the schedule, must not turn that deposit
// into the charge's payment: the charge stays scheduled, unpaid and flagged
// transaction_conflict, nothing more is posted, and nothing is applied to the invoice. This
// holds for a deposit of another amount (the later report's amount differs from it) and for
// one of the scheduled amount reported on another date. The check then marks the charge
// paid from its set-aside money and still applies nothing.
func TestAutopayModuleSetAsideDepositStaysSetAside(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-aside-stays")
	cases := []struct {
		name  string
		extra int64
		days  int
	}{
		{name: "amount", extra: 2500},
		{name: "date", days: 2},
	}
	for _, k := range cases {
		t.Run(k.name, func(t *testing.T) {
			inv, before := sendModuleInvoice(t, c, 4)
			held := pp.ScheduledInvoices()
			si := held[len(held)-1]
			if si.InvoiceID != inv || si.AmountCents != before {
				t.Fatalf("%s: schedule: %+v", k.name, held)
			}
			day, err := time.Parse(time.DateOnly, si.ScheduledFor)
			if err != nil {
				t.Fatal(err)
			}
			tx := "synthetic-aside-stays-" + k.name
			autopayPush(t, pp, http.StatusNoContent, true, autopay, inv, si.ID, day.AddDate(0, 0, k.days).Format(time.DateOnly), tx, si.AmountCents+k.extra)
			ch := chargeOf(t, c, autopay, si.ID)
			if ch["status"] != "scheduled" || ch["attention_code"] != "occurrence_mismatch" || ch["payment_id"] != nil {
				t.Fatalf("%s: charge after the mismatched report: %v", k.name, ch)
			}
			deposits := func() int {
				return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND destination = 'trust' AND status = 'completed'`, tx)
			}
			if n := deposits(); n != 1 {
				t.Fatalf("%s: set-aside deposits: %d", k.name, n)
			}

			// The same charge reported again with the same transaction, matching its schedule.
			autopayPush(t, pp, http.StatusNoContent, true, autopay, inv, si.ID, si.ScheduledFor, tx, si.AmountCents)
			ch = chargeOf(t, c, autopay, si.ID)
			if ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" || ch["payment_id"] != nil || ch["lawpay_transaction_id"] != nil && ch["lawpay_transaction_id"] != "" {
				t.Fatalf("%s: a later report took the set-aside deposit as the charge's payment: %v", k.name, ch)
			}
			balance := func() int64 {
				return int64(c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv, nil).JSON["balance_due_cents"].(float64))
			}
			if got := balance(); got != before {
				t.Fatalf("%s: the set-aside deposit was applied: balance %d, want %d", k.name, got, before)
			}
			if n := deposits(); n != 1 {
				t.Fatalf("%s: deposits after the later report: %d", k.name, n)
			}
			if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id = $1 AND apply_pending`, ch["id"]); n != 0 {
				t.Fatalf("%s: the charge waits to apply the set-aside deposit", k.name)
			}

			c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+ch["id"].(string)+"/checked", nil)
			if after := chargeOf(t, c, autopay, si.ID); after["status"] != "paid" {
				t.Fatalf("%s: charge after the check: %v", k.name, after)
			}
			if got := balance(); got != before {
				t.Fatalf("%s: the check applied the set-aside deposit: balance %d, want %d", k.name, got, before)
			}
		})
	}
}
