//go:build demo

package billing

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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
	for k, v := range map[string]string{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "15000", "lawpay.emergency_fee_cents": "40000"} {
		if err := mem.Put(f.ctx, k, v, f.now, f.admin.UserID); err != nil {
			t.Fatal(err)
		}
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

// A receipt form larger than the demo cap is refused while it is read, even when an
// Admin has raised files.max_upload_bytes, so it never fills the demo's temp disk.
func TestPublicDemoReceiptFormCapped(t *testing.T) {
	f := newFx(t)
	mem := settings.NewMemory()
	if err := mem.Put(f.ctx, "files.max_upload_bytes", "1099511627776", f.now, f.admin.UserID); err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(mem, quiet{})
	if err != nil {
		t.Fatal(err)
	}
	f.svc.d.Settings = reg
	h := &Handler{Svc: f.svc}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("receipt", "huge.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(bytes.Repeat([]byte("x"), 12<<20)); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/billing/expenses/x/receipt", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	err = h.parseForm(httptest.NewRecorder(), req)
	var apiErr *domain.APIError
	if !errors.As(err, &apiErr) || apiErr.Field != "receipt" {
		t.Fatalf("oversized receipt form not refused: %v", err)
	}
}
