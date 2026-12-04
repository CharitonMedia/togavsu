//go:build demo

package billing

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestPublicDemoPaymentNoGateway(t *testing.T) {
	f := newFx(t)
	m, contact := f.matter("Fictional demo", "hourly", 0, 0)
	matter := m.ID
	client := f.clientUser(contact)
	f.svc.lawpay = LawPayDeps{SigningKey: []byte("synthetic-signing-key"), TrustAccount: func(context.Context, domain.ID) error { return nil }}
	mem := settings.NewMemory()
	if err := mem.Put(f.ctx, "lawpay.core_trust_account", string(f.account), f.now, f.admin.UserID); err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(mem, quiet{})
	if err != nil {
		t.Fatal(err)
	}
	f.svc.d.Settings = reg
	f.svc.lawpay.Gateway = func(string, string) adapters.LawPay { t.Fatal("constructed real gateway"); return nil }
	init := pmsInit(t, f, client, matter)
	amount := domain.Cents(3000)
	result, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: "demo-card", SessionToken: init.SessionToken, AmountCents: &amount}, "")
	if err != nil || !strings.HasPrefix(result.TransactionID, "demo-charge-") {
		t.Fatalf("%+v %v", result, err)
	}
	if countKind(t, f, kindPayment) != 1 || countKind(t, f, "fake_trust") != 1 {
		t.Fatal("payment and trust not recorded normally")
	}
	f.now = f.now.Add(1)
	tx, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, "demo-card", "standard_consultation")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RecordConsultPayment(f.ctx, f.staff, contact, matter, "standard_consultation", tx); err != nil {
		t.Fatal(err)
	}
	pay, err := f.svc.NoGoConsultPayment(f.ctx, matter)
	if err != nil || pay == nil {
		t.Fatal(pay, err)
	}
	id, err := f.svc.RefundNoGoConsult(context.Background(), *pay)
	if err != nil || !strings.HasPrefix(id, "demo-refund-") {
		t.Fatal(id, err)
	}
}
