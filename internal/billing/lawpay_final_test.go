package billing

import (
	"bytes"
	"context"
	"errors"
	"log"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

type observeNoGoRefund struct {
	adapters.LawPay
	before func()
}

func (g observeNoGoRefund) Refund(ctx context.Context, id string, amount int64) (adapters.Transaction, error) {
	g.before()
	return g.LawPay.Refund(ctx, id, amount)
}

func TestNoGoMarkBeforeRefundAndReversalFailure(t *testing.T) {
	var diagnostic bytes.Buffer
	priorOutput := log.Writer()
	log.SetOutput(&diagnostic)
	t.Cleanup(func() { log.SetOutput(priorOutput) })
	f, g, _, matter, contact, st := pmsFixture(t)
	tx, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation")
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.RecordConsultPayment(f.ctx, f.staff, contact, matter, "standard_consultation", tx)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := f.svc.NoGoConsultPayment(f.ctx, matter)
	if err != nil || selected == nil {
		t.Fatalf("%+v %v", selected, err)
	}
	adminRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	attorneyRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAttorney})
	f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
		return []domain.User{{Active: true, Meta: domain.Meta{ID: f.admin.UserID}, Roles: adminRoles, Email: "admin@example.test"}, {Active: true, Meta: domain.Meta{ID: f.attorney.UserID}, Email: "attorney@example.test", Roles: attorneyRoles}}, nil
	}
	if _, err := f.svc.d.Settings.Set(f.ctx, "lawpay.missed_charge_email_extra", "extra@example.test", f.admin); err != nil {
		t.Fatal(err)
	}
	f.svc.lawpay.Gateway = func(string, string) adapters.LawPay {
		return observeNoGoRefund{LawPay: g, before: func() {
			// Read committed state through the ordinary store, outside the marking transaction.
			row, err := f.svc.payment(f.ctx, selected.ID)
			if err != nil || row.RefundStartedAt == nil || row.Status != PayCompleted {
				t.Fatalf("gateway entered without mark: %+v %v", row, err)
			}
			st.fail = true
		}}
	}
	id, err := f.svc.RefundNoGoConsult(f.ctx, *selected)
	if err == nil || id == "" || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "No-Go refund") || g.RefundCalls != 1 {
		t.Fatalf("receipt %s %v", id, err)
	}
	if !strings.Contains(diagnostic.String(), id) || !strings.Contains(diagnostic.String(), "No-Go refund") {
		t.Fatal("process log omitted refund receipt", diagnostic.String())
	}
	if countKind(t, f, "payment_error_log") != 1 || len(f.mail.sent) != 2 || !reflect.DeepEqual(f.mail.sent[1].To, []string{"extra@example.test"}) {
		t.Fatal("missing diagnostic or missed-charge email")
	}
	msg := f.mail.sent[0]
	sort.Strings(msg.To)
	if !reflect.DeepEqual(msg.To, []string{"admin@example.test", "attorney@example.test"}) {
		t.Fatalf("recipients %v", msg.To)
	}
	for _, value := range []string{"No-Go refund", id, string(matter), string(contact), "17500", "operating"} {
		if !strings.Contains(msg.Subject+msg.Text, value) {
			t.Fatalf("missing %q: %+v", value, msg)
		}
	}
	row, err := f.svc.payment(f.ctx, selected.ID)
	if err != nil || row.Status != PayCompleted || row.RefundStartedAt == nil {
		t.Fatalf("mark did not survive: %+v %v", row, err)
	}
	st.fail = false
	again, err := f.svc.NoGoConsultPayment(f.ctx, matter)
	if err != nil || again == nil || again.SkipReason != "refund outcome unknown: check the LawPay console" || again.TransactionID != "" {
		t.Fatalf("%+v %v", again, err)
	}
	_, err = f.svc.RefundNoGoConsult(f.ctx, *selected)
	if err == nil || g.RefundCalls != 1 {
		t.Fatal("reused selection started another refund")
	}
}

func TestNoGoMarkWriteFailureDoesNotCallGateway(t *testing.T) {
	f, g, _, matter, contact, st := pmsFixture(t)
	tx, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation")
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.RecordConsultPayment(f.ctx, f.staff, contact, matter, "standard_consultation", tx)
	if err != nil {
		t.Fatal(err)
	}
	pay, err := f.svc.NoGoConsultPayment(f.ctx, matter)
	if err != nil {
		t.Fatal(err)
	}
	st.fail = true
	_, err = f.svc.RefundNoGoConsult(f.ctx, *pay)
	if err == nil || g.RefundCalls != 0 {
		t.Fatal("refund without committed mark")
	}
	row, err := f.svc.payment(f.ctx, pay.ID)
	if err != nil || row.RefundStartedAt != nil {
		t.Fatal("failed mark persisted")
	}
}

func TestClientScopesNeverAllowGenericServiceWrites(t *testing.T) {
	f, _, client, matter, contact, _ := pmsFixture(t)
	for _, source := range []domain.ActorSource{domain.SourceUI, domain.SourceModule} {
		p := client
		p.Source = source
		p.Scopes = []string{"payments:write", "trust:write"}
		if source == domain.SourceModule {
			p.ModuleID = "final-portal"
		}
		_, err := f.svc.CreatePayment(f.ctx, p, PaymentInput{MatterID: matter, ContactID: contact, Destination: DestOperating, Method: "cash", AmountCents: 100})
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeForbidden {
			t.Fatalf("client service write: %v", err)
		}
	}
	if countKind(t, f, kindPayment) != 0 {
		t.Fatal("client wrote payment")
	}
}
