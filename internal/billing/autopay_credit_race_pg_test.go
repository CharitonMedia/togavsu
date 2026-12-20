package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// creditRaceModule is a payment.plans.v1 module that keeps each charge it scheduled with
// its amount. Its first schedule_invoice runs hook before it answers, so another core can
// work the invoice while this one waits; every schedule_invoice sent while hook runs gets
// no clear answer (unavailable).
type creditRaceModule struct {
	mu        sync.Mutex
	next      int
	amount    map[string]int64
	cancelled map[string]bool
	hook      func(invoice string)
	inHook    bool
	unclear   int
}

func (m *creditRaceModule) call(_ context.Context, _ string, op string, body []byte) (int, []byte, error) {
	var env struct {
		Input map[string]any `json:"input"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return 0, nil, err
	}
	m.mu.Lock()
	if op == opScheduleInvoice && m.inHook {
		m.unclear++
		m.mu.Unlock()
		return 200, []byte(`{"ok":false,"error":{"code":"unavailable","message":"Synthetic module is busy."}}`), nil
	}
	if op == opScheduleInvoice && m.hook != nil {
		hook := m.hook
		m.hook, m.inHook = nil, true
		m.mu.Unlock()
		invoice, _ := env.Input["invoice_id"].(string)
		hook(invoice)
		m.mu.Lock()
		m.inHook = false
	}
	defer m.mu.Unlock()
	switch op {
	case opScheduleInvoice:
		m.next++
		id := fmt.Sprintf("synthetic-credit-race-%d", m.next)
		amount, _ := env.Input["amount_cents"].(float64)
		m.amount[id] = int64(amount)
		return 200, []byte(`{"ok":true,"result":{"scheduled_id":"` + id + `","status":"scheduled"}}`), nil
	case opCancelScheduled:
		id, _ := env.Input["scheduled_id"].(string)
		m.cancelled[id] = true
		return 200, []byte(`{"ok":true,"result":{"scheduled_id":"` + id + `","status":"cancelled"}}`), nil
	}
	return 200, []byte(`{"ok":false,"error":{"code":"unsupported","message":"Synthetic module refuses ` + op + `."}}`), nil
}

// live are the amounts of the charges the module would still run.
func (m *creditRaceModule) live() []int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []int64
	for id, amount := range m.amount {
		if !m.cancelled[id] {
			out = append(out, amount)
		}
	}
	return out
}

// TestAutopayModuleCreditWhileScheduleWaits: during a core swap two cores run on one
// database. The first core sends the module a schedule_invoice call for a newly sent
// invoice and waits for the answer. Meanwhile the second core credits the invoice (a
// write-off); its own sync sends the same call again, gets no clear answer, and, as the
// call is still waiting, finishes the invoice's work and deletes its row. The first core's
// answer then lands and records the charge for the balance before the credit.
//
// That answer must save the invoice's work with the charge, since the charge no longer
// matches the invoice, so the next minute tick cancels it with the module and schedules
// the balance left after the credit. The module must never be left holding the
// pre-credit amount.
func TestAutopayModuleCreditWhileScheduleWaits(t *testing.T) {
	f, pool := pgFx(t)
	mod := &creditRaceModule{amount: map[string]int64{}, cancelled: map[string]bool{}}
	plans := PlanDeps{Module: func(context.Context, string) PlanModule {
		return PlanModule{Name: "Synthetic Plans", Ready: true, Checkout: true, Destinations: []string{"trust", "operating"}}
	}, CallProvider: mod.call}
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(f.ctx, "lawpay.core_trust_account", string(f.account), f.admin); err != nil {
		t.Fatal(err)
	}
	f.svc.d.Settings = reg
	f.svc.SetAutopayStore(pool)
	f.svc.SetPlans(plans)

	// The second core: its own billing service and store on the same database.
	aud, err := audit.New(audit.NewPostgres(pool), func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(Deps{Store: NewPostgres(pool), Practice: f.pm, Matters: f.ps.Policy.Matters, Audit: aud, Trust: f.trust,
		Mail: f.mail, Mirror: f.pm, Now: func() time.Time { return f.now }, Settings: reg})
	if err != nil {
		t.Fatal(err)
	}
	other.SetAutopayStore(pool)
	other.SetPlans(plans)

	m, contact := f.matter("Credit while scheduling", billingHourly, 0, 250_00)
	client := person(f.id(), domain.RoleClient)
	enc, _ := domain.MarshalRoles(client.Roles)
	f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact})
	pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: m.ID, AmountCents: 50_00, Destination: DestOperating,
		Method: "card", ReferenceNumber: "synthetic-credit-race-card"})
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

	const credit = 100_00
	var creditErr error
	mod.hook = func(invoice string) {
		// The second core credits the invoice while the first waits for the module.
		_, creditErr = other.WriteOff(context.Background(), f.attorney, domain.ID(invoice), credit, "courtesy")
	}
	inv := f.sent(m.ID)
	if mod.hook != nil {
		t.Fatal("the first core never sent the schedule call")
	}
	if creditErr != nil {
		t.Fatalf("the second core's credit: %v", creditErr)
	}
	if mod.unclear != 1 {
		t.Fatalf("the second core sent the waiting call %d times with no clear answer, so the race wasn't run", mod.unclear)
	}
	now, err := f.svc.invoice(f.ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := now.BalanceDueCents + credit
	stale, err := f.svc.scheduledCharge(f.ctx, inv.ID)
	if err != nil || stale == nil || stale.AmountCents != before {
		t.Fatalf("the first core's answer recorded: %+v %v (balance before the credit %d)", stale, err, before)
	}
	if count(`SELECT count(*) FROM invoice_autopay_module_calls WHERE invoice_id = $1 AND status = 'waiting'`, string(inv.ID)) != 0 {
		t.Fatal("the schedule call still waits after its answer was recorded")
	}
	if n := count(`SELECT count(*) FROM invoice_autopay_sync WHERE invoice_id = $1`, string(inv.ID)); n != 1 {
		t.Errorf("the answer recorded %s on an invoice that now owes %s with no work saved to compare them: %d rows",
			dollars(stale.AmountCents), dollars(now.BalanceDueCents), n)
	}

	// The next minute tick works the saved row.
	if err := f.svc.PollAutopayIfDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM invoice_autopay_sync WHERE invoice_id = $1`, string(inv.ID)); n != 0 {
		t.Fatalf("finished work was left to do again: %d", n)
	}
	cur, err := f.svc.scheduledCharge(f.ctx, inv.ID)
	if err != nil || cur == nil || cur.AmountCents != now.BalanceDueCents {
		t.Fatalf("the invoice's charge after the next tick: %+v %v (balance %d)", cur, err, now.BalanceDueCents)
	}
	if live := mod.live(); len(live) != 1 || live[0] != int64(now.BalanceDueCents) || !mod.cancelled[stale.ScheduledID] {
		t.Fatalf("the module still runs %v; want only %d, with the pre-credit charge %s cancelled", live, now.BalanceDueCents, stale.ScheduledID)
	}
}
