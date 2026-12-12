package core

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// TestAutopayLawPayPaidWithoutAmountPostsNothing: LawPay reports a scheduled charge paid,
// but the occurrence's amount is missing (the adapter reads an absent or null amount as
// zero; see TestListOccurrencesReadsAbsentAmountAsZero), zero or below zero. Togavsu can't
// tell how much was collected, so the read posts no payment and no trust deposit, applies
// nothing and doesn't mark the charge paid; it flags the charge amount_unknown, logs
// PAY-AUTOPAY-POST and emails staff once. A second read with the amount still missing
// changes nothing and sends no second email. Once LawPay reports a positive amount, the
// next read records the charge paid for that amount once and clears the flag, and a later
// read records nothing more.
func TestAutopayLawPayPaidWithoutAmountPostsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		amount int64
	}{
		// The adapter reads an absent or null amount as zero, so the fake reports zero for it.
		{"absent", 0},
		{"zero", 0},
		{"below zero", -75000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAutopayRig(t)
			r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": true})
			inv, due := r.invoice(t, r.matter, 25, 300_00)
			charge, sid, _, _ := r.charge(t, inv)
			r.reach(t, due)
			occ, err := r.g.ListOccurrences(context.Background(), sid)
			if err != nil || len(occ) != 1 || occ[0].TransactionID == "" {
				t.Fatalf("occurrences: %+v %v", occ, err)
			}
			tx := occ[0].TransactionID
			if !r.g.ReportOccurrenceAmount(occ[0].ID, tc.amount) {
				t.Fatal("the fake has no such occurrence")
			}
			payments := func() int {
				return r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'ReferenceNumber' = $1`, tx)
			}
			deposits := func() int {
				return r.f.count(`SELECT count(*) FROM core.invoice_autopay_deposits WHERE transaction_id=$1`, tx)
			}
			logged := func() int {
				return r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'matter_id'=$1 AND body::jsonb->>'error_code'='PAY-AUTOPAY-POST'`, r.matter)
			}
			balance := func() int64 {
				var b int64
				if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&b); err != nil {
					t.Fatal(err)
				}
				return b
			}
			flagged := func() bool {
				return r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='scheduled' AND attention='amount_unknown' AND payment_id='' AND lawpay_transaction_id=''`, charge) == 1
			}
			mails := len(r.f.smtp.to(attyEmail))

			r.poll(t)
			if !flagged() {
				var status, attention, payment string
				_ = r.f.app.Pool.QueryRow(`SELECT status, attention, payment_id FROM core.invoice_autopay_charges WHERE id=$1`, charge).Scan(&status, &attention, &payment)
				t.Fatalf("a paid occurrence with no amount: status %q, attention %q, payment %q", status, attention, payment)
			}
			if payments() != 0 || deposits() != 0 || balance() != 75000 {
				t.Fatalf("money was posted without an amount: %d payments, %d deposits, balance %d", payments(), deposits(), balance())
			}
			if logged() != 1 {
				t.Fatalf("PAY-AUTOPAY-POST entries: %d", logged())
			}
			got := unfold(r.f.smtp.to(attyEmail))[mails:]
			if len(got) != 1 || !mailWith(got, "can't tell how much it collected") || !mailWith(got, tx) {
				t.Fatalf("staff email for the charge without an amount: %d %q", len(got), got)
			}
			view := r.f.atty.must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+r.autopayID, nil)
			if !strings.Contains(view.body, "amount_unknown") || !strings.Contains(view.body, "didn't say how much it collected") {
				t.Fatalf("the autopay view doesn't flag the charge: %s", view.body)
			}

			// A second read with the amount still missing changes nothing.
			r.poll(t)
			if !flagged() || payments() != 0 || deposits() != 0 || balance() != 75000 || logged() != 1 || len(r.f.smtp.to(attyEmail)) != mails+1 {
				t.Fatal("the second read changed the flagged charge, posted money or told staff again")
			}

			// LawPay reports the amount it collected: the next read records it once.
			if !r.g.ReportOccurrenceAmount(occ[0].ID, 75000) {
				t.Fatal("the fake has no such occurrence")
			}
			r.poll(t)
			if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND attention='' AND payment_id<>'' AND lawpay_transaction_id=$2`, charge, tx) != 1 {
				t.Fatal("the charge wasn't recorded paid once LawPay reported its amount")
			}
			if payments() != 1 || deposits() != 1 || balance() != 0 {
				t.Fatalf("after the amount: %d payments, %d deposits, balance %d", payments(), deposits(), balance())
			}
			r.poll(t)
			if payments() != 1 || deposits() != 1 || balance() != 0 {
				t.Fatal("a later read posted the charge again")
			}
		})
	}
}

// TestAutopayLawPayPaidWithoutAmountChecked: a charge LawPay reported paid without an
// amount, which LawPay never completes, is marked checked by staff. LawPay collected it,
// so the check marks it paid with nothing posted or applied, and the reads stop.
func TestAutopayLawPayPaidWithoutAmountChecked(t *testing.T) {
	r := newAutopayRig(t)
	r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": true})
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.reach(t, due)
	occ, err := r.g.ListOccurrences(context.Background(), sid)
	if err != nil || len(occ) != 1 || occ[0].TransactionID == "" {
		t.Fatalf("occurrences: %+v %v", occ, err)
	}
	tx := occ[0].TransactionID
	r.g.ReportOccurrenceAmount(occ[0].ID, 0)
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='scheduled' AND attention='amount_unknown'`, charge) != 1 {
		t.Fatal("the charge wasn't flagged")
	}
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+r.autopayID+"/charges/"+charge+"/checked", nil)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND attention='' AND payment_id=''`, charge) != 1 {
		t.Fatal("the checked charge isn't marked paid")
	}
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'ReferenceNumber' = $1`, tx) != 0 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv) != 1 {
		t.Fatal("a read after the check posted money or scheduled the invoice again")
	}
}
