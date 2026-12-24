package billing

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// payPage drives one payment's page.
type payPage struct {
	*api
	id domain.ID
}

func (p payPage) path() string { return "/billing/payments/" + string(p.id) }

// send posts one of the page's forms and returns its error and notice.
func (p payPage) send(who domain.Principal, action, key string, v url.Values) (problem, notice string) {
	p.f.t.Helper()
	form := url.Values{"idempotency_key": {key}}
	for k, vs := range v {
		form[k] = vs
	}
	code, loc := p.form(who, p.path()+"/"+action, form, true)
	u, err := url.Parse(loc)
	if code != http.StatusSeeOther || err != nil || u.Path != p.path() {
		p.f.t.Fatalf("%s: %d %s", action, code, loc)
	}
	return u.Query().Get("error"), u.Query().Get("notice")
}

func (p payPage) html(who domain.Principal) string {
	p.f.t.Helper()
	code, body := p.page(who, p.path())
	if code != http.StatusOK {
		p.f.t.Fatalf("payment page: %d %s", code, body)
	}
	return body
}

func (f *fx) paid(id domain.ID) domain.Cents {
	f.t.Helper()
	inv, err := f.svc.Invoice(f.ctx, f.attorney, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return inv.AmountPaidCents
}

// Refunds and a reversal from the payment page keep the invoice right to the cent, and a
// form sent twice makes one change.
func TestPaymentPageRefundAndReverse(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("Payment page", billingHourly, 0, 250_00)
	f.logTime(f.attorney, m.ID, "2026-06-01", 20, nil) // 500.00
	inv := f.sent(m.ID)
	pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: client, MatterID: m.ID, AmountCents: 500_00,
		Destination: DestOperating, Method: "check", ReferenceNumber: "r-1", InvoiceID: inv.ID})
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(t, f)
	pg := payPage{a, pay.ID}
	page := pg.html(f.attorney)
	for _, want := range []string{"Cora Client Payment page", inv.Number, `name="amount" value="500.00"`, `action="` + pg.path() + `/reverse"`, `name="idempotency_key"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, `name="effective_on"`) {
		t.Fatal("a payment with no trust entry asks for a trust entry date")
	}
	for _, path := range []string{"/billing/payments", "/billing/invoices/" + string(inv.ID)} {
		if _, list := a.page(f.attorney, path); !strings.Contains(list, `href="`+pg.path()+`"`) {
			t.Fatalf("%s doesn't link to the payment", path)
		}
	}
	// The accountant reads the page and gets no forms.
	if read := pg.html(f.accountant); strings.Contains(read, `action="`+pg.path()) {
		t.Fatalf("the accountant sees a form:\n%s", read)
	}
	if e, _ := pg.send(f.accountant, "refund", "k-acct", url.Values{"amount": {"1.00"}, "reason": {"x"}, "status": {"completed"}}); e == "" {
		t.Fatal("the accountant refunded a payment")
	}

	// 200.00 back, sent twice.
	refund := url.Values{"amount": {"200.00"}, "reason": {"Overpaid"}, "status": {"completed"}}
	for i := range 2 {
		if e, n := pg.send(f.attorney, "refund", "k-1", refund); e != "" || i == 1 && !strings.Contains(n, "Already saved") {
			t.Fatalf("refund %d: %q %q", i, e, n)
		}
	}
	rows, _ := f.svc.ListPaymentRefunds(f.ctx, f.attorney, pay.ID)
	if len(rows) != 1 || f.paid(inv.ID) != 300_00 {
		t.Fatalf("%d refunds, %s paid", len(rows), f.paid(inv.ID))
	}
	// The same key with another amount is not taken for a repeat.
	if e, _ := pg.send(f.attorney, "refund", "k-1", url.Values{"amount": {"5.00"}, "reason": {"Overpaid"}, "status": {"completed"}}); !strings.Contains(e, "other details") {
		t.Fatalf("a changed form: %q", e)
	}
	if e, _ := pg.send(f.attorney, "refund", "k-2", url.Values{"amount": {"300.01"}, "reason": {"Too much"}, "status": {"completed"}}); e == "" {
		t.Fatal("refunded more than is left")
	}
	// A refused form can be corrected and sent again.
	if e, _ := pg.send(f.attorney, "refund", "k-2", url.Values{"amount": {"50.00"}, "reason": {"Hold"}, "status": {"pending"}}); e != "" {
		t.Fatal(e)
	}
	page = pg.html(f.attorney)
	if !strings.Contains(page, `name="amount" value="250.00"`) || !strings.Contains(page, `data-panel="refunds"`) {
		t.Fatalf("a pending refund isn't counted:\n%s", page)
	}
	rows, _ = f.svc.ListPaymentRefunds(f.ctx, f.attorney, pay.ID)
	var pending domain.ID
	for _, r := range rows {
		if r.Pending() {
			pending = r.ID
		}
	}
	if e, _ := pg.send(f.attorney, "refunds/"+string(pending)+"/status", "k-3", url.Values{"status": {"completed"}, "reference_number": {"wire 7"}}); e != "" || f.paid(inv.ID) != 250_00 {
		t.Fatalf("finish the refund: %q, %s paid", e, f.paid(inv.ID))
	}

	// Reversing gives the invoice back only what wasn't refunded, once.
	if e, _ := pg.send(f.attorney, "reverse", "k-4", url.Values{"reason": {" "}}); e == "" {
		t.Fatal("reversed with no reason")
	}
	for range 2 {
		if e, _ := pg.send(f.attorney, "reverse", "k-4", url.Values{"reason": {"Bounced"}}); e != "" {
			t.Fatal(e)
		}
	}
	if f.paid(inv.ID) != noCents {
		t.Fatalf("%s still paid", f.paid(inv.ID))
	}
	page = pg.html(f.attorney)
	if !strings.Contains(page, "Bounced") || !strings.Contains(page, "2026-06-15") || strings.Contains(page, `action="`+pg.path()+`/reverse"`) || strings.Contains(page, `action="`+pg.path()+`/refund"`) {
		t.Fatalf("reversed payment page:\n%s", page)
	}
}

