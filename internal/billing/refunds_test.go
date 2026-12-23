package billing

import (
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPaymentRefunds covers CORE-24 create/list/status on the in-memory store: operating
// refunds lower invoice paid amount; over-remaining is refund_exceeds_payment; same-status
// replays; staff cannot create.
func TestPaymentRefunds(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("Refund Estate", billingHourly, 0, 250_00)
	f.logTime(f.attorney, m.ID, "2026-06-01", 20, nil) // 20*6min * $250 = $500
	inv := f.sent(m.ID)
	pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{
		ContactID: client, MatterID: m.ID, AmountCents: inv.TotalCents, Destination: DestOperating,
		Method: "check", ReferenceNumber: "r-1", InvoiceID: inv.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, mustErr(f.svc.CreatePaymentRefund(f.ctx, f.accountant, pay.ID, RefundInput{
		AmountCents: 50_00, Reason: "partial",
	})), domain.CodeForbidden)

	ref, err := f.svc.CreatePaymentRefund(f.ctx, f.attorney, pay.ID, RefundInput{
		AmountCents: 50_00, Reason: "client dispute", Status: RefundCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ref.Status != RefundCompleted || ref.AmountCents != 50_00 {
		t.Fatalf("refund: %+v", ref)
	}
	pay, err = f.svc.Payment(f.ctx, f.attorney, pay.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pay.RefundedCents != 50_00 || pay.RefundState != RefundPartial || pay.Status != PayCompleted {
		t.Fatalf("payment after refund: refunded=%d state=%s status=%s", pay.RefundedCents, pay.RefundState, pay.Status)
	}
	after, err := f.svc.Invoice(f.ctx, f.attorney, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.AmountPaidCents != inv.TotalCents-50_00 || after.Status != StatusSent {
		t.Fatalf("invoice after refund: paid=%d status=%s want paid=%d sent", after.AmountPaidCents, after.Status, inv.TotalCents-50_00)
	}

	wantCode(t, mustErr(f.svc.CreatePaymentRefund(f.ctx, f.attorney, pay.ID, RefundInput{
		AmountCents: inv.TotalCents, Reason: "too much",
	})), domain.CodeRefundExceeds)

	pending, err := f.svc.CreatePaymentRefund(f.ctx, f.attorney, pay.ID, RefundInput{
		AmountCents: 25_00, Reason: "hold", Status: RefundPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.svc.UpdatePaymentRefundStatus(f.ctx, f.attorney, pay.ID, pending.ID, RefundPending, "")
	if err != nil || again.Status != RefundPending {
		t.Fatalf("same-status replay: %+v %v", again, err)
	}
	done, err := f.svc.UpdatePaymentRefundStatus(f.ctx, f.attorney, pay.ID, pending.ID, RefundCompleted, "")
	if err != nil || done.Status != RefundCompleted {
		t.Fatalf("complete pending: %+v %v", done, err)
	}
	pay, _ = f.svc.Payment(f.ctx, f.attorney, pay.ID)
	if pay.RefundedCents != 75_00 || pay.RefundState != RefundPartial {
		t.Fatalf("after second refund: %+v", pay)
	}
	rows, err := f.svc.ListPaymentRefunds(f.ctx, f.attorney, pay.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("list: %d %v", len(rows), err)
	}
}

// TestTrustPaymentRefund posts a trust ledger refund row (CORE-24).
func TestTrustPaymentRefund(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("Trust Refund", billingHourly, 0, 0)
	pay := f.deposit(m.ID, client, 100_00)
	// The deposit was paid by check, so the refund check's number goes in ReferenceNumber
	// (TRC-01, PRD batch 3 section 7.3).
	ref, err := f.svc.CreatePaymentRefund(f.ctx, f.attorney, pay.ID, RefundInput{
		AmountCents: 40_00, Reason: "overpayment", Status: RefundCompleted, ReferenceNumber: "2001",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ref.TrustEntryID.IsZero() {
		t.Fatal("trust refund needs a ledger entry id")
	}
	pay, _ = f.svc.Payment(f.ctx, f.attorney, pay.ID)
	if pay.RefundedCents != 40_00 || pay.RefundState != RefundPartial {
		t.Fatalf("trust payment: %+v", pay)
	}
}

// TRC-01: a pending trust refund on a check payment gets the refund check's number when it
// is completed. Completing it with no number is refused and posts nothing; a number with
// any other status is refused; with a number the trust posting carries it.
func TestTRC01PendingTrustCheckRefundCompletes(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("Pending Check Refund", billingHourly, 0, 0)
	pay := f.deposit(m.ID, client, 100_00)
	pending, err := f.svc.CreatePaymentRefund(f.ctx, f.attorney, pay.ID, RefundInput{AmountCents: 30_00, Reason: "overpayment"})
	if err != nil || pending.Status != RefundPending {
		t.Fatalf("pending refund: %+v %v", pending, err)
	}
	posted := len(f.trust.entries(f.ctx))
	err = mustErr(f.svc.SetPaymentRefundStatus(f.ctx, f.attorney, pay.ID, pending.ID, RefundStatusInput{Status: RefundCompleted}, ""))
	wantCode(t, err, domain.CodeValidation)
	if !strings.Contains(err.Error(), "reference_number") {
		t.Fatalf("field: %v", err)
	}
	wantCode(t, mustErr(f.svc.SetPaymentRefundStatus(f.ctx, f.attorney, pay.ID, pending.ID,
		RefundStatusInput{Status: RefundFailed, ReferenceNumber: "2002"}, "")), domain.CodeValidation)
	if len(f.trust.entries(f.ctx)) != posted {
		t.Fatal("a refused completion posted to trust")
	}
	done, err := f.svc.SetPaymentRefundStatus(f.ctx, f.attorney, pay.ID, pending.ID, RefundStatusInput{Status: RefundCompleted, ReferenceNumber: "2002"}, "")
	if err != nil || done.Status != RefundCompleted || done.ReferenceNumber != "2002" || done.TrustEntryID.IsZero() {
		t.Fatalf("completed: %+v %v", done, err)
	}
	var check string
	for _, e := range f.trust.entries(f.ctx) {
		if e.ID == done.TrustEntryID {
			check = e.Check
		}
	}
	if check != "2002" {
		t.Fatalf("trust posting check number: %q", check)
	}
}

// Issue #371: reversing a partially or fully refunded invoice payment removes only the
// unrefunded amount, and completing a pending refund after reversal does not subtract
// from the invoice a second time.
func TestReversePaymentAfterRefundAndPendingRefundCompletion(t *testing.T) {
	t.Run("reverse_after_partial_and_full_refund", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			refund domain.Cents
		}{
			{name: "partial", refund: 200_00},
			{name: "full", refund: 500_00},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFx(t)
				m, client := f.matter("Reverse Refund "+tc.name, billingHourly, 0, 250_00)
				f.logTime(f.attorney, m.ID, "2026-06-01", 20, nil) // $500
				inv := f.sent(m.ID)
				pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{
					ContactID: client, MatterID: m.ID, AmountCents: inv.TotalCents, Destination: DestOperating,
					Method: "check", ReferenceNumber: "rev-" + tc.name, InvoiceID: inv.ID,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.svc.CreatePaymentRefund(f.ctx, f.attorney, pay.ID, RefundInput{
					AmountCents: tc.refund, Reason: "refund", Status: RefundCompleted,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.svc.ReversePayment(f.ctx, f.attorney, pay.ID, "reversed after refund"); err != nil {
					t.Fatal(err)
				}
				got, err := f.svc.Invoice(f.ctx, f.attorney, inv.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got.AmountPaidCents != 0 || got.BalanceDueCents != inv.TotalCents || got.Status != StatusSent {
					t.Fatalf("invoice after %s refund + reversal: paid=%d balance=%d status=%s", tc.name, got.AmountPaidCents, got.BalanceDueCents, got.Status)
				}
			})
		}
	})

	t.Run("pending_refund_completes_after_reversal", func(t *testing.T) {
		f := newFx(t)
		m, client := f.matter("Pending After Reverse", billingHourly, 0, 250_00)
		f.logTime(f.attorney, m.ID, "2026-06-01", 20, nil) // $500
		inv := f.sent(m.ID)
		pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{
			ContactID: client, MatterID: m.ID, AmountCents: inv.TotalCents, Destination: DestOperating,
			Method: "check", ReferenceNumber: "pend-rev", InvoiceID: inv.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		pending, err := f.svc.CreatePaymentRefund(f.ctx, f.attorney, pay.ID, RefundInput{
			AmountCents: 150_00, Reason: "pending refund", Status: RefundPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		revPay, err := f.svc.ReversePayment(f.ctx, f.attorney, pay.ID, "reversed before refund settled")
		if err != nil {
			t.Fatal(err)
		}
		f.now = f.now.Add(time.Minute)
		if _, err := f.svc.UpdatePaymentRefundStatus(f.ctx, f.attorney, pay.ID, pending.ID, RefundCompleted, ""); err != nil {
			t.Fatal(err)
		}
		gotPay, err := f.svc.Payment(f.ctx, f.attorney, pay.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotPay.Status != PayReversed || gotPay.RefundedCents != 0 || gotPay.RefundState != RefundNone || !gotPay.UpdatedAt.Equal(revPay.UpdatedAt) {
			t.Fatalf("reversed payment mutated by pending refund completion: got %+v want unchanged from %+v", gotPay, revPay)
		}
		got, err := f.svc.Invoice(f.ctx, f.attorney, inv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.AmountPaidCents != 0 || got.BalanceDueCents != inv.TotalCents || got.Status != StatusSent {
			t.Fatalf("invoice after reversal + pending refund completion: paid=%d balance=%d status=%s", got.AmountPaidCents, got.BalanceDueCents, got.Status)
		}
	})
}
