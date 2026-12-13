package billing

import (
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A client's invoice payment through a processor goes to operating only when the
// processor's invoice_pay_destination setting says operating. Trust deposits are unchanged.
func TestClientInvoicePaymentFollowsProcessorSetting(t *testing.T) {
	f := newFx(t)
	capture := &grantCapture{settings: map[string]string{}}
	f.svc.SetProcessors(capture)
	restore := overrideSettings(f.svc, settingOverride{"payments.processor": "alternate-pay", "lawpay.core_trust_account": string(f.account)})
	defer restore()

	m, contact := f.matter("Invoice Pay Estate", billingHourly, 0, 250_00)
	f.logTime(f.attorney, m.ID, "2026-06-01", 40, nil) // $1000
	inv := f.sent(m.ID)
	client := f.clientUser(contact)
	in := ProcessorInput{ProcessorModuleID: "alternate-pay", ContactID: contact, MatterID: m.ID,
		AmountCents: inv.BalanceDueCents, Destination: DestOperating, InvoiceID: inv.ID}

	// Default (trust) refuses an invoice payment to operating.
	var api *domain.APIError
	if _, err := f.svc.InitiateProcessorPayment(f.ctx, client, in); !errors.As(err, &api) || api.Code != domain.CodeValidation {
		t.Fatalf("default setting: %v", err)
	}
	capture.settings[invoicePaySetting] = DestTrust
	if _, err := f.svc.InitiateProcessorPayment(f.ctx, client, in); err == nil {
		t.Fatal("trust setting allowed an operating invoice payment")
	}

	capture.settings[invoicePaySetting] = DestOperating
	// A trust deposit still can't name an invoice.
	trustIn := in
	trustIn.Destination, trustIn.TrustAccountID = DestTrust, f.account
	if _, err := f.svc.InitiateProcessorPayment(f.ctx, client, trustIn); err == nil {
		t.Fatal("trust deposit applied to an invoice")
	}
	over := in
	over.AmountCents = inv.BalanceDueCents + 1
	if _, err := f.svc.InitiateProcessorPayment(f.ctx, client, over); err == nil {
		t.Fatal("payment above the balance due was authorized")
	}
	other, _ := f.matter("Other Estate", billingHourly, 0, 250_00)
	f.logTime(f.attorney, other.ID, "2026-06-01", 4, nil)
	otherInv := f.sent(other.ID)
	wrong := in
	wrong.InvoiceID = otherInv.ID
	if _, err := f.svc.InitiateProcessorPayment(f.ctx, client, wrong); !errors.As(err, &api) || api.Code != domain.CodeNotFound {
		t.Fatalf("another matter's invoice: %v", err)
	}

	row, err := f.svc.InitiateProcessorPayment(f.ctx, client, in)
	if err != nil || row.InvoiceID != inv.ID || row.Destination != DestOperating || row.AmountCents != inv.BalanceDueCents {
		t.Fatalf("operating invoice init %+v %v", row, err)
	}
	module := domain.Principal{Source: domain.SourceModule, ModuleID: "alternate-pay"}
	pay, err := f.svc.CreateProcessorPayment(f.ctx, module, capture.creds[len(capture.creds)-1], PaymentInput{ContactID: contact, MatterID: m.ID,
		AmountCents: inv.BalanceDueCents, Destination: DestOperating, InvoiceID: inv.ID, Method: "card", Status: PayCompleted, ReferenceNumber: "inv-charge"})
	if err != nil || pay.InvoiceID != inv.ID || pay.Destination != DestOperating {
		t.Fatalf("operating invoice payment %+v %v", pay, err)
	}
	after, err := f.svc.invoice(f.ctx, inv.ID)
	if err != nil || after.BalanceDueCents != 0 {
		t.Fatalf("invoice balance after payment %d %v", after.BalanceDueCents, err)
	}
	if countKind(t, f, "fake_trust") != 0 {
		t.Fatal("operating invoice payment posted to trust")
	}
}

// On a flat matter the fee is collected from trust, so a client's card payment may cover
// only the invoice's other lines. Initiation refuses what completion would refuse.
func TestClientInvoicePaymentFlatFeeCap(t *testing.T) {
	f := newFx(t)
	capture := &grantCapture{settings: map[string]string{invoicePaySetting: DestOperating}}
	f.svc.SetProcessors(capture)
	restore := overrideSettings(f.svc, settingOverride{"payments.processor": "alternate-pay", "lawpay.core_trust_account": string(f.account)})
	defer restore()

	m, contact := f.matter("Flat Will", billingFlat, 500_00, 0)
	f.expense(m.ID, 40_00, 0)
	inv := f.sent(m.ID)
	if inv.BalanceDueCents != 540_00 {
		t.Fatalf("invoice balance %s", money(inv.BalanceDueCents))
	}
	client := f.clientUser(contact)
	in := ProcessorInput{ProcessorModuleID: "alternate-pay", ContactID: contact, MatterID: m.ID,
		AmountCents: inv.BalanceDueCents, Destination: DestOperating, InvoiceID: inv.ID}

	sent := len(capture.creds)
	var api *domain.APIError
	if _, err := f.svc.InitiateProcessorPayment(f.ctx, client, in); !errors.As(err, &api) || api.Code != domain.CodeValidation ||
		api.Message != "This invoice's flat fee of $500.00 is paid from your trust account, so you can pay up to $40.00 here." {
		t.Fatalf("full balance on a flat fee invoice: %v", err)
	}
	if len(capture.creds) != sent {
		t.Fatal("a refused initiation delivered a grant")
	}

	in.AmountCents = 40_00
	if _, err := f.svc.InitiateProcessorPayment(f.ctx, client, in); err != nil {
		t.Fatalf("initiation for the other lines: %v", err)
	}
	module := domain.Principal{Source: domain.SourceModule, ModuleID: "alternate-pay"}
	pay, err := f.svc.CreateProcessorPayment(f.ctx, module, capture.creds[len(capture.creds)-1], PaymentInput{ContactID: contact, MatterID: m.ID,
		AmountCents: 40_00, Destination: DestOperating, InvoiceID: inv.ID, Method: "card", Status: PayCompleted, ReferenceNumber: "flat-charge"})
	if err != nil || pay.InvoiceID != inv.ID {
		t.Fatalf("payment of the other lines %+v %v", pay, err)
	}
	after, err := f.svc.invoice(f.ctx, inv.ID)
	if err != nil || after.BalanceDueCents != 500_00 {
		t.Fatalf("invoice balance after payment %d %v", after.BalanceDueCents, err)
	}

	// With the other lines paid, nothing is left to pay by card.
	in.AmountCents = 1_00
	if _, err := f.svc.InitiateProcessorPayment(f.ctx, client, in); !errors.As(err, &api) ||
		api.Message != "This invoice's flat fee of $500.00 is paid from your trust account, so there's nothing to pay here." {
		t.Fatalf("payment over the flat fee: %v", err)
	}
}