// The API returns when, why and by which trust entry a payment was reversed, and null for a
// payment that isn't.
func TestPaymentAPIReversalFields(t *testing.T) {
	f := newFx(t)
	a, c := newAPI(t, f), loadContract(t)
	m, client := f.matter("Reversal fields", billingHourly, 0, 0)
	pay := f.deposit(m.ID, client, 100_00)
	path := "/api/v1/payments/" + string(pay.ID)
	_, body, _ := a.do(f.attorney, "GET", path, nil)
	got := decodeMap(t, body)
	c.check(t, "Payment", got)
	for _, k := range []string{"reversed_at", "reverse_reason", "reversal_entry_id"} {
		if v, ok := got[k]; !ok || v != nil {
			t.Fatalf("%s before the reversal: %v %v", k, v, ok)
		}
	}
	if code, body, _ := a.do(f.attorney, "POST", path+"/reverse", map[string]any{"reason": "Bounced"}); code != http.StatusOK {
		t.Fatalf("reverse: %d %s", code, body)
	}
	_, body, _ = a.do(f.attorney, "GET", path, nil)
	got = decodeMap(t, body)
	c.check(t, "Payment", got)
	reversals, _ := f.trust.Reversals(f.ctx)
	if got["reversed_at"] != "2026-06-15T15:00:00Z" || got["reverse_reason"] != "Bounced" || got["reversal_entry_id"] != string(reversals[pay.TrustEntryID]) {
		t.Fatalf("reversed payment %v", got)
	}
}

// A trust payment's refund and reversal post to the ledger once each. A refund of a check
// needs the refund check's number.
func TestTrustPaymentPage(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("Trust page", billingHourly, 0, 0)
	pay := f.deposit(m.ID, client, 100_00)
	pg := payPage{newAPI(t, f), pay.ID}
	page := pg.html(f.attorney)
	if !strings.Contains(page, "Refund check number") || !strings.Contains(page, `name="effective_on"`) || !strings.Contains(page, string(pay.TrustEntryID)) {
		t.Fatalf("trust payment page:\n%s", page)
	}
	refund := url.Values{"amount": {"40.00"}, "reason": {"Overpaid"}, "status": {"completed"}}
	if e, _ := pg.send(f.attorney, "refund", "k-1", refund); !strings.Contains(e, "check number") || f.trust.balance(f.ctx, m.ID, client) != 100_00 {
		t.Fatalf("refund with no check number: %q", e)
	}
	refund.Set("reference_number", "2001")
	for range 2 {
		if e, _ := pg.send(f.attorney, "refund", "k-1", refund); e != "" {
			t.Fatal(e)
		}
	}
	if b := f.trust.balance(f.ctx, m.ID, client); b != 60_00 {
		t.Fatalf("trust balance %s after a 40.00 refund", b)
	}
	other := f.deposit(m.ID, client, 25_00)
	pg.id = other.ID
	for range 2 {
		if e, _ := pg.send(f.attorney, "reverse", "k-2", url.Values{"reason": {"Bounced"}}); e != "" {
			t.Fatal(e)
		}
	}
	if b := f.trust.balance(f.ctx, m.ID, client); b != 60_00 {
		t.Fatalf("trust balance %s after the reversal", b)
	}
	// Billing names the owner of a completed payment's entry and a completed refund's, and
	// not of a reversed payment's.
	refunds, _ := f.svc.ListPaymentRefunds(f.ctx, f.attorney, pay.ID)
	owners, err := f.svc.PaymentForTrustEntry(f.ctx, pay.TrustEntryID, refunds[0].TrustEntryID, other.TrustEntryID, f.id(), "")
	if err != nil || len(owners) != 2 || owners[pay.TrustEntryID] != (trust.EntryOwner{PaymentID: pay.ID}) ||
		owners[refunds[0].TrustEntryID] != (trust.EntryOwner{PaymentID: pay.ID, Refund: true}) {
		t.Fatalf("owners %+v %v", owners, err)
	}
}

