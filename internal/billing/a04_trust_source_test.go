package billing

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func fundAccounts(f *fx, first, second TrustAccount) {
	f.link = accountsTrust{fakeTrust: f.trust, list: []TrustAccount{first, second}}
	f.newService(nil)
}

func depositOn(f *fx, matter, client, account domain.ID, amount domain.Cents) Payment {
	f.t.Helper()
	pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: client, MatterID: matter, AmountCents: amount,
		Destination: DestTrust, TrustAccountID: account, Method: "check", ReferenceNumber: "1001"})
	if err != nil {
		f.t.Fatal(err)
	}
	return pay
}

func TestCollectionsShowsAccountMatterAndAvailableFunds(t *testing.T) {
	f := newFx(t)
	main := TrustAccount{ID: f.account, Name: "Main trust", LastFour: "1111"}
	spare := TrustAccount{ID: f.id(), Name: "Second trust", LastFour: "2222"}
	fundAccounts(f, main, spare)
	m, client := f.matter("Two accounts", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 20, nil) // 500.00
	inv := f.sent(m.ID)

	col, err := f.svc.CollectionsFor(f.ctx, f.attorney, inv)
	if err != nil || !col.Show || len(col.Funded) != 0 || col.NeedChoice() {
		t.Fatalf("no eligible account: %v %+v", err, col)
	}

	depositOn(f, m.ID, client, f.account, 200_00)
	col, err = f.svc.CollectionsFor(f.ctx, f.attorney, inv)
	if err != nil || len(col.Funded) != 1 || col.NeedChoice() || col.DefaultAcct != f.account || col.Suggested != 200_00 {
		t.Fatalf("single eligible: %v %+v", err, col)
	}
	got := col.Funded[0]
	if got.AccountID != f.account || got.AccountLabel != "Main trust ****1111" || got.MatterLabel == "" || got.BalanceCents != 200_00 || got.ClientName == "" {
		t.Fatalf("single source: %+v", got)
	}

	depositOn(f, m.ID, client, spare.ID, 75_00)
	col, err = f.svc.CollectionsFor(f.ctx, f.attorney, inv)
	if err != nil || len(col.Funded) != 2 || !col.NeedChoice() || !col.DefaultClient.IsZero() || !col.DefaultAcct.IsZero() {
		t.Fatalf("ambiguous accounts must require a choice: %v %+v", err, col)
	}
	labels := map[domain.ID]string{}
	for _, src := range col.Funded {
		labels[src.AccountID] = src.AccountLabel
		if src.MatterLabel != col.MatterLabel || src.ClientName == "" || src.BalanceCents <= 0 {
			t.Fatalf("funded source missing label, matter or funds: %+v", src)
		}
	}
	if labels[f.account] != "Main trust ****1111" || labels[spare.ID] != "Second trust ****2222" {
		t.Fatalf("account labels: %v", labels)
	}
}

func TestApplyTrustKeepsTheNamedAccount(t *testing.T) {
	f := newFx(t)
	spare := f.id()
	fundAccounts(f, TrustAccount{ID: f.account, Name: "Main trust", LastFour: "1111"}, TrustAccount{ID: spare, Name: "Second trust", LastFour: "2222"})
	m, client := f.matter("Named account", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 20, nil)
	inv := f.sent(m.ID)
	depositOn(f, m.ID, client, f.account, 200_00)
	depositOn(f, m.ID, client, spare, 80_00)

	pay, _, err := f.svc.ApplyTrust(f.ctx, f.attorney, inv.ID, client, spare, 50_00)
	if err != nil {
		t.Fatal(err)
	}
	if pay.TrustAccountID != spare {
		t.Fatalf("payment drew from %s, want %s", pay.TrustAccountID, spare)
	}
	if f.trust.held(f.ctx, m.ID, client, spare) != 30_00 {
		t.Fatalf("selected account left %s", f.trust.held(f.ctx, m.ID, client, spare))
	}
	if f.trust.held(f.ctx, m.ID, client, f.account) != 200_00 {
		t.Fatal("untouched account changed")
	}
	after, _ := f.svc.invoice(f.ctx, inv.ID)
	if after.AmountPaidCents != 50_00 || after.BalanceDueCents != 450_00 {
		t.Fatalf("invoice: %+v", after.Invoice)
	}

	wantCode(t, mustErr2(f.svc.ApplyTrust(f.ctx, f.attorney, inv.ID, client, spare, 30_01)), domain.CodeConflict)
	if f.trust.held(f.ctx, m.ID, client, f.account) != 200_00 || f.trust.held(f.ctx, m.ID, client, spare) != 30_00 {
		t.Fatal("a refused apply switched or spent another account")
	}
}

