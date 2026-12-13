package core

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestAutopayApplicationNeverOverdrawsTrust: the LawPay autopay deposit of $750 for a $750
// invoice is recorded and its application is interrupted (apply_pending is still set, as
// a crash or an error leaves it). Before the next timed read finishes the application,
// staff use $600 of the client's $850 trust balance on the matter: a withdrawal on the
// trust page, or an application of trust to another invoice. The deposit itself was never
// refunded or reversed, so all of it counts as left; the application still applies only
// the $250 the client has in trust, trust stays at zero, the invoice owes $500, the charge
// is no longer waiting, and staff are told.
func TestAutopayApplicationNeverOverdrawsTrust(t *testing.T) {
	for _, tc := range []struct {
		name  string
		other bool
	}{{name: "withdrawn"}, {name: "applied_to_another_invoice", other: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAutopayRig(t)
			// The client holds $100 from the source deposit; the setting is off, so the
			// deposit is recorded and not applied.
			r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": false})
			inv, due := r.invoice(t, r.matter, 25, 300_00)
			charge, _, _, _ := r.charge(t, inv)
			r.reach(t, due)
			r.poll(t)
			if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid'`, charge) != 1 {
				t.Fatal("the charge's deposit wasn't recorded")
			}
			trust := func() int64 {
				t.Helper()
				var n int64
				if err := r.f.app.Pool.QueryRow(`SELECT COALESCE(SUM(amount_cents), 0) FROM core.trust_ledger WHERE matter_id=$1 AND client_id=$2 AND trust_account_id=$3`,
					r.matter, r.contact, r.f.account).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if got := trust(); got != 85000 {
				t.Fatalf("trust after the deposit: %d, want 85000", got)
			}
			// apply_pending set by hand is the application a crash interrupted.
			if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_charges SET apply_pending = true WHERE id=$1`, charge); err != nil {
				t.Fatal(err)
			}

			// Staff use $600 of the client's trust money first.
			if tc.other {
				other, _ := r.invoice(t, r.matter, 20, 300_00)
				r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+other+"/apply-trust", map[string]any{"client_id": r.contact, "trust_account_id": r.f.account, "amount_cents": 60000})
			} else {
				r.f.post(r.f.admin, r.matter, r.contact, "withdrawal", 60000)
			}
			if got := trust(); got != 25000 {
				t.Fatalf("trust after staff used it: %d, want 25000", got)
			}
			mails := len(r.f.smtp.to(attyEmail))

			r.poll(t)

			if got := trust(); got != 0 {
				t.Fatalf("the application left the client's trust balance at %d, want 0 (never below zero)", got)
			}
			var balance int64
			if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&balance); err != nil {
				t.Fatal(err)
			}
			var moved int64
			if err := r.f.app.Pool.QueryRow(`SELECT COALESCE(-SUM(amount_cents), 0) FROM core.trust_ledger WHERE matter_id=$1 AND entry_type='transfer_to_operating' AND description LIKE '%autopay%'`, r.matter).Scan(&moved); err != nil {
				t.Fatal(err)
			}
			if moved != 25000 || balance != 50000 {
				t.Fatalf("the application moved %d from trust (want 25000); invoice balance %d (want 50000)", moved, balance)
			}
			if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND NOT apply_pending`, charge) != 1 {
				t.Fatal("the charge is still waiting to be applied")
			}
			sys := string(domain.SystemUserID)
			if n := r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='applied_payment_id' AND actor_id=$2 AND reason LIKE '%applied $250.00 of its trust deposit%'`, charge, sys); n != 1 {
				t.Fatalf("audit rows for the short application: %d", n)
			}
			if n := r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_code'='PAY-AUTOPAY-LOW'`); n != 1 {
				t.Fatalf("PAY-AUTOPAY-LOW entries: %d", n)
			}
			if n := r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_code'='PAY-AUTOPAY-APPLY'`); n != 0 {
				t.Fatalf("%d application failures logged for staff", n)
			}
			got := unfold(r.f.smtp.to(attyEmail))[mails:]
			if !mailWith(got, "didn't take trust below zero") {
				t.Fatalf("staff weren't told about the short application: %d %q", len(got), got)
			}

			// Another read changes nothing more.
			r.poll(t)
			if trust() != 0 || r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_code'='PAY-AUTOPAY-LOW'`) != 1 {
				t.Fatal("a second read applied more or told staff again")
			}
		})
	}
}
