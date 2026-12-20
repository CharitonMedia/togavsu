package billing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

func TestIntakeOperatingReceiptOwnership(t *testing.T) {
	f, _, client, _, contact, _ := pmsFixture(t)
	p := f.staff
	p.ModuleID = "intake"
	p.Source = domain.SourceModule
	if err := f.svc.ValidateIntakePayment(f.ctx, p, contact, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ValidateIntakePayment(f.ctx, p, "", ""); err == nil {
		t.Fatal("missing reference accepted")
	}
	tx, err := f.svc.CreateOperatingCharge(f.ctx, p, fake.CardToken, "standard_consultation")
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.svc.RecordIntakePayment(f.ctx, p, contact, "intake-1", "standard_consultation", tx)
	if err != nil {
		t.Fatal(err)
	}
	row, err := f.svc.IntakePayment(f.ctx, p, result.PaymentID)
	if err != nil || row.ModuleID != p.ModuleID || row.AmountCents != 17500 || row.TransactionID != tx.ID || row.ContactID != contact {
		t.Fatalf("%+v %v", row, err)
	}
	before := countKind(t, f, "payment_error_log")
	other := p
	other.ModuleID = "other"
	for _, who := range []domain.Principal{other, client, f.staff} {
		if _, err := f.svc.IntakePayment(f.ctx, who, row.ID); err == nil {
			t.Fatal("foreign receipt readable")
		}
		if err := f.svc.ReportIntakeWriteFailure(f.ctx, who, row.ID, "forged"); err == nil {
			t.Fatal("foreign failure report accepted")
		}
	}
	if countKind(t, f, "payment_error_log") != before {
		t.Fatal("unauthorized report logged a missed charge")
	}
	err = f.svc.ReportIntakeWriteFailure(context.Background(), p, row.ID, "intake conversion failed")
	var charged *PaymentError
	if !errors.As(err, &charged) || charged.TransactionID != tx.ID || charged.HTTPStatus != 500 {
		t.Fatal(err)
	}
	if countKind(t, f, "payment_error_log") != before+1 {
		t.Fatal("module failure not logged")
	}
}

// A charge taken before a matter exists leaves the matter line out of the email.
func TestPreMatterMissedChargeEmailHasNoMatterLine(t *testing.T) {
	f, _, _, _, contact, _ := pmsFixture(t)
	adminRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
		return []domain.User{{Active: true, Meta: domain.Meta{ID: f.admin.UserID}, Email: "admin@example.test", Roles: adminRoles}}, nil
	}
	for _, c := range []struct {
		contact   domain.ID
		reference string
	}{{contact, "intake-7"}, {"", "intake-8"}, {contact, ""}} {
		f.mail.sent = nil
		if err := f.svc.missedChargeEmailReference(f.ctx, c.contact, "", c.reference, 17500, DestOperating, "tx-1"); err != nil {
			t.Fatal(err)
		}
		text := f.mail.sent[0].Text
		if strings.Contains(text, "Matter:") || strings.Contains(text, "()") || !strings.Contains(text, "$175.00") {
			t.Fatalf("pre-matter email: %s", text)
		}
		if c.reference != "" && !strings.Contains(text, "Intake reference: "+c.reference) {
			t.Fatalf("missing reference: %s", text)
		}
	}
}
