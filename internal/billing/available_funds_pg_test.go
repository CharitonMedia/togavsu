package billing

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestRealTrustApplyRejectsOverdraft: applying trust to an invoice accepts the exact
// available balance and refuses one cent over, leaving the invoice and ledger unchanged.
func TestRealTrustApplyRejectsOverdraft(t *testing.T) {
	r := realTrustFx(t)
	m, client := r.matter("Available funds", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.deposit(m.ID, client, 200_00)

	beforeInv, err := r.svc.invoice(r.ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeRows := r.ledgerRows()

	if _, _, err := r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, r.account, 200_01); code(err) != domain.CodeConflict {
		t.Fatalf("apply one cent over: %v", err)
	}
	afterInv, err := r.svc.invoice(r.ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterInv.BalanceDueCents != beforeInv.BalanceDueCents || afterInv.AmountPaidCents != beforeInv.AmountPaidCents {
		t.Fatalf("rejected apply changed the invoice: %+v", afterInv.Invoice)
	}
	if r.ledgerRows() != beforeRows {
		t.Fatal("rejected apply wrote a ledger row")
	}

	if _, _, err := r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, r.account, 200_00); err != nil {
		t.Fatal(err)
	}
	settled, err := r.svc.invoice(r.ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if settled.AmountPaidCents != 200_00 {
		t.Fatalf("exact apply paid %d", settled.AmountPaidCents)
	}
}