// A pending payment is finished from its page.
func TestFinishPendingPayment(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("Pending page", billingHourly, 0, 0)
	a := newAPI(t, f)
	for _, status := range []string{PayCompleted, PayFailed} {
		pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: client, MatterID: m.ID, AmountCents: 10_00,
			Destination: DestTrust, TrustAccountID: f.account, Method: "ach", Status: PayPending})
		if err != nil {
			t.Fatal(err)
		}
		pg := payPage{a, pay.ID}
		if page := pg.html(f.staff); strings.Count(page, `action="`+pg.path()+`/status"`) != 2 || strings.Contains(page, `action="`+pg.path()+`/refund"`) {
			t.Fatalf("pending payment page:\n%s", page)
		}
		if e, _ := pg.send(f.staff, "status", "k", url.Values{"status": {status}}); e != "" {
			t.Fatal(e)
		}
		if got, _ := f.svc.Payment(f.ctx, f.staff, pay.ID); got.Status != status {
			t.Fatalf("status %s, want %s", got.Status, status)
		}
		if page := pg.html(f.staff); strings.Contains(page, `action="`+pg.path()+`/status"`) {
			t.Fatalf("a %s payment still offers to finish", status)
		}
	}
	if b := f.trust.balance(f.ctx, m.ID, client); b != 10_00 {
		t.Fatalf("trust balance %s", b)
	}
}

// A LawPay payment points to LawPay's console in place of the buttons.
func TestLawPayPaymentPage(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("LawPay page", billingHourly, 0, 0)
	pay := Payment{ReceivedOn: "2026-06-01"}
	pay.Payment = domain.Payment{Meta: domain.Meta{ID: f.id()}, ContactID: client, MatterID: m.ID, AmountCents: 10_00,
		Destination: DestOperating, Method: "card", Status: PayCompleted, Source: BuiltinLawPay}
	if err := f.st.Put(f.ctx, kindPayment, string(pay.ID), pay); err != nil {
		t.Fatal(err)
	}
	pg := payPage{newAPI(t, f), pay.ID}
	if page := pg.html(f.admin); !strings.Contains(page, "Handle LawPay refunds in the LawPay console") || strings.Contains(page, `action="`+pg.path()) {
		t.Fatalf("LawPay payment page:\n%s", page)
	}
	// Billing can't reverse a LawPay deposit, so the trust ledger still does, and it isn't
	// listed as one to finish here.
	dep := pay
	dep.ID, dep.Destination, dep.TrustEntryID = f.id(), DestTrust, f.deposit(m.ID, client, 10_00).TrustEntryID
	if err := f.st.Put(f.ctx, kindPayment, string(dep.ID), dep); err != nil {
		t.Fatal(err)
	}
	if _, err := f.trust.Reverse(f.ctx, f.admin, dep.TrustEntryID, "returned by the bank"); err != nil {
		t.Fatal(err)
	}
	if split, err := f.svc.splitAmong(f.ctx, []Payment{dep}); err != nil || len(split) != 0 {
		t.Fatalf("split %+v %v", split, err)
	}
	if !dep.reversedInTrust() || !(Payment{MatterFee: true}).reversedInTrust() || (Payment{}).reversedInTrust() {
		t.Fatal("only flat fees and LawPay deposits are reversed in trust")
	}
}

