package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// unclearCancelModule is a payment.plans.v1 module that schedules each invoice charge it
// is asked for. While unclear is set it answers every cancel_scheduled with
// outcome_unknown and cancels nothing; otherwise it cancels the charge and confirms it.
type unclearCancelModule struct {
	mu        sync.Mutex
	next      int
	unclear   bool
	cancels   map[string]int
	cancelled map[string]bool
}

func (m *unclearCancelModule) call(_ context.Context, _ string, op string, body []byte) (int, []byte, error) {
	var env struct {
		Input map[string]any `json:"input"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return 0, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch op {
	case opScheduleInvoice:
		m.next++
		id := fmt.Sprintf("synthetic-retry-check-%d", m.next)
		return 200, []byte(`{"ok":true,"result":{"scheduled_id":"` + id + `","status":"scheduled"}}`), nil
	case opCancelScheduled:
		id, _ := env.Input["scheduled_id"].(string)
		m.cancels[id]++
		if m.unclear {
			return 200, []byte(`{"ok":false,"error":{"code":"outcome_unknown","message":"Synthetic module can't tell."}}`), nil
		}
		m.cancelled[id] = true
		return 200, []byte(`{"ok":true,"result":{"scheduled_id":"` + id + `","status":"cancelled"}}`), nil
	}
	return 200, []byte(`{"ok":false,"error":{"code":"unsupported","message":"Synthetic module refuses ` + op + `."}}`), nil
}

// TestAutopayModuleFailureAfterAnUnconfirmedCancelCancelsRetries: an invoice is credited
// while its autopay charge waits with a payment module. The module can't tell whether it
// cancelled the charge, so the charge is marked for staff and the sync that sent the
// cancel finishes and deletes the invoice's saved work. The module then reports the charge
// failed; its processor may retry it by itself and collect the whole amount, which the
// invoice no longer owes. With no further billing write, the failure saves the invoice's
// work in its own transaction, so the next minute tick asks the module to cancel those
// retries and settles the charge.
func TestAutopayModuleFailureAfterAnUnconfirmedCancelCancelsRetries(t *testing.T) {
	f, pool := pgFx(t)
	mod := &unclearCancelModule{cancels: map[string]int{}, cancelled: map[string]bool{}}
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(f.ctx, "lawpay.core_trust_account", string(f.account), f.admin); err != nil {
		t.Fatal(err)
	}
	f.svc.d.Settings = reg
	f.svc.SetAutopayStore(pool)
	f.svc.SetPlans(PlanDeps{Module: func(context.Context, string) PlanModule {
		return PlanModule{Name: "Synthetic Plans", Ready: true, Checkout: true, Destinations: []string{"trust", "operating"}}
	}, CallProvider: mod.call})

	m, contact := f.matter("Failure after an unclear cancel", billingHourly, 0, 250_00)
	client := person(f.id(), domain.RoleClient)
	enc, _ := domain.MarshalRoles(client.Roles)
	f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact})
	pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: m.ID, AmountCents: 50_00, Destination: DestOperating,
		Method: "card", ReferenceNumber: "synthetic-retry-check-card"})
	if err != nil || pay.Status != PayCompleted {
		t.Fatalf("payment: %+v %v", pay, err)
	}
	f.svc.autopayFromProcessor(context.Background(), ProcessorInit{ProcessorModuleID: "synthetic-plans", MatterID: m.ID, ContactID: contact, PaymentID: pay.ID,
		Autopay: &ProcessorAutopay{ClientUserID: client.UserID, CapCents: 1000_00, AuthorizationText: "I authorize autopay", AuthorizedIP: "192.0.2.10"}}, pay)
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	f.logTime(f.attorney, m.ID, "2026-06-10", 20, nil)
	inv := f.sent(m.ID)
	c, err := f.svc.scheduledCharge(f.ctx, inv.ID)
	if err != nil || c == nil || c.AmountCents != inv.BalanceDueCents {
		t.Fatalf("the sent invoice's charge: %+v %v", c, err)
	}
	saved := func() int {
		return count(`SELECT count(*) FROM invoice_autopay_sync WHERE invoice_id = $1`, string(inv.ID))
	}

	// The credit's sync sends the cancel; the module can't tell whether it cancelled.
	mod.unclear = true
	if _, err := f.svc.WriteOff(f.ctx, f.attorney, inv.ID, 100_00, "courtesy"); err != nil {
		t.Fatal(err)
	}
	if mod.cancels[c.ScheduledID] != 1 || mod.cancelled[c.ScheduledID] ||
		count(`SELECT count(*) FROM invoice_autopay_charges WHERE id = $1 AND status = 'scheduled' AND attention = 'cancel_unknown'`, string(c.ID)) != 1 || saved() != 0 {
		t.Fatalf("after an unclear cancel: cancels %d, saved work %d", mod.cancels[c.ScheduledID], saved())
	}

	// The module reports the charge failed; nothing else writes to the invoice.
	mod.unclear = false
	aid, iid, sid := string(c.AutopayID), string(inv.ID), c.ScheduledID
	occ := ModuleOccurrence{Kind: "autopay", AutopayID: &aid, InvoiceID: &iid, ScheduledID: &sid, ProviderOccurrenceID: "synthetic-retry-check-occ-1",
		DueOn: c.ScheduledFor, AmountCents: int64(c.AmountCents), Attempts: 1}
	if err := f.svc.RecordModuleAutopayOccurrence(f.ctx, "synthetic-plans", EventModulePlanFailed, "synthetic-retry-check-event-1", occ); err != nil {
		t.Fatal(err)
	}
	if count(`SELECT count(*) FROM invoice_autopay_charges WHERE id = $1 AND status = 'failed' AND NOT processor_settled`, string(c.ID)) != 1 {
		t.Fatal("the reported failure wasn't recorded")
	}

	// The next minute tick cancels the processor's retries of the charge.
	if err := f.svc.PollAutopayIfDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	if mod.cancels[c.ScheduledID] != 2 || !mod.cancelled[c.ScheduledID] {
		t.Fatalf("the tick left the module's retries of a charge the credited invoice no longer owes: cancels %d", mod.cancels[c.ScheduledID])
	}
	if count(`SELECT count(*) FROM invoice_autopay_charges WHERE id = $1 AND status = 'failed' AND processor_settled`, string(c.ID)) != 1 || saved() != 0 {
		t.Fatalf("after the tick: saved work %d", saved())
	}
	if n := count(`SELECT count(*) FROM invoice_autopay_charges WHERE invoice_id = $1`, string(inv.ID)); n != 1 {
		t.Fatalf("cancelling the retries scheduled a new charge: %d charges", n)
	}
}