func TestInvoiceTrustSourceScreens(t *testing.T) {
	f := newFx(t)
	spare := TrustAccount{ID: f.id(), Name: "Second trust", LastFour: "2222"}
	fundAccounts(f, TrustAccount{ID: f.account, Name: "Main trust", LastFour: "1111"}, spare)
	a := newAPI(t, f)
	m, client := f.matter("Screen accounts", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 20, nil)
	inv := f.sent(m.ID)
	path := "/billing/invoices/" + string(inv.ID)

	code, body := a.page(f.attorney, path)
	if code != 200 || !strings.Contains(body, "No client on this matter holds trust funds.") {
		t.Fatalf("no eligible account page: %d\n%s", code, body)
	}

	depositOn(f, m.ID, client, f.account, 200_00)
	_, body = a.page(f.attorney, path)
	if !strings.Contains(body, "Main trust ****1111") || !strings.Contains(body, "200.00 available") || strings.Contains(body, "Choose a funding account") {
		t.Fatalf("single eligible account page:\n%s", body)
	}
	if !strings.Contains(body, `value="`+string(client)+`|`+string(f.account)+`"`) || !strings.Contains(body, "selected") {
		t.Fatal("the only eligible account must be named and selected")
	}

	depositOn(f, m.ID, client, spare.ID, 75_00)
	_, body = a.page(f.attorney, path)
	if !strings.Contains(body, "Choose a funding account") || !strings.Contains(body, "Main trust ****1111") || !strings.Contains(body, "Second trust ****2222") ||
		!strings.Contains(body, "75.00 available") || !strings.Contains(body, "Screen accounts") {
		t.Fatalf("ambiguous account page:\n%s", body)
	}
	funds := body[strings.Index(body, `name="funds"`):]
	funds = funds[:strings.Index(funds, "</select>")]
	if strings.Contains(funds, "selected") {
		t.Fatal("ambiguous accounts must not preselect a funding account")
	}

	code, loc := a.form(f.attorney, path+"/apply-trust", url.Values{"amount": {"50.00"}}, true)
	if code != 303 || !strings.Contains(errOf(loc), "Choose a funding account") {
		t.Fatalf("apply without a choice: %d %s", code, loc)
	}
	if f.trust.held(f.ctx, m.ID, client, f.account) != 200_00 || f.trust.held(f.ctx, m.ID, client, spare.ID) != 75_00 {
		t.Fatal("a missing choice wrote trust rows")
	}

	code, loc = a.form(f.attorney, path+"/apply-trust", url.Values{"funds": {string(client) + "|" + string(spare.ID)}, "amount": {"50.00"}}, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("apply from the second account: %d %s", code, loc)
	}
	if f.trust.held(f.ctx, m.ID, client, spare.ID) != 25_00 || f.trust.held(f.ctx, m.ID, client, f.account) != 200_00 {
		t.Fatal("apply did not keep the chosen account")
	}

	pays, err := f.svc.Payments(f.ctx, f.attorney, PaymentFilter{InvoiceID: inv.ID})
	if err != nil || len(pays) != 1 || pays[0].TrustAccountID != spare.ID {
		t.Fatalf("invoice payments: %v %+v", err, pays)
	}
	_, body = a.page(f.attorney, path)
	if !strings.Contains(body, "Second trust ****2222") {
		t.Fatalf("invoice payment history lost the funding account:\n%s", body)
	}
	_, receipt := a.page(f.attorney, "/billing/payments/"+string(pays[0].ID))
	if !strings.Contains(receipt, "Funding account") || !strings.Contains(receipt, "Second trust ****2222") {
		t.Fatalf("payment receipt lost the funding account:\n%s", receipt)
	}
	_, history := a.page(f.attorney, "/billing/payments")
	if !strings.Contains(history, "Second trust ****2222") {
		t.Fatalf("payments list lost the funding account:\n%s", history)
	}

	code, raw, _ := a.do(f.attorney, http.MethodGet, "/api/v1/payments/"+string(pays[0].ID), nil)
	got := decodeMap(t, raw)
	if code != 200 || got["trust_account_id"] != string(spare.ID) {
		t.Fatalf("API receipt lost the funding account: %d %s", code, raw)
	}
	loadContract(t).check(t, "Payment", got)
}
