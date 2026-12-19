package billing

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// lateModule is replaceModule whose first schedule_invoice for the old card runs hook
// before it answers: another core works the invoice while this core waits for the answer.
type lateModule struct {
	replaceModule
	oldCard string
	hook    func()
}

func (m *lateModule) call(ctx context.Context, module string, op string, body []byte) (int, []byte, error) {
	if op == opScheduleInvoice && m.hook != nil {
		var env struct {
			Input map[string]any `json:"input"`
		}
		if err := json.Unmarshal(body, &env); err == nil && env.Input["source_charge_id"] == m.oldCard {
			hook := m.hook
			m.hook = nil
			hook()
		}
	}
	return m.replaceModule.call(ctx, module, op, body)
}

// TestAutopayModuleLateAnswerAfterReplacement: during a core swap two cores run on one
// database. The first core sends the module a schedule_invoice call for a newly sent
// invoice from the client's old card. Before the module's answer reaches it, the client
// pays again with a new card and autopay is replaced on the second core, whose sync
// abandons the old call, saves its schedule_unknown hold and finishes the invoice's work.
// The old answer then reaches the first core, which records the old card's charge and
// lifts the hold.
//
// That answer must save the invoice's work with the charge and mark the charge as one for
// an autopay that changed. synced: the next minute tick cancels the old card's charge
// with the module and schedules the invoice on the new card. paid: the module runs the old
// card's charge first and reports it paid; the money is recorded once as a trust deposit
// set aside for staff, never applied to the invoice, and autopay charges the invoice no
// second time.
func TestAutopayModuleLateAnswerAfterReplacement(t *testing.T) {
	for _, name := range []string{"synced", "paid"} {
		t.Run(name, func(t *testing.T) {
			f, pool := pgFx(t)
			mod := &lateModule{replaceModule: replaceModule{source: map[string]string{}, cancelled: map[string]bool{}}, oldCard: "synthetic-late-old-card"}
			plans := PlanDeps{Module: func(context.Context, string) PlanModule {
				return PlanModule{Name: "Synthetic Plans", Ready: true, Checkout: true, Destinations: []string{"trust", "operating"}}
			}, CallProvider: mod.call}
			reg, err := settings.New(settings.NewMemory(), quiet{})
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range map[string]string{"payments.autopay_apply_to_invoice": "true", "lawpay.core_trust_account": string(f.account)} {
				if _, err := reg.Set(f.ctx, key, value, f.admin); err != nil {
					t.Fatal(key, err)
				}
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

			m, contact := f.matter("Late answer autopay", billingHourly, 0, 250_00)
			client := person(f.id(), domain.RoleClient)
			enc, _ := domain.MarshalRoles(client.Roles)
			f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact})
			paid := func(charge string) (ProcessorInit, Payment) {
				t.Helper()
				pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: m.ID, AmountCents: 50_00, Destination: DestOperating,
					Method: "card", ReferenceNumber: charge})
				if err != nil || pay.Status != PayCompleted {
					t.Fatalf("payment %s: %+v %v", charge, pay, err)
				}
				return ProcessorInit{ProcessorModuleID: "synthetic-plans", MatterID: m.ID, ContactID: contact, PaymentID: pay.ID,
					Autopay: &ProcessorAutopay{ClientUserID: client.UserID, CapCents: 1000_00, AuthorizationText: "I authorize autopay", AuthorizedIP: "192.0.2.10"}}, pay
			}
			autopayOf := func(pay Payment) InvoiceAutopay {
				t.Helper()
				rows, err := f.svc.queryAutopay(f.ctx, `WHERE source_payment_id = $1`, pay.ID)
				if err != nil || len(rows) != 1 {
					t.Fatalf("autopay from %s: %+v %v", pay.ReferenceNumber, rows, err)
				}
				return rows[0]
			}
			count := func(q string, args ...any) int {
				t.Helper()
				var n int
				if err := pool.QueryRow(q, args...).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}

			oldGrant, oldPay := paid(mod.oldCard)
			f.svc.autopayFromProcessor(context.Background(), oldGrant, oldPay)
			oldAutopay := autopayOf(oldPay)
			newGrant, newPay := paid("synthetic-late-new-card")
			f.logTime(f.attorney, m.ID, "2026-06-10", 20, nil)

			// The second core replaces the autopay while the first waits for the module.
			mod.hook = func() { other.autopayFromProcessor(context.Background(), newGrant, newPay) }
			inv := f.sent(m.ID)
			if mod.hook != nil {
				t.Fatal("the first core never sent the old card's schedule call")
			}
			newAutopay := autopayOf(newPay)
			if newAutopay.Status != AutopayActive || autopayOf(oldPay).Status == AutopayActive {
				t.Fatalf("the replacement: old %+v new %+v", autopayOf(oldPay), newAutopay)
			}
			if count(`SELECT count(*) FROM invoice_autopay_module_calls WHERE invoice_id = $1 AND autopay_id = $2 AND status = 'answered' AND charge_id <> ''`, string(inv.ID), string(oldAutopay.ID)) != 1 ||
				count(`SELECT count(*) FROM invoice_autopay_charges WHERE invoice_id = $1 AND scheduled_id LIKE 'unknown:%' AND status = 'cancelled' AND attention = ''`, string(inv.ID)) != 1 {
				t.Fatal("the second core never abandoned the call before its answer was recorded, so the race wasn't run")
			}
			stale, err := f.svc.scheduledCharge(f.ctx, inv.ID)
			if err != nil || stale == nil || stale.AutopayID != oldAutopay.ID || mod.source[stale.ScheduledID] != mod.oldCard {
				t.Fatalf("the old card's charge the late answer recorded: %+v %v", stale, err)
			}

			// The late answer saved the invoice's work with the charge, and marked the charge.
			if n := count(`SELECT count(*) FROM invoice_autopay_sync WHERE invoice_id = $1`, string(inv.ID)); n != 1 {
				t.Fatalf("the late answer recorded a live charge on the replaced card with no work saved to compare the invoice: %d rows", n)
			}
			if count(`SELECT count(*) FROM invoice_autopay_charges WHERE id = $1 AND autopay_changed`, string(stale.ID)) != 1 {
				t.Fatal("the old card's charge isn't marked as one for an autopay that changed")
			}
			balance := inv.BalanceDueCents

			if name == "paid" {
				// The module runs the old card's charge before any sync, and reports it paid.
				aid, iid, sid, tx := string(oldAutopay.ID), string(inv.ID), stale.ScheduledID, "synthetic-late-tx-1"
				occ := ModuleOccurrence{Kind: "autopay", AutopayID: &aid, InvoiceID: &iid, ScheduledID: &sid, ProviderOccurrenceID: "synthetic-late-occ-1",
					DueOn: stale.ScheduledFor, AmountCents: int64(stale.AmountCents), Attempts: 1, TransactionID: &tx}
				if err := f.svc.RecordModuleAutopayOccurrence(f.ctx, "synthetic-plans", EventModulePlanPaid, "synthetic-late-event-1", occ); err != nil {
					t.Fatal(err)
				}
				if count(`SELECT count(*) FROM invoice_autopay_module_events WHERE event_id = 'synthetic-late-event-1' AND set_aside AND deposit_transaction_id = $1`, tx) != 1 {
					t.Fatal("the old card's paid occurrence was recorded as an autopay payment instead of set aside")
				}
				if count(`SELECT count(*) FROM invoice_autopay_deposits WHERE transaction_id = $1 AND matter_id = $2`, tx, string(m.ID)) != 1 {
					t.Fatal("the money the module collected wasn't recorded once as a trust deposit on the matter")
				}
				if count(`SELECT count(*) FROM invoice_autopay_charges WHERE id = $1 AND status = 'paid' AND attention = 'set_aside' AND NOT apply_pending AND payment_id = ''`, string(stale.ID)) != 1 {
					c, _ := f.svc.chargeRow(f.ctx, stale.ID, false)
					t.Fatalf("the old card's charge after its paid report: %+v", c)
				}
			}

			// The next minute tick works the saved row.
			if err := f.svc.PollAutopayIfDue(f.ctx); err != nil {
				t.Fatal(err)
			}
			if n := count(`SELECT count(*) FROM invoice_autopay_sync`); n != 0 {
				t.Fatalf("finished work was left to do again: %d", n)
			}
			now, err := f.svc.invoice(f.ctx, inv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if now.BalanceDueCents != balance {
				t.Fatalf("the old card's charge was applied to the invoice: balance %d, was %d", now.BalanceDueCents, balance)
			}
			cur, err := f.svc.scheduledCharge(f.ctx, inv.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "synced":
				if live := mod.live(); live[mod.oldCard] != 0 || live["synthetic-late-new-card"] != 1 || !mod.cancelled[stale.ScheduledID] {
					t.Fatalf("the module's charges after the next tick: %v", live)
				}
				if cur == nil || cur.AutopayID != newAutopay.ID || cur.AmountCents != stale.AmountCents || mod.source[cur.ScheduledID] != "synthetic-late-new-card" {
					t.Fatalf("the invoice's charge after the next tick: %+v", cur)
				}
				if count(`SELECT count(*) FROM invoice_autopay_charges WHERE id = $1 AND status = 'cancelled'`, string(stale.ID)) != 1 {
					t.Fatal("the old card's charge wasn't marked cancelled")
				}
			case "paid":
				// The old card's charge ran, and its money is set aside; the new card is never
				// charged for the same invoice.
				if live := mod.live(); live["synthetic-late-new-card"] != 0 || cur != nil {
					t.Fatalf("the invoice was charged again after the old card's charge ran: %v %+v", live, cur)
				}
			}
		})
	}
}
