package billing

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// downModule is replaceModule whose cancel_scheduled gets no answer while down is set, as
// if the module were unreachable.
type downModule struct {
	replaceModule
	down bool
}

func (m *downModule) call(ctx context.Context, module string, op string, body []byte) (int, []byte, error) {
	m.mu.Lock()
	down := m.down
	m.mu.Unlock()
	if op == opCancelScheduled && down {
		return 0, nil, errors.New("synthetic module unreachable")
	}
	return m.replaceModule.call(ctx, module, op, body)
}

func (m *downModule) setDown(down bool) {
	m.mu.Lock()
	m.down = down
	m.mu.Unlock()
}

// TestAutopayAsideCollectionHoldsTheInvoice: the core cancels a module's scheduled charge
// and schedules a replacement for the same invoice, then the module runs the cancelled
// charge anyway and reports it paid. The money is set aside as a trust deposit on the
// matter, and in the same transaction the cancelled charge is marked paid, so it holds the
// invoice, and the invoice's work is saved. The replacement is then cancelled with its
// own processor through the stored cancel call, so the invoice is never collected a
// second time, and nothing new is scheduled for it.
//
// module: the invoice changes, so the replacement is the same module's. Its first cancel
// gets no answer; the saved work keeps it, and the next minute tick cancels it.
// lawpay: the client turns on a new autopay with a LawPay card, so the replacement is a
// LawPay scheduled charge, cancelled with LawPay.
func TestAutopayAsideCollectionHoldsTheInvoice(t *testing.T) {
	for _, name := range []string{"module", "lawpay"} {
		t.Run(name, func(t *testing.T) {
			f, pool := pgFx(t)
			mod := &downModule{replaceModule: replaceModule{source: map[string]string{}, cancelled: map[string]bool{}}}
			g := fake.NewLawPay()
			g.SetNow(f.now)
			f.svc.lawpay.Gateway = func(string, string) adapters.LawPay { return g }
			reg, err := settings.New(settings.NewMemory(), quiet{})
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range map[string]string{"payments.autopay_apply_to_invoice": "true", "lawpay.core_trust_account": string(f.account),
				"lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "synthetic-operating", "lawpay.trust_account": "synthetic-trust"} {
				if _, err := reg.Set(f.ctx, key, value, f.admin); err != nil {
					t.Fatal(key, err)
				}
			}
			f.svc.d.Settings = reg
			f.svc.SetAutopayStore(pool)
			f.svc.SetPlans(PlanDeps{Module: func(context.Context, string) PlanModule {
				return PlanModule{Name: "Synthetic Plans", Ready: true, Checkout: true, Destinations: []string{"trust", "operating"}}
			}, CallProvider: mod.call})
			count := func(q string, args ...any) int {
				t.Helper()
				var n int
				if err := pool.QueryRow(q, args...).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}

			m, contact := f.matter("Set-aside hold autopay", billingHourly, 0, 250_00)
			client := person(f.id(), domain.RoleClient)
			enc, _ := domain.MarshalRoles(client.Roles)
			f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact})
			pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: m.ID, AmountCents: 50_00, Destination: DestOperating,
				Method: "card", ReferenceNumber: "synthetic-aside-card"})
			if err != nil || pay.Status != PayCompleted {
				t.Fatalf("source payment: %+v %v", pay, err)
			}
			f.svc.autopayFromProcessor(context.Background(), ProcessorInit{ProcessorModuleID: "synthetic-plans", MatterID: m.ID, ContactID: contact, PaymentID: pay.ID,
				Autopay: &ProcessorAutopay{ClientUserID: client.UserID, CapCents: 1000_00, AuthorizationText: "I authorize autopay", AuthorizedIP: "192.0.2.10"}}, pay)
			f.logTime(f.attorney, m.ID, "2026-06-10", 20, nil)
			inv := f.sent(m.ID)
			ended, err := f.svc.scheduledCharge(f.ctx, inv.ID)
			if err != nil || ended == nil || mod.source[ended.ScheduledID] != "synthetic-aside-card" {
				t.Fatalf("the invoice's first charge: %+v %v", ended, err)
			}

			// The core cancels that charge and schedules a replacement for the invoice.
			switch name {
			case "module":
				if _, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: m.ID, AmountCents: 10_00, Destination: DestOperating,
					Method: "check", InvoiceID: inv.ID}); err != nil {
					t.Fatal(err)
				}
			case "lawpay":
				tx, err := g.Charge(f.ctx, adapters.ChargeRequest{AccountID: "synthetic-trust", TokenID: fake.CardToken, AmountCents: 50_00})
				if err != nil {
					t.Fatal(err)
				}
				limit := domain.Cents(1000_00)
				if _, err := f.svc.turnOnAutopay(f.ctx, client.UserID, autopayAsk{On: true, CapCents: &limit, Text: "I authorize autopay", IP: "192.0.2.10"}, contact, m.ID,
					autopaySource{Processor: BuiltinLawPay, ChargeID: tx.ID}); err != nil {
					t.Fatal(err)
				}
			}
			replacement, err := f.svc.scheduledCharge(f.ctx, inv.ID)
			if err != nil || replacement == nil || replacement.ID == ended.ID {
				t.Fatalf("the replacement: %+v %v", replacement, err)
			}
			wantProcessor := "synthetic-plans"
			if name == "lawpay" {
				wantProcessor = BuiltinLawPay
			}
			if processorOf(replacement.Processor) != wantProcessor || !mod.cancelled[ended.ScheduledID] {
				t.Fatalf("the replacement is on %s, the first charge cancelled %v", replacement.Processor, mod.cancelled[ended.ScheduledID])
			}
			before, err := f.svc.invoice(f.ctx, inv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if name == "module" {
				// The replacement's cancel gets no answer at first.
				mod.setDown(true)
			}

			// The module runs the cancelled charge anyway and reports it paid.
			aid, iid, sid, txID := string(ended.AutopayID), string(inv.ID), ended.ScheduledID, "synthetic-aside-tx-"+name
			occ := ModuleOccurrence{Kind: "autopay", AutopayID: &aid, InvoiceID: &iid, ScheduledID: &sid, ProviderOccurrenceID: "synthetic-aside-occ-" + name,
				DueOn: ended.ScheduledFor, AmountCents: int64(ended.AmountCents), Attempts: 1, TransactionID: &txID}
			if err := f.svc.RecordModuleAutopayOccurrence(f.ctx, "synthetic-plans", EventModulePlanPaid, "synthetic-aside-event-"+name, occ); err != nil {
				t.Fatal(err)
			}
			if count(`SELECT count(*) FROM invoice_autopay_deposits WHERE transaction_id = $1 AND matter_id = $2`, txID, string(m.ID)) != 1 {
				t.Fatal("the money the module collected wasn't recorded once as a trust deposit on the matter")
			}
			if count(`SELECT count(*) FROM invoice_autopay_charges WHERE id = $1 AND status = 'paid' AND attention = 'set_aside' AND payment_id = ''`, string(ended.ID)) != 1 {
				c, _ := f.svc.chargeRow(f.ctx, ended.ID, false)
				t.Errorf("the cancelled charge doesn't hold its invoice after its money was set aside: %+v", c)
			}

			if name == "module" {
				// The cancel got no answer: the replacement is still scheduled, but the
				// invoice's work is saved with its cancel waiting, and the next tick sends it.
				if count(`SELECT count(*) FROM invoice_autopay_sync WHERE invoice_id = $1`, string(inv.ID)) != 1 ||
					count(`SELECT count(*) FROM invoice_autopay_module_calls WHERE charge_id = $1 AND operation = 'cancel_scheduled' AND status = 'waiting'`, string(replacement.ID)) != 1 {
					t.Fatal("the hold committed without the work of cancelling the replacement")
				}
				mod.setDown(false)
				if err := f.svc.PollAutopayIfDue(f.ctx); err != nil {
					t.Fatal(err)
				}
				if !mod.cancelled[replacement.ScheduledID] || mod.live()["synthetic-aside-card"] != 0 {
					t.Fatalf("the module still holds the replacement: %v", mod.live())
				}
			}
			if name == "lawpay" {
				rec, err := g.GetScheduled(f.ctx, replacement.ScheduledID)
				if err != nil || !cancelledAt(rec, replacement.ScheduledID) {
					t.Fatalf("LawPay still holds the replacement: %+v %v", rec, err)
				}
			}
			if count(`SELECT count(*) FROM invoice_autopay_charges WHERE id = $1 AND status = 'cancelled'`, string(replacement.ID)) != 1 {
				c, _ := f.svc.chargeRow(f.ctx, replacement.ID, false)
				t.Fatalf("the replacement wasn't marked cancelled: %+v", c)
			}

			// Nothing new is scheduled for the invoice, and the set-aside money is applied to
			// nothing: the invoice owes what it owed, for staff to settle by hand.
			if err := f.svc.PollAutopayIfDue(f.ctx); err != nil {
				t.Fatal(err)
			}
			if cur, err := f.svc.scheduledCharge(f.ctx, inv.ID); err != nil || cur != nil {
				t.Fatalf("the invoice was scheduled again: %+v %v", cur, err)
			}
			if n := count(`SELECT count(*) FROM invoice_autopay_sync`); n != 0 {
				t.Fatalf("finished work was left to do again: %d", n)
			}
			now, err := f.svc.invoice(f.ctx, inv.ID)
			if err != nil || now.BalanceDueCents != before.BalanceDueCents {
				t.Fatalf("the invoice after the set-aside collection: balance %d, was %d (%v)", now.BalanceDueCents, before.BalanceDueCents, err)
			}
		})
	}
}
