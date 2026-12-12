package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// replaceModule is a payment.plans.v1 module that keeps the charges it scheduled, each with
// the source charge it charges, and which of them were cancelled.
type replaceModule struct {
	mu        sync.Mutex
	next      int
	source    map[string]string // scheduled id -> source charge id
	cancelled map[string]bool
}

func (m *replaceModule) call(_ context.Context, _ string, op string, body []byte) (int, []byte, error) {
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
		id := fmt.Sprintf("synthetic-scheduled-%d", m.next)
		m.source[id], _ = env.Input["source_charge_id"].(string)
		return 200, []byte(`{"ok":true,"result":{"scheduled_id":"` + id + `","status":"scheduled"}}`), nil
	case opCancelScheduled:
		id, _ := env.Input["scheduled_id"].(string)
		m.cancelled[id] = true
		return 200, []byte(`{"ok":true,"result":{"scheduled_id":"` + id + `","status":"cancelled"}}`), nil
	}
	return 200, []byte(`{"ok":false,"error":{"code":"unsupported","message":"Synthetic module refuses ` + op + `."}}`), nil
}

// live are the charges the module would still run, by source charge id.
func (m *replaceModule) live() map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]int{}
	for id, src := range m.source {
		if !m.cancelled[id] {
			out[src]++
		}
	}
	return out
}

// TestAutopayModuleNewSourceMovesChargesAfterACrash: a module's completed callback turns on
// a client's new autopay, from a new card, while the old one holds a scheduled charge, and
// core stops right after the replacement commits, before it moves that charge. The
// replacement saved the invoice's work with the new source, so the next minute tick
// cancels the old card's charge with the module and schedules the invoice on the new
// card; the module is left holding no charge on the old card.
func TestAutopayModuleNewSourceMovesChargesAfterACrash(t *testing.T) {
	f, pool := pgFx(t)
	mod := &replaceModule{source: map[string]string{}, cancelled: map[string]bool{}}
	f.svc.SetAutopayStore(pool)
	f.svc.SetPlans(PlanDeps{Module: func(context.Context, string) PlanModule {
		return PlanModule{Name: "Synthetic Plans", Ready: true, Checkout: true, Destinations: []string{"trust", "operating"}}
	}, CallProvider: mod.call})

	m, contact := f.matter("Replaced autopay", billingHourly, 0, 250_00)
	client := person(f.id(), domain.RoleClient)
	enc, _ := domain.MarshalRoles(client.Roles)
	f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact})
	turnOn := func(charge string) domain.ID {
		t.Helper()
		pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: m.ID, AmountCents: 50_00, Destination: DestOperating,
			Method: "card", ReferenceNumber: charge})
		if err != nil || pay.Status != PayCompleted {
			t.Fatalf("payment %s: %+v %v", charge, pay, err)
		}
		grant := ProcessorInit{ProcessorModuleID: "synthetic-plans", MatterID: m.ID, ContactID: contact, PaymentID: pay.ID,
			Autopay: &ProcessorAutopay{ClientUserID: client.UserID, CapCents: 1000_00, AuthorizationText: "I authorize autopay", AuthorizedIP: "192.0.2.10"}}
		f.svc.autopayFromProcessor(context.Background(), grant, pay)
		rows, err := f.svc.queryAutopay(f.ctx, `WHERE source_payment_id = $1 AND status = 'active'`, pay.ID)
		if err != nil || len(rows) != 1 || rows[0].SourceChargeID != charge {
			t.Fatalf("autopay from %s: %+v %v", charge, rows, err)
		}
		return rows[0].ID
	}

	oldAutopay := turnOn("synthetic-old-card")
	f.logTime(f.attorney, m.ID, "2026-06-10", 20, nil)
	inv := f.sent(m.ID)
	old, err := f.svc.scheduledCharge(f.ctx, inv.ID)
	if err != nil || old == nil || old.AutopayID != oldAutopay || mod.source[old.ScheduledID] != "synthetic-old-card" {
		t.Fatalf("the invoice's charge on the old card: %+v %v", old, err)
	}

	StopAutopaySyncForTest(true)
	t.Cleanup(func() { StopAutopaySyncForTest(false) })
	newAutopay := turnOn("synthetic-new-card")
	if live := mod.live(); live["synthetic-old-card"] != 1 || live["synthetic-new-card"] != 0 {
		t.Fatalf("the module was asked before the crash: %v", live)
	}
	var saved int
	if err := pool.QueryRow(`SELECT count(*) FROM invoice_autopay_sync WHERE invoice_id = $1 AND sent`, string(inv.ID)).Scan(&saved); err != nil || saved != 1 {
		t.Errorf("the new source committed without the work of moving the old card's charge: %d %v", saved, err)
	}

	StopAutopaySyncForTest(false)
	if err := f.svc.PollAutopayIfDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	if live := mod.live(); live["synthetic-old-card"] != 0 || live["synthetic-new-card"] != 1 || !mod.cancelled[old.ScheduledID] {
		t.Fatalf("the module's charges after the next tick: %v", live)
	}
	moved, err := f.svc.scheduledCharge(f.ctx, inv.ID)
	if err != nil || moved == nil || moved.AutopayID != newAutopay || moved.AmountCents != old.AmountCents || mod.source[moved.ScheduledID] != "synthetic-new-card" {
		t.Fatalf("the invoice's charge after the next tick: %+v %v", moved, err)
	}
	if err := pool.QueryRow(`SELECT count(*) FROM invoice_autopay_sync`).Scan(&saved); err != nil || saved != 0 {
		t.Fatalf("finished work was left to do again: %d %v", saved, err)
	}
}
