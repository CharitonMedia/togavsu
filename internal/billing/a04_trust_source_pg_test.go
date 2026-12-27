package billing

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

func (r *realTrust) heldOn(matter, client, account domain.ID) int64 {
	r.t.Helper()
	bals, _, err := r.svc.balances(r.ctx, matter)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, b := range bals {
		if b.ClientID == client && b.AccountID == account {
			return int64(b.BalanceCents)
		}
	}
	return 0
}

func (r *realTrust) depositOn(matter, client, account domain.ID, amount domain.Cents) {
	r.t.Helper()
	if _, err := r.svc.CreatePayment(r.ctx, r.staff, PaymentInput{ContactID: client, MatterID: matter, AmountCents: amount,
		Destination: DestTrust, TrustAccountID: account, Method: "check", ReferenceNumber: "1001"}); err != nil {
		r.t.Fatal(err)
	}
}

func TestPGInvoiceTrustSourcePaysFromEachAccount(t *testing.T) {
	r := realTrustFx(t)
	second, err := r.tr.CreateAccount(r.ctx, r.admin, trust.AccountInput{Bank: "Synthetic Bank", Name: "Second IOLTA", IOLTA: true, LastFour: "7777"}, "")
	if err != nil {
		t.Fatal(err)
	}

	payFrom := func(account domain.ID, apply domain.Cents, other domain.ID, otherBal int64) {
		t.Helper()
		m, client := r.matter("Pay from "+string(account), "hourly", 0, 0)
		r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil) // 500.00
		inv := r.sent(m.ID)
		r.depositOn(m.ID, client, r.account, 200_00)
		r.depositOn(m.ID, client, second.ID, 80_00)
		pay, _, err := r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, account, apply)
		if err != nil {
			t.Fatal(err)
		}
		if pay.TrustAccountID != account {
			t.Fatalf("payment account %s, want %s", pay.TrustAccountID, account)
		}
		if got := r.heldOn(m.ID, client, other); got != otherBal {
			t.Fatalf("untouched account %s holds %d, want %d", other, got, otherBal)
		}
		after, err := r.svc.invoice(r.ctx, inv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.AmountPaidCents != apply {
			t.Fatalf("invoice paid %d, want %d", after.AmountPaidCents, apply)
		}
		got, err := r.svc.Payment(r.ctx, r.attorney, pay.ID)
		if err != nil || got.TrustAccountID != account {
			t.Fatalf("receipt payment: %v %+v", err, got)
		}
	}

	payFrom(r.account, 50_00, second.ID, 80_00)
	payFrom(second.ID, 40_00, r.account, 200_00)
}

func TestPGInvoiceTrustSourceChoiceStaleAndRetry(t *testing.T) {
	r := realTrustFx(t)
	second, err := r.tr.CreateAccount(r.ctx, r.admin, trust.AccountInput{Bank: "Synthetic Bank", Name: "Second IOLTA", IOLTA: true, LastFour: "7777"}, "")
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(t, r.fx)
	m, client := r.matter("Stale source", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	path := "/billing/invoices/" + string(inv.ID)

	code, body := a.page(r.attorney, path)
	if code != 200 || !strings.Contains(body, "No client on this matter holds trust funds.") {
		t.Fatalf("no eligible: %d", code)
	}

	r.depositOn(m.ID, client, r.account, 200_00)
	_, body = a.page(r.attorney, path)
	if !strings.Contains(body, "IOLTA ****4242") || !strings.Contains(body, "200.00 available") || strings.Contains(body, "Choose a funding account") {
		t.Fatalf("single eligible:\n%s", body)
	}

	r.depositOn(m.ID, client, second.ID, 80_00)
	_, body = a.page(r.attorney, path)
	if !strings.Contains(body, "Choose a funding account") || !strings.Contains(body, "IOLTA ****4242") || !strings.Contains(body, "Second IOLTA ****7777") ||
		!strings.Contains(body, "80.00 available") {
		t.Fatalf("ambiguous:\n%s", body)
	}
	funds := body[strings.Index(body, `name="funds"`):]
	funds = funds[:strings.Index(funds, "</select>")]
	if strings.Contains(funds, "selected") {
		t.Fatalf("ambiguous:\n%s", body)
	}

	code, loc := a.form(r.attorney, path+"/apply-trust", url.Values{"amount": {"50.00"}}, true)
	if code != 303 || !strings.Contains(errOf(loc), "Choose a funding account") {
		t.Fatalf("missing choice: %d %s", code, loc)
	}

	// Stale: the page showed 200.00 on the first account; a withdrawal leaves 150.00.
	if _, err := r.tr.Post(r.ctx, r.attorney, trust.PostInput{TrustAccountID: r.account, ClientID: client, MatterID: m.ID,
		EntryType: trust.TypeWithdrawal, AmountCents: 50_00, Method: "check", CheckNumber: "2002", Description: "synthetic stale"}, ""); err != nil {
		t.Fatal(err)
	}
	before := r.ledgerRows()
	wantCode(t, mustErr2(r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, r.account, 200_00)), domain.CodeConflict)
	if r.ledgerRows() != before {
		t.Fatal("stale apply wrote a ledger row")
	}
	if r.heldOn(m.ID, client, r.account) != 150_00 || r.heldOn(m.ID, client, second.ID) != 80_00 {
		t.Fatal("stale apply switched accounts or changed balances")
	}
	after, _ := r.svc.invoice(r.ctx, inv.ID)
	if after.AmountPaidCents != 0 {
		t.Fatal("stale apply paid the invoice")
	}

	pay, _, err := r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, r.account, 150_00)
	if err != nil {
		t.Fatal(err)
	}
	if pay.TrustAccountID != r.account || r.heldOn(m.ID, client, second.ID) != 80_00 || r.heldOn(m.ID, client, r.account) != 0 {
		t.Fatal("retry did not keep the named account")
	}
	wantCode(t, mustErr2(r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, r.account, 150_00)), domain.CodeConflict)
	pays, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv.ID})
	if err != nil || len(pays) != 1 || pays[0].ID != pay.ID {
		t.Fatalf("retry payments: %v %+v", err, pays)
	}

	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust",
		map[string]any{"client_id": client, "trust_account_id": second.ID, "amount_cents": 40_00}, "Idempotency-Key", "a04-retry")
	if code != 200 {
		t.Fatalf("second account apply: %d %s", code, raw)
	}
	first := decodeMap(t, raw)
	if first["trust_account_id"] != string(second.ID) {
		t.Fatalf("API payment lost the funding account: %s", raw)
	}
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust",
		map[string]any{"client_id": client, "trust_account_id": second.ID, "amount_cents": 40_00}, "Idempotency-Key", "a04-retry")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" || decodeMap(t, raw)["id"] != first["id"] {
		t.Fatalf("idempotent retry: %d %s %v", code, raw, hdr)
	}
	pays, _ = r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv.ID})
	if len(pays) != 2 {
		t.Fatalf("retry wrote %d payments", len(pays))
	}
	if r.heldOn(m.ID, client, second.ID) != 40_00 || r.heldOn(m.ID, client, r.account) != 0 {
		t.Fatal("retry changed the wrong account")
	}

	_, receipt := a.page(r.attorney, "/billing/payments/"+string(pay.ID))
	if !strings.Contains(receipt, "IOLTA ****4242") {
		t.Fatalf("receipt:\n%s", receipt)
	}
	_, hist := a.page(r.attorney, path)
	if !strings.Contains(hist, "IOLTA ****4242") || !strings.Contains(hist, "Second IOLTA ****7777") {
		t.Fatalf("invoice history:\n%s", hist)
	}
}
