package billing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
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

func TestWalledMissedChargeNoticesSurviveOutsideRecipientFailure(t *testing.T) {
	f, _, _, matter, contact, _ := pmsFixture(t)
	roles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
		return []domain.User{{Meta: domain.Meta{ID: f.admin.UserID}, Roles: roles, Email: "admin@example.test"}, {Meta: domain.Meta{ID: f.attorney.UserID}, Email: "attorney@example.test"}}, nil
	}
	if _, err := f.svc.d.Settings.Set(f.ctx, "lawpay.missed_charge_email_extra", "outside@example.test", f.admin); err != nil {
		t.Fatal(err)
	}
	rejected := errors.New("synthetic rejection of outside recipient")
	var attempted []Message
	f.svc.d.Mail = deliveryTestMailer(func(_ context.Context, m Message) error {
		attempted = append(attempted, m)
		if len(attempted) == 1 {
			return rejected
		}
		return nil
	})
	err := f.svc.missedChargeEmailTo(f.ctx, contact, matter, "", 12345, DestTrust, "synthetic-transaction", func(p domain.Principal) bool { return !p.UserID.IsZero() })
	if !errors.Is(err, rejected) || len(attempted) != 2 {
		t.Fatalf("both deliveries must be attempted: %d %v", len(attempted), err)
	}
	if len(attempted[0].To) != 1 || attempted[0].To[0] != "outside@example.test" || strings.Contains(attempted[0].Text, "synthetic-transaction") || strings.Contains(attempted[0].Text, "123.45") {
		t.Fatalf("outside notice is not redacted: %+v", attempted[0])
	}
	if len(attempted[1].To) != 2 || !strings.Contains(attempted[1].Text, "synthetic-transaction") || !strings.Contains(attempted[1].Text, "123.45") {
		t.Fatalf("authorized notice missing: %+v", attempted[1])
	}
}
