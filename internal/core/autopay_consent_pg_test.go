package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// TestAutopayConsentCommitsWithTheDeposit: the client pays a trust deposit with the
// autopay box ticked, and core stops right after the deposit's transaction commits. That
// commit holds the autopay with the limit and the words the client agreed to, so the
// client's consent isn't lost: autopay is on. A replay of the same Idempotency-Key charges
// nothing and saves no second autopay, the minute tick has nothing to finish, and the next
// invoice is scheduled at LawPay from the deposit's charge.
func TestAutopayConsentCommitsWithTheDeposit(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	c := pmsClient(t, f, contact, apClientEmail)
	r := &autopayRig{f: f, g: g, matter: matter, contact: contact, client: c}
	init := c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter})
	text := str(t, init.json, "autopay", "authorization_text")
	body := map[string]any{"token_id": fake.CardToken, "session_token": str(t, init.json, "session_token"), "amount_cents": 10000,
		"autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": text}

	billing.StopAfterPaymentForTest(true)
	t.Cleanup(func() { billing.StopAfterPaymentForTest(false) })
	c.do("POST", "/api/v1/portal/pay", body, "Idempotency-Key", "synthetic-autopay-consent")
	billing.StopAfterPaymentForTest(false)

	// What the deposit's commit holds, read from the database alone.
	var payment, charge string
	if err := f.app.Pool.QueryRow(`SELECT id, body::jsonb->>'ReferenceNumber' FROM core.billing_records WHERE kind='payment' AND matter_id=$1`, matter).
		Scan(&payment, &charge); err != nil || charge == "" {
		t.Fatalf("the deposit wasn't recorded: %q %v", charge, err)
	}
	consent := `SELECT count(*) FROM core.invoice_autopay WHERE source_payment_id=$1 AND source_charge_id=$2 AND matter_id=$3 AND contact_id=$4
 AND status='active' AND processor='lawpay' AND cap_cents=$5 AND authorization_text=$6 AND client_user_id <> '' AND authorized_ip <> ''`
	if f.count(consent, payment, charge, matter, contact, apCapCents, text) != 1 {
		t.Fatalf("the deposit committed without the client's autopay consent: %d autopays on the matter", f.count(`SELECT count(*) FROM core.invoice_autopay WHERE matter_id=$1`, matter))
	}
	if f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay' AND field='create' AND reason LIKE '%' || $1`, charge) != 1 {
		t.Fatal("the autopay committed without its audit row")
	}

	// The browser asks again with the same key; nothing is charged or saved twice.
	charges := g.ChargeCalls
	c.do("POST", "/api/v1/portal/pay", body, "Idempotency-Key", "synthetic-autopay-consent")
	if err := f.app.Billing.PollAutopayIfDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.ChargeCalls != charges || f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND matter_id=$1`, matter) != 1 {
		t.Fatal("the replay charged or recorded the deposit again")
	}
	if f.count(`SELECT count(*) FROM core.invoice_autopay WHERE matter_id=$1`, matter) != 1 || f.count(consent, payment, charge, matter, contact, apCapCents, text) != 1 {
		t.Fatal("the replay or the tick changed the autopay")
	}

	inv, due := r.invoice(t, matter, 25, 300_00)
	_, sid, status, amount := r.charge(t, inv)
	if rec, err := g.GetScheduled(context.Background(), sid); err != nil || status != "scheduled" || amount != 75000 || rec.Schedule.Start != due {
		t.Fatalf("the next invoice under the autopay: %s %d %+v %v", status, amount, rec, err)
	}
}

// TestAutopayNotSavedLeavesTheDeposit: when the autopay can't be saved, the deposit still
// commits: only the autopay's savepoint rolls back. The second try after the commit fails
// too, so the client is told the payment went through without autopay, and the firm's log
// says why.
func TestAutopayNotSavedLeavesTheDeposit(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	c := pmsClient(t, f, contact, apClientEmail)
	r := &autopayRig{f: f, g: g, matter: matter, contact: contact, client: c}
	r.refuseInserts(t, "invoice_autopay", "true")
	init := c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter})
	res := c.must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": str(t, init.json, "session_token"),
		"amount_cents": 10000, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, init.json, "autopay", "authorization_text")})
	if res.json["autopay_id"] != nil || !strings.Contains(res.body, "autopay couldn't be turned on") {
		t.Fatalf("pay without a saved autopay: %s", res.body)
	}
	payment := str(t, res.json, "payment_id")
	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND id=$1 AND body::jsonb->>'Status'='completed'`, payment) != 1 {
		t.Fatal("the deposit rolled back with the autopay")
	}
	if f.count(`SELECT count(*) FROM core.invoice_autopay WHERE matter_id=$1`, matter) != 0 ||
		f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay' AND reason LIKE '%' || $1`, str(t, res.json, "lawpay_transaction_id")) != 0 {
		t.Fatal("a refused autopay left a row or an audit row")
	}
	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body LIKE '%PAY-AUTOPAY-SAVE%'`) != 1 {
		t.Fatal("the firm's log doesn't say autopay wasn't saved")
	}
}
