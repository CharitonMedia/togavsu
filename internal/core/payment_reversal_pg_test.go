package core

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// A payment's trust entry, and a refund's, can't be reversed from the trust side: neither
// ledger changes, and both answers point to the payment. The payment page reverses the pair
// together. A plain deposit and a flat fee application still reverse in trust.
func TestTrustSideReversalOfPaymentEntries(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Estate of Tamsin", "tamsin@client.example", nil)
	pay := func(cents int64) (id, entry string) {
		t.Helper()
		r := f.atty.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": clientID, "matter_id": matter,
			"amount_cents": cents, "destination": "trust", "trust_account_id": f.account, "method": "ach"})
		return str(t, r.json, "id"), str(t, r.json, "trust_entry_id")
	}
	payID, entry := pay(100_00)
	refund := f.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{"amount_cents": 30_00, "reason": "Overpaid", "status": "completed"})
	refundEntry := str(t, refund.json, "trust_entry_id")
	rows := func() int { return f.count(`SELECT count(*) FROM trust_ledger WHERE matter_id = $1`, matter) }
	balance := func() int {
		return f.count(`SELECT COALESCE(SUM(amount_cents), 0) FROM trust_ledger WHERE matter_id = $1`, matter)
	}
	f.atty.must(http.StatusOK, "GET", "/billing/payments", nil) // sets the forms' CSRF cookie
	form := func(path string, v url.Values) resp {
		t.Helper()
		v.Set("csrf", csrfFrom(t, f.atty))
		return f.atty.do("POST", path, v, "X-CSRF-Token", "")
	}
	trustForm := func(id string) string {
		t.Helper()
		r := form("/trust/ledger/"+id+"/reverse", url.Values{"reason": {"Wrong side"}})
		u, err := url.Parse(r.loc)
		if r.code != http.StatusSeeOther || err != nil {
			t.Fatalf("trust reverse form: %d %s", r.code, r.body)
		}
		if u.Query().Get("error") != "" && u.Query().Get("payment") != payID {
			t.Fatalf("a refusal doesn't point to the payment: %s", r.loc)
		}
		return u.Query().Get("error")
	}
	before := rows()
	for id, want := range map[string]string{entry: "This entry belongs to a payment. Reverse the payment instead.",
		refundEntry: "This entry belongs to a refund and can't be reversed by itself."} {
		r := f.atty.do("POST", "/api/v1/trust-ledger/"+id+"/reversals", map[string]any{"reason": "Wrong side"})
		if r.code != http.StatusConflict || !strings.Contains(r.body, want) || str(t, r.json, "details", "payment_id") != payID {
			t.Fatalf("API reversal: %d %s", r.code, r.body)
		}
		if got := trustForm(id); got != want {
			t.Fatalf("trust page reversal: %q", got)
		}
		// Someone who can't reverse entries doesn't learn which payment owns one.
		if r := f.acct.do("POST", "/api/v1/trust-ledger/"+id+"/reversals", map[string]any{"reason": "x"}); r.code != http.StatusForbidden || strings.Contains(r.body, payID) {
			t.Fatalf("accountant reversal: %d %s", r.code, r.body)
		}
	}
	if rows() != before || balance() != 70_00 || str(t, f.atty.must(http.StatusOK, "GET", "/api/v1/payments/"+payID, nil).json, "status") != "completed" {
		t.Fatalf("a refused reversal changed something: %d rows, balance %d", rows(), balance())
	}
	for _, path := range []string{"/trust/ledger", "/trust/matters/" + matter} {
		page := f.atty.must(http.StatusOK, "GET", path, nil).body
		if n := strings.Count(page, `<a href="/billing/payments/`+payID+`">Open payment</a>`); n != 2 || strings.Contains(page, "/trust/ledger/"+entry+"/reverse") {
			t.Fatalf("%s: %d Open payment links", path, n)
		}
	}

	// Reversing from the payment page posts one trust entry and marks the payment.
	second, _ := pay(45_00)
	page := "/billing/payments/" + second
	for range 2 {
		if r := form(page+"/reverse", url.Values{"reason": {"Bounced"}, "idempotency_key": {"synthetic-reverse"}}); r.code != http.StatusSeeOther || strings.Contains(r.loc, "error=") {
			t.Fatalf("reverse on the payment page: %d %s", r.code, r.loc)
		}
	}
	if rows() != before+2 || balance() != 70_00 || str(t, f.atty.must(http.StatusOK, "GET", "/api/v1/payments/"+second, nil).json, "status") != "reversed" {
		t.Fatalf("after the page reversal: %d rows, balance %d", rows(), balance())
	}

	// A plain deposit has no payment, so trust reverses it.
	if e := trustForm(f.post(f.atty, matter, clientID, "deposit", 5_00)); e != "" {
		t.Fatal(e)
	}
	// So does a flat fee application, and billing follows it.
	flat, flatClient := f.matter("Will of Umber", "umber@client.example", map[string]any{"billing_type": "flat", "flat_fee_cents": 200_00})
	f.post(f.atty, flat, flatClient, "deposit", 200_00)
	f.atty.must(http.StatusOK, "POST", "/api/v1/billing/flat-fees/"+flat+"/apply", map[string]any{"client_id": flatClient, "trust_account_id": f.account, "amount_cents": 200_00})
	fee := items(t, f.atty.must(http.StatusOK, "GET", "/api/v1/payments?matter_id="+flat, nil))[0]
	f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+str(t, fee, "trust_entry_id")+"/reversals", map[string]any{"reason": "Fee taken early"})
	if s := str(t, f.atty.must(http.StatusOK, "GET", "/api/v1/payments/"+str(t, fee, "id"), nil).json, "status"); s != "reversed" {
		t.Fatalf("the fee payment is %s", s)
	}

	// While the lookup fails, trust reverses nothing.
	f.app.Trust.EntryOwners = func(context.Context, ...domain.ID) (map[domain.ID]trust.EntryOwner, error) {
		return nil, context.DeadlineExceeded
	}
	n := rows()
	if r := f.atty.do("POST", "/api/v1/trust-ledger/"+f.post(f.atty, matter, clientID, "deposit", 1_00)+"/reversals", map[string]any{"reason": "x"}); r.code != http.StatusInternalServerError || rows() != n+1 {
		t.Fatalf("a failed lookup: %d %s", r.code, r.body)
	}
}
