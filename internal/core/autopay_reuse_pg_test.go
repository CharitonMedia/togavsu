package core

import (
	"context"
	"net/http"
	"testing"
)

// TestAutopayLawPayReusedPaymentMustBeTheDeposit: LawPay reports a scheduled charge paid
// with a transaction Togavsu already holds as a LawPay payment that is still pending. That
// payment isn't the charge's trust deposit, so the read doesn't mark the charge paid, posts
// and applies nothing and saves no autopay deposit; it flags the charge
// transaction_conflict and emails staff once. The next read changes nothing and sends no
// second email. Staff marking it checked marks it paid, since LawPay collected it, and
// the reads then record nothing for it.
func TestAutopayLawPayReusedPaymentMustBeTheDeposit(t *testing.T) {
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
	// The same LawPay transaction, already recorded as a pending payment on the matter for
	// the charge's amount: a copy of the source deposit, pending, with no trust entry.
	var source string
	if err := r.f.app.Pool.QueryRow(`SELECT source_payment_id FROM core.invoice_autopay WHERE id=$1`, r.autopayID).Scan(&source); err != nil || source == "" {
		t.Fatalf("source payment: %q %v", source, err)
	}
	pending := "synthetic-pending-" + charge
	if _, err := r.f.app.Pool.Exec(`INSERT INTO core.billing_records (kind, id, body, matter_id, user_id, on_date, invoice_id, indexed, head, status, due_on)
SELECT kind, $2, (body::jsonb || jsonb_build_object('ID', $2::text, 'Status', 'pending', 'ReferenceNumber', $3::text, 'TrustEntryID', '', 'AmountCents', 75000))::text,
 matter_id, user_id, on_date, invoice_id, indexed, head, 'pending', due_on FROM core.billing_records WHERE kind='payment' AND id=$1`, source, pending, tx); err != nil {
		t.Fatal(err)
	}
	payments := func() int {
		return r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'ReferenceNumber' = $1`, tx)
	}
	mails := len(r.f.smtp.to(attyEmail))
	balance := func() int64 {
		var b int64
		if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}

	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='scheduled' AND attention='transaction_conflict' AND payment_id='' AND lawpay_transaction_id=''`, charge) != 1 {
		var status, attention, payment string
		_ = r.f.app.Pool.QueryRow(`SELECT status, attention, payment_id FROM core.invoice_autopay_charges WHERE id=$1`, charge).Scan(&status, &attention, &payment)
		t.Fatalf("a pending payment with the transaction marked the charge: status %q, attention %q, payment %q", status, attention, payment)
	}
	if payments() != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_deposits WHERE transaction_id=$1`, tx) != 0 || balance() != 75000 {
		t.Fatalf("money was recorded for the pending payment: %d payments, balance %d", payments(), balance())
	}
	got := unfold(r.f.smtp.to(attyEmail))[mails:]
	if len(got) != 1 || !mailWith(got, "is still pending with the processor") || !mailWith(got, "isn't this charge's trust deposit") {
		t.Fatalf("staff email for the flagged charge: %d %q", len(got), got)
	}

	// A second read finds the same payment and changes nothing.
	r.poll(t)
	if len(r.f.smtp.to(attyEmail)) != mails+1 || payments() != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='scheduled' AND attention='transaction_conflict'`, charge) != 1 {
		t.Fatal("the second read changed the flagged charge or emailed again")
	}

	// Staff check it: LawPay collected it, so it is marked paid and read no more.
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+r.autopayID+"/charges/"+charge+"/checked", nil)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND attention='' AND payment_id=''`, charge) != 1 {
		t.Fatal("the checked charge isn't marked paid")
	}
	r.poll(t)
	if payments() != 1 || balance() != 75000 || len(r.f.smtp.to(attyEmail)) != mails+1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND attention=''`, charge) != 1 {
		t.Fatal("a read after the check recorded or flagged the charge again")
	}
}

// TestAutopayLawPayReusedPaymentInAnotherTrustAccount: LawPay reports a scheduled charge
// paid with a transaction Togavsu already holds as a completed LawPay trust deposit on the
// matter, for the charge's client and amount, but in another trust account than the one
// the autopay's source payment went to. It isn't the charge's deposit: the read doesn't
// mark the charge paid, posts and applies nothing (an application would draw from the
// other account) and saves no autopay deposit; it flags the charge transaction_conflict
// and emails staff why.
func TestAutopayLawPayReusedPaymentInAnotherTrustAccount(t *testing.T) {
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
	other := str(t, r.f.admin.must(http.StatusCreated, "POST", "/api/v1/trust-accounts", map[string]any{"bank": "Synthetic Bank", "name": "Second IOLTA", "iolta": true, "last_four": "5353"}).json, "id")
	// The same LawPay transaction, already recorded as a completed trust deposit on the
	// matter for the charge's amount, in the second trust account: a copy of the source
	// deposit with the account changed.
	var source string
	if err := r.f.app.Pool.QueryRow(`SELECT source_payment_id FROM core.invoice_autopay WHERE id=$1`, r.autopayID).Scan(&source); err != nil || source == "" {
		t.Fatalf("source payment: %q %v", source, err)
	}
	copied := "synthetic-other-account-" + charge
	if _, err := r.f.app.Pool.Exec(`INSERT INTO core.billing_records (kind, id, body, matter_id, user_id, on_date, invoice_id, indexed, head, status, due_on)
SELECT kind, $2, (body::jsonb || jsonb_build_object('ID', $2::text, 'Status', 'completed', 'ReferenceNumber', $3::text, 'trust_account_id', $4::text, 'AmountCents', 75000))::text,
 matter_id, user_id, on_date, invoice_id, indexed, head, 'completed', due_on FROM core.billing_records WHERE kind='payment' AND id=$1`, source, copied, tx, other); err != nil {
		t.Fatal(err)
	}
	mails := len(r.f.smtp.to(attyEmail))
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='scheduled' AND attention='transaction_conflict' AND payment_id='' AND lawpay_transaction_id=''`, charge) != 1 {
		var status, attention, payment string
		_ = r.f.app.Pool.QueryRow(`SELECT status, attention, payment_id FROM core.invoice_autopay_charges WHERE id=$1`, charge).Scan(&status, &attention, &payment)
		t.Fatalf("a deposit in another trust account marked the charge: status %q, attention %q, payment %q", status, attention, payment)
	}
	var balance int64
	if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	if balance != 75000 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_deposits WHERE transaction_id=$1`, tx) != 0 ||
		r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'ReferenceNumber' = $1`, tx) != 1 {
		t.Fatalf("money was recorded or applied for the deposit in another trust account: balance %d", balance)
	}
	got := unfold(r.f.smtp.to(attyEmail))[mails:]
	if len(got) != 1 || !mailWith(got, "another trust account") || !mailWith(got, "isn't this charge's trust deposit") {
		t.Fatalf("staff email for the flagged charge: %d %q", len(got), got)
	}
}
