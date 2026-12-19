package billing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

type deliveryTestMailer func(context.Context, Message) error

func (m deliveryTestMailer) Send(ctx context.Context, msg Message) error { return m(ctx, msg) }

func TestAutopayWaitsForConfirmedInvoiceDelivery(t *testing.T) {
	for _, deliver := range []string{"email", "file"} {
		t.Run(deliver, func(t *testing.T) {
			r := newConsentRig(t)
			f := r.f
			mod := &creditRaceModule{amount: map[string]int64{}, cancelled: map[string]bool{}}
			f.svc.plans.CallProvider = mod.call
			r.record(t, PayCompleted)
			f.logTime(f.attorney, r.grant.MatterID, "2026-06-10", 10, nil)
			invs, err := f.svc.DraftInvoices(f.ctx, f.staff, DraftRequest{MatterID: r.grant.MatterID})
			if err != nil || len(invs) != 1 {
				t.Fatalf("draft: %+v %v", invs, err)
			}
			id := invs[0].ID
			if _, err := f.svc.ApproveInvoice(f.ctx, f.attorney, id); err != nil {
				t.Fatal(err)
			}
			// A failing mailer observes the already committed invoice and runs the poll while
			// delivery is still pending. Even an explicitly queued stale sync must not schedule.
			rejection := errors.New("synthetic SMTP rejection")
			attempts := 0
			f.svc.d.Mail = deliveryTestMailer(func(ctx context.Context, msg Message) error {
				if !strings.Contains(msg.Subject, "invoice") && !strings.Contains(strings.ToLower(msg.Subject), "invoice") {
					t.Fatalf("unexpected mail: %s", msg.Subject)
				}
				attempts++
				row, err := f.svc.invoice(ctx, id)
				if err != nil || !row.Open() || !row.AutopayDeliveryPending {
					t.Fatalf("invoice not pending: %+v %v", row, err)
				}
				if mod.next != 0 {
					t.Fatal("processor scheduled before mail acceptance")
				}
				if err := f.svc.saveSentSync(ctx, id); err != nil {
					t.Fatal(err)
				}
				if err := f.svc.PollAutopay(ctx); err != nil {
					t.Fatal(err)
				}
				if mod.next != 0 {
					t.Fatal("poll scheduled an unconfirmed delivery")
				}
				if attempts == 1 {
					return rejection
				}
				return nil
			})
			if _, err := f.svc.SendInvoice(f.ctx, f.attorney, id, "email"); !errors.Is(err, rejection) {
				t.Fatalf("send failure: %v", err)
			}
			row, err := f.svc.invoice(f.ctx, id)
			if err != nil || row.Status != StatusDraft || row.AutopayDeliveryPending {
				t.Fatalf("failed delivery not undone: %+v %v", row, err)
			}
			if mod.next != 0 {
				t.Fatal("failed email scheduled a debit")
			}
			row, err = f.svc.SendInvoice(f.ctx, f.attorney, id, deliver)
			if err != nil || row.AutopayDeliveryPending || !row.Open() {
				t.Fatalf("confirmed delivery: %+v %v", row, err)
			}
			if err := f.svc.PollAutopay(f.ctx); err != nil {
				t.Fatal(err)
			}
			charge, err := f.svc.scheduledCharge(f.ctx, id)
			if err != nil || charge == nil || charge.AmountCents != row.BalanceDueCents || mod.next != 1 {
				t.Fatalf("confirmed delivery schedules once: %+v %v; calls %d", charge, err, mod.next)
			}
		})
	}
}

// An invoice whose email was accepted before the client enrolled in autopay was never
// covered by that consent, so resending it after enrollment schedules no debit.
func TestAutopayIgnoresResendOfInvoiceDeliveredBeforeEnrollment(t *testing.T) {
	r := newConsentRig(t)
	f := r.f
	mod := &creditRaceModule{amount: map[string]int64{}, cancelled: map[string]bool{}}
	f.svc.plans.CallProvider = mod.call
	f.svc.d.Mail = deliveryTestMailer(func(context.Context, Message) error { return nil })
	f.logTime(f.attorney, r.grant.MatterID, "2026-06-10", 10, nil)
	invs, err := f.svc.DraftInvoices(f.ctx, f.staff, DraftRequest{MatterID: r.grant.MatterID})
	if err != nil || len(invs) != 1 {
		t.Fatalf("draft: %+v %v", invs, err)
	}
	id := invs[0].ID
	if _, err := f.svc.ApproveInvoice(f.ctx, f.attorney, id); err != nil {
		t.Fatal(err)
	}
	if row, err := f.svc.SendInvoice(f.ctx, f.attorney, id, "email"); err != nil || row.AutopayDeliveryPending || !row.Open() {
		t.Fatalf("delivery before enrollment: %+v %v", row, err)
	}
	r.record(t, PayCompleted)
	if rows, err := f.svc.queryAutopay(f.ctx, `WHERE matter_id = $1 AND status = 'active'`, r.grant.MatterID); err != nil || len(rows) != 1 {
		t.Fatalf("enrollment: %+v %v", rows, err)
	}
	row, err := f.svc.SendInvoice(f.ctx, f.attorney, id, "email")
	if err != nil || row.AutopayDeliveryPending || !row.Open() {
		t.Fatalf("resend after enrollment: %+v %v", row, err)
	}
	if err := f.svc.PollAutopay(f.ctx); err != nil {
		t.Fatal(err)
	}
	charge, err := f.svc.scheduledCharge(f.ctx, id)
	if err != nil || charge != nil || mod.next != 0 {
		t.Fatalf("resend of a pre-enrollment invoice scheduled a debit: %+v %v; calls %d", charge, err, mod.next)
	}
}