// A payment whose trust entry was reversed in trust, from before that was refused, is named
// on the Payments list. Reverse reopens the invoice and posts no second trust entry.
func TestSplitPaymentFinishes(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("Split", billingHourly, 0, 250_00)
	f.logTime(f.attorney, m.ID, "2026-06-01", 4, nil) // 100.00
	inv := f.sent(m.ID)
	f.deposit(m.ID, client, 100_00)
	pay, _, err := f.svc.ApplyTrust(f.ctx, f.attorney, inv.ID, client, f.account, 100_00)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(t, f)
	pg := payPage{a, pay.ID}
	if _, list := a.page(f.attorney, "/billing/payments"); strings.Contains(list, "Open each one") {
		t.Fatal("a notice with nothing to finish")
	}
	posted, err := f.trust.Reverse(f.ctx, f.attorney, pay.TrustEntryID, "trust side")
	if err != nil {
		t.Fatal(err)
	}
	_, list := a.page(f.attorney, "/billing/payments")
	if notice := strings.Index(list, "Open each one"); notice < 0 || !strings.Contains(list[notice:strings.Index(list, "</ul>")], `href="`+pg.path()+`"`) {
		t.Fatalf("the Payments list doesn't name the payment:\n%s", list)
	}
	page := pg.html(f.attorney)
	if !strings.Contains(page, "already reversed in the trust ledger") || strings.Contains(page, `action="`+pg.path()+`/refund"`) || strings.Contains(page, `name="effective_on"`) {
		t.Fatalf("split payment page:\n%s", page)
	}
	entries := len(f.trust.entries(f.ctx))
	if e, _ := pg.send(f.attorney, "reverse", "k", url.Values{"reason": {"Finish it"}}); e != "" {
		t.Fatal(e)
	}
	got, _ := f.svc.Payment(f.ctx, f.attorney, pay.ID)
	if got.Status != PayReversed || got.ReversalEntry != posted.EntryID || len(f.trust.entries(f.ctx)) != entries || f.paid(inv.ID) != noCents {
		t.Fatalf("finished payment %+v, %d entries, %s paid", got, len(f.trust.entries(f.ctx)), f.paid(inv.ID))
	}
	if _, list := a.page(f.attorney, "/billing/payments"); strings.Contains(list, "Open each one") {
		t.Fatal("the notice stayed")
	}
}

// A pending refund of a trust deposit can't be completed once the deposit is reversed, by
// the payment's Reverse or in the trust ledger: the refund would take the money out of
// trust a second time and leave the client below zero. The page offers only Failed.
func TestPendingTrustRefundAfterReversal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reverse func(f *fx, pay Payment) error
	}{
		{"payment reversed", func(f *fx, pay Payment) error {
			_, err := f.svc.ReversePayment(f.ctx, f.attorney, pay.ID, "Bounced")
			return err
		}},
		{"entry reversed in the trust ledger", func(f *fx, pay Payment) error {
			_, err := f.trust.Reverse(f.ctx, f.attorney, pay.TrustEntryID, "trust side")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFx(t)
			m, client := f.matter("Refund after reversal", billingHourly, 0, 0)
			pay := f.deposit(m.ID, client, 100_00)
			pending, err := f.svc.CreatePaymentRefund(f.ctx, f.attorney, pay.ID, RefundInput{AmountCents: 40_00, Reason: "Overpaid"})
			if err != nil || !pending.Pending() {
				t.Fatalf("pending refund %+v %v", pending, err)
			}
			pg := payPage{newAPI(t, f), pay.ID}
			finish := `action="` + pg.path() + `/refunds/` + string(pending.ID) + `/status"`
			if page := pg.html(f.attorney); strings.Count(page, finish) != 2 {
				t.Fatalf("before the reversal the refund has Completed and Failed:\n%s", page)
			}
			if err := tc.reverse(f, pay); err != nil {
				t.Fatal(err)
			}
			entries := len(f.trust.entries(f.ctx))
			done := RefundStatusInput{Status: RefundCompleted, ReferenceNumber: "2001"}
			err = mustErr(f.svc.SetPaymentRefundStatus(f.ctx, f.attorney, pay.ID, pending.ID, done, ""))
			wantCode(t, err, domain.CodeConflict)
			if !strings.Contains(err.Error(), RefundAfterReversal) {
				t.Fatalf("refusal: %v", err)
			}
			if b := f.trust.balance(f.ctx, m.ID, client); b != noCents || len(f.trust.entries(f.ctx)) != entries {
				t.Fatalf("a refused refund posted to trust: balance %s", b)
			}
			page := pg.html(f.attorney)
			if strings.Count(page, finish) != 1 || strings.Contains(page, `name="reference_number"`) {
				t.Fatalf("the page still offers Completed:\n%s", page)
			}
			status := "refunds/" + string(pending.ID) + "/status"
			if e, _ := pg.send(f.attorney, status, "k-1", url.Values{"status": {"completed"}, "reference_number": {"2001"}}); e != RefundAfterReversal {
				t.Fatalf("the page's refusal: %q", e)
			}
			if e, _ := pg.send(f.attorney, status, "k-2", url.Values{"status": {"failed"}}); e != "" {
				t.Fatal(e)
			}
			rows, err := f.svc.ListPaymentRefunds(f.ctx, f.attorney, pay.ID)
			if err != nil || len(rows) != 1 || rows[0].Status != RefundFailed || f.trust.balance(f.ctx, m.ID, client) != noCents {
				t.Fatalf("failed refund %+v %v", rows, err)
			}
		})
	}
}
