package coretest_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestAutopayModuleSetAsideDepositStaysWithItsCharge: the module runs a charge the core
// cancelled when its invoice changed, and its money is set aside as a trust deposit for
// that cancelled charge. A later event reports a scheduled charge on another invoice of the
// same matter paid with the same transaction. That deposit is the cancelled charge's
// set-aside money, so the scheduled charge must not take it: it isn't marked paid, nothing
// is posted or applied to its invoice, its event records no deposit, it is flagged
// transaction_conflict and staff are told why. The cancelled charge, marked paid once its
// money was set aside, keeps its deposit and its set_aside flag, and a check of the
// scheduled charge never marks it paid from that money.
func TestAutopayModuleSetAsideDepositStaysWithItsCharge(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-bound")
	invoice, balance := sendModuleInvoice(t, c, 10)
	ended := pp.ScheduledInvoices()[0]
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if held := pp.ScheduledInvoices(); len(held) != 2 || held[0].Status != "cancelled" {
		t.Fatalf("after the change: %+v", held)
	}
	const tx = "synthetic-bound-tx"
	deposits := func() int {
		return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND destination = 'trust' AND status = 'completed'`, tx)
	}
	balanceOf := func(inv string) int64 {
		return int64(c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv, nil).JSON["balance_due_cents"].(float64))
	}

	// The late payment on the cancelled charge is set aside on it, and the charge is marked
	// paid so it holds its invoice.
	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, ended.ID, ended.ScheduledFor, tx, ended.AmountCents)
	cancelled := chargeOf(t, c, autopay, ended.ID)
	if cancelled["status"] != "paid" || cancelled["attention_code"] != "set_aside" || cancelled["payment_id"] != nil {
		t.Fatalf("cancelled charge after its late payment: %v", cancelled)
	}
	if n := deposits(); n != 1 {
		t.Fatalf("set-aside deposits: %d", n)
	}

	// A scheduled charge on another invoice is reported paid with the same transaction.
	other, otherBalance := sendModuleInvoice(t, c, 4)
	list := pp.ScheduledInvoices()
	b := list[len(list)-1]
	if b.InvoiceID != other || b.Status != "scheduled" {
		t.Fatalf("schedule for the second invoice: %+v", list)
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))
	autopayPush(t, pp, http.StatusNoContent, true, autopay, other, b.ID, b.ScheduledFor, tx, b.AmountCents)
	got := chargeOf(t, c, autopay, b.ID)
	if got["status"] != "scheduled" || got["attention_code"] != "transaction_conflict" || got["payment_id"] != nil || got["lawpay_transaction_id"] != nil && got["lawpay_transaction_id"] != "" {
		t.Fatalf("a charge took another charge's set-aside deposit: %v", got)
	}
	if n := balanceOf(other); n != otherBalance {
		t.Fatalf("the set-aside money was applied to the other invoice: balance %d, want %d", n, otherBalance)
	}
	if n := balanceOf(invoice); n != balance-100 {
		t.Fatalf("the set-aside money was applied to its own invoice: balance %d, want %d", n, balance-100)
	}
	if n := deposits(); n != 1 {
		t.Fatalf("deposits after the second report: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_module_events WHERE deposit_transaction_id = $1 AND charge_id = $2`, tx, got["id"]); n != 0 {
		t.Fatalf("the second charge's event names the set-aside deposit: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_module_events WHERE deposit_transaction_id = $1 AND charge_id = $2 AND set_aside`, tx, cancelled["id"]); n != 1 {
		t.Fatalf("the cancelled charge's event lost its deposit: %d", n)
	}
	if again := chargeOf(t, c, autopay, ended.ID); again["status"] != "paid" || again["attention_code"] != "set_aside" {
		t.Fatalf("cancelled charge after the second report: %v", again)
	}
	told := attentionMails(c, c.Attorney.Email, mails)
	if len(told) != 1 || !strings.Contains(told[0], "set aside for another autopay charge") || !strings.Contains(told[0], "isn't this charge's trust deposit") {
		t.Fatalf("staff email for the reused set-aside deposit: %q", told)
	}

	// The check cancels the old schedule; the charge is never marked paid from the other
	// charge's money and nothing is applied.
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+got["id"].(string)+"/checked", nil)
	if after := chargeOf(t, c, autopay, b.ID); after["status"] == "paid" || after["payment_id"] != nil {
		t.Fatalf("the checked charge was paid from another charge's set-aside deposit: %v", after)
	}
	if n := balanceOf(other); n != otherBalance {
		t.Fatalf("the check applied the set-aside money: balance %d, want %d", n, otherBalance)
	}
}