// Mandatory recipients get the details for both kinds of alerts even if an extra address is rejected.
func TestMissedChargeEmailsDeliverToStaffWhenExtraIsRejected(t *testing.T) {
	f, _, _, matter, contact, _ := pmsFixture(t)
	roles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	attorneyRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAttorney})
	f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
		return []domain.User{{Active: true, Meta: domain.Meta{ID: f.admin.UserID}, Roles: roles, Email: "admin@example.test"}, {Active: true, Meta: domain.Meta{ID: f.attorney.UserID}, Email: "attorney@example.test", Roles: attorneyRoles}, {Roles: roles, Email: "inactive-admin@example.test"}}, nil
	}
	if _, err := f.svc.d.Settings.Set(f.ctx, "lawpay.missed_charge_email_extra", "bookkeeper@example.test", f.admin); err != nil {
		t.Fatal(err)
	}
	rejected := errors.New("extra address rejected")
	var attempted, delivered []Message
	f.svc.d.Mail = deliveryTestMailer(func(_ context.Context, m Message) error {
		attempted = append(attempted, m)
		for _, to := range m.To {
			if to == "bookkeeper@example.test" {
				return rejected
			}
		}
		delivered = append(delivered, m)
		return nil
	})
	if err := f.svc.missedChargeEmailReference(f.ctx, contact, matter, "", 12345, DestTrust, "synthetic-transaction"); !errors.Is(err, rejected) {
		t.Fatalf("optional delivery error: %v", err)
	}
	f.svc.sendPlanMissedCharge(f.ctx, PaymentPlan{MatterID: matter, PayerContactID: contact}, 12345, "synthetic-transaction")
	if len(attempted) != 4 || len(delivered) != 2 {
		t.Fatalf("attempted %+v and delivered %+v", attempted, delivered)
	}
	for _, m := range delivered {
		if len(m.To) != 2 || !strings.Contains(m.Text, "synthetic-transaction") || !strings.Contains(m.Text, "123.45") {
			t.Fatalf("missed-charge email: %+v", m)
		}
	}
}

func TestAutopayNoticesRequireLivePortalAccess(t *testing.T) {
	f, _, payer, matter, contact, _ := pmsFixture(t)
	ap := InvoiceAutopay{MatterID: matter, ContactID: contact, ClientUserID: payer.UserID}
	inv := Invoice{Invoice: domain.Invoice{MatterID: matter, Number: "SYNTHETIC-001", BalanceDueCents: 2400}}
	charge := AutopayCharge{AmountCents: 2400}
	var payerMail []Message
	f.svc.d.Mail = deliveryTestMailer(func(_ context.Context, mail Message) error {
		for _, to := range mail.To {
			if to == "cora@example.test" {
				payerMail = append(payerMail, mail)
			}
		}
		return nil
	})
	send := func() {
		f.svc.overLimitEmail(f.ctx, ap, inv)
		f.svc.failedEmail(f.ctx, ap, inv, charge)
	}
	send()
	if len(payerMail) != 2 {
		t.Fatalf("active payer got %d notices, want 2", len(payerMail))
	}
	user, err := f.pm.User(f.ctx, payer.UserID)
	if err != nil {
		t.Fatal(err)
	}
	user.Active = false
	if err := f.pm.PutUser(f.ctx, user); err != nil {
		t.Fatal(err)
	}
	send()
	if len(payerMail) != 2 {
		t.Fatalf("deactivated payer received invoice details: %v", payerMail[2:])
	}
	user.Active = true
	if err := f.pm.PutUser(f.ctx, user); err != nil {
		t.Fatal(err)
	}
	row, err := f.pm.Matter(f.ctx, matter)
	if err != nil {
		t.Fatal(err)
	}
	row.Status, row.ClosedOn = practice.StatusClosed, "2000-01-01"
	if err := f.pm.UpdateMatter(f.ctx, row); err != nil {
		t.Fatal(err)
	}
	send()
	if len(payerMail) != 2 {
		t.Fatalf("payer outside the access window received invoice details: %v", payerMail[2:])
	}
}
