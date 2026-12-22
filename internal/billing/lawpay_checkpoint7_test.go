package billing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

type checkpoint7Gateway struct {
	adapters.LawPay
	changeCharge func(*adapters.Transaction)
	changeRefund func(*adapters.Transaction)
}

func (g checkpoint7Gateway) Charge(ctx context.Context, in adapters.ChargeRequest) (adapters.Transaction, error) {
	tx, err := g.LawPay.Charge(ctx, in)
	if err == nil && g.changeCharge != nil {
		g.changeCharge(&tx)
	}
	return tx, err
}
func (g checkpoint7Gateway) Refund(ctx context.Context, id string, n int64) (adapters.Transaction, error) {
	tx, err := g.LawPay.Refund(ctx, id, n)
	if err == nil && g.changeRefund != nil {
		g.changeRefund(&tx)
	}
	return tx, err
}

func TestCheckpoint7ChargeRequiresConfirmation(t *testing.T) {
	for _, portal := range []bool{false, true} {
		for _, scenario := range []string{"pending", "empty_status", "empty_id", "unknown_status", "zero_amount", "wrong_amount"} {
			t.Run(scenario+map[bool]string{false: "-operating", true: "-portal"}[portal], func(t *testing.T) {
				f, g, client, m, _, _ := pmsFixture(t)
				init := pmsInit(t, f, client, m)
				f.svc.lawpay.Gateway = func(string, string) adapters.LawPay {
					return checkpoint7Gateway{LawPay: g, changeCharge: func(tx *adapters.Transaction) {
						switch scenario {
						case "pending":
							tx.Status = "PENDING"
						case "empty_status":
							tx.Status = ""
						case "empty_id":
							tx.ID = ""
						case "zero_amount":
							tx.AmountCents = 0
						case "wrong_amount":
							tx.AmountCents--
						default:
							tx.Status = "UNRECOGNIZED"
						}
					}}
				}
				var err error
				amount := domain.Cents(100)
				if portal {
					_, err = f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount})
				} else {
					_, err = f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation")
				}
				var pe *PaymentError
				if !errors.As(err, &pe) || pe.Code != "payment_outcome_unknown" || !strings.Contains(pe.Message, "not confirmed") || g.ChargeCalls != 1 {
					t.Fatalf("unconfirmed charge: %v calls=%d", err, g.ChargeCalls)
				}
				if countKind(t, f, kindPayment) != 0 || countKind(t, f, "fake_trust") != 0 {
					t.Fatal("unconfirmed gateway answer wrote money")
				}
			})
		}
	}
}

func TestCheckpoint7RefundRequiresConfirmation(t *testing.T) {
	for _, scenario := range []string{"failed", "pending", "empty_id", "partial"} {
		t.Run(scenario, func(t *testing.T) {
			f, g, _, matter, contact, _ := pmsFixture(t)
			tx, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation")
			if err != nil {
				t.Fatal(err)
			}
			paid, err := f.svc.RecordConsultPayment(f.ctx, f.staff, contact, matter, "standard_consultation", tx)
			if err != nil {
				t.Fatal(err)
			}
			selected, err := f.svc.NoGoConsultPayment(f.ctx, matter)
			if err != nil || selected == nil {
				t.Fatalf("%+v %v", selected, err)
			}
			f.svc.lawpay.Gateway = func(string, string) adapters.LawPay {
				return checkpoint7Gateway{LawPay: g, changeRefund: func(tx *adapters.Transaction) {
					switch scenario {
					case "failed":
						tx.Status = "FAILED"
					case "pending":
						tx.Status = "PENDING"
					case "empty_id":
						tx.ID = ""
					case "partial":
						tx.AmountCents--
					}
				}}
			}
			id, err := f.svc.RefundNoGoConsult(f.ctx, *selected)
			if err == nil || id != "" || !strings.Contains(err.Error(), "refund outcome unknown") {
				t.Fatalf("reported refund: %s %v", id, err)
			}
			row, err := f.svc.payment(f.ctx, paid.PaymentID)
			if err != nil || row.Status != PayCompleted || row.RefundStartedAt == nil || row.RefundConfirmationID != "" {
				t.Fatalf("unconfirmed reversal %+v %v", row, err)
			}
			again, err := f.svc.NoGoConsultPayment(f.ctx, matter)
			if err != nil || again == nil || !strings.Contains(again.SkipReason, "outcome unknown") {
				t.Fatalf("%+v %v", again, err)
			}
			_, err = f.svc.RefundNoGoConsult(f.ctx, *selected)
			if err == nil || g.RefundCalls != 1 {
				t.Fatalf("repeated refund: %v calls=%d", err, g.RefundCalls)
			}
		})
	}
}

type checkpoint7ContactRead struct {
	Practice
	fail bool
}

func (p *checkpoint7ContactRead) Contact(ctx context.Context, id domain.ID) (domain.Contact, error) {
	if p.fail {
		p.fail = false
		return domain.Contact{}, errors.New("synthetic contact read failed after charge")
	}
	return p.Practice.Contact(ctx, id)
}
func TestCheckpoint7IntakeRecheckFailureReportsChargedOutcome(t *testing.T) {
	f, g, _, _, contact, _ := pmsFixture(t)
	p := f.staff
	p.ModuleID = "intake"
	p.Source = domain.SourceModule
	if err := f.svc.ValidateIntakePayment(f.ctx, p, contact, "intake-recheck"); err != nil {
		t.Fatal(err)
	}
	tx, err := f.svc.CreateOperatingCharge(f.ctx, p, fake.CardToken, "standard_consultation")
	if err != nil {
		t.Fatal(err)
	}
	f.svc.d.Practice = &checkpoint7ContactRead{Practice: f.svc.d.Practice, fail: true}
	roles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
		return []domain.User{{Active: true, Meta: domain.Meta{ID: f.admin.UserID}, Roles: roles, Email: "admin@example.test"}}, nil
	}
	_, err = f.svc.RecordIntakePayment(f.ctx, p, contact, "intake-recheck", "standard_consultation", tx)
	var charged *PaymentError
	if !errors.As(err, &charged) || charged.TransactionID != tx.ID || charged.Code != "post_charge_write_failed" || !strings.Contains(charged.Message, "contact the firm") {
		t.Fatalf("lost charge outcome: %v", err)
	}
	if countKind(t, f, kindOperatingPayment) != 0 || countKind(t, f, "payment_error_log") != 1 || len(f.mail.sent) != 1 || g.ChargeCalls != 1 {
		t.Fatal("post-charge recheck lost diagnostics or repeated charge")
	}
}
