package billing

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A scheduled invoice charge on a person's autopay is a hold: taking the payer off the
// matter, or out of the client role, would leave the charge to run on their card. The
// hold says to stop the autopay, and stopping it lifts the hold.
// TestPartyHeldByScheduledAutopay (internal/core) removes the party for real.
func TestScheduledAutopayIsAPartyHold(t *testing.T) {
	f, pool := pgFx(t)
	mod := &replaceModule{source: map[string]string{}, cancelled: map[string]bool{}}
	f.svc.SetAutopayStore(pool)
	f.svc.SetPlans(PlanDeps{Module: func(context.Context, string) PlanModule {
		return PlanModule{Name: "Synthetic Plans", Ready: true, Checkout: true, Destinations: []string{"trust", "operating"}}
	}, CallProvider: mod.call})

	m, contact := f.matter("Autopay hold", billingHourly, 0, 250_00)
	holds := func(who domain.ID) []string {
		t.Helper()
		out, err := f.svc.autopayHolds(f.ctx, m.ID, who)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	client := person(f.id(), domain.RoleClient)
	enc, _ := domain.MarshalRoles(client.Roles)
	f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact})
	pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: m.ID, AmountCents: 50_00, Destination: DestOperating,
		Method: "card", ReferenceNumber: "synthetic-hold-card"})
	if err != nil || pay.Status != PayCompleted {
		t.Fatalf("source payment: %+v %v", pay, err)
	}
	f.svc.autopayFromProcessor(context.Background(), ProcessorInit{ProcessorModuleID: "synthetic-plans", MatterID: m.ID, ContactID: contact, PaymentID: pay.ID,
		Autopay: &ProcessorAutopay{ClientUserID: client.UserID, CapCents: 1000_00, AuthorizationText: "I authorize autopay", AuthorizedIP: "192.0.2.10"}}, pay)
	rows, err := f.svc.queryAutopay(f.ctx, `WHERE source_payment_id = $1 AND status = 'active'`, pay.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("autopay: %+v %v", rows, err)
	}
	// Autopay with nothing scheduled holds no one.
	if got := holds(contact); len(got) != 0 {
		t.Fatalf("holds with no scheduled charge: %v", got)
	}

	f.logTime(f.attorney, m.ID, "2026-06-10", 20, nil) // $500
	inv := f.sent(m.ID)
	charge, err := f.svc.scheduledCharge(f.ctx, inv.ID)
	if err != nil || charge == nil {
		t.Fatalf("the invoice's scheduled charge: %+v %v", charge, err)
	}
	want := "an autopay charge of $500.00 scheduled for " + charge.ScheduledFor + " (stop the autopay first)"
	if got := holds(contact); len(got) != 1 || got[0] != want {
		t.Fatalf("holds with a scheduled charge = %q, want %q", got, want)
	}
	// Someone else on the matter isn't held by this person's autopay.
	if got := holds(f.id()); len(got) != 0 {
		t.Fatalf("another contact's holds: %v", got)
	}

	// A charge the module was asked to schedule and hasn't answered for holds them too: the
	// module may hold it already.
	if _, err := pool.Exec(`UPDATE invoice_autopay_charges SET status = 'cancelled' WHERE id = $1`, string(charge.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`UPDATE invoice_autopay_module_calls SET status = 'waiting' WHERE invoice_id = $1 AND operation = 'schedule_invoice'`, string(inv.ID)); err != nil {
		t.Fatal(err)
	}
	asked := "an autopay charge of $500.00 being scheduled for " + charge.ScheduledFor + " (stop the autopay first)"
	if got := holds(contact); len(got) != 1 || got[0] != asked {
		t.Fatalf("holds with an unanswered schedule call = %q, want %q", got, asked)
	}
	if _, err := pool.Exec(`UPDATE invoice_autopay_module_calls SET status = 'answered' WHERE invoice_id = $1 AND operation = 'schedule_invoice'`, string(inv.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`UPDATE invoice_autopay_charges SET status = 'scheduled' WHERE id = $1`, string(charge.ID)); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.StopAutopay(f.ctx, f.attorney, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := holds(contact); len(got) != 0 || !mod.cancelled[charge.ScheduledID] {
		t.Fatalf("holds after the autopay is stopped: %v", strings.Join(got, "; "))
	}
}
