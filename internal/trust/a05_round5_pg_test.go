package trust

import (
	"strings"
	"testing"
	"time"
)

func TestPGA05DatedMatterFlatFee(t *testing.T) {
	e := newEnv(t)
	a05FreezeChicago(t, e)
	e.matter = e.newMatter("2026-0002", "Flat fee", "flat", 40000, e.clientID)
	a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "June receipt", nil)
	e.rebuild()
	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC) }
	attorney := e.as(t, e.server(t), "attorney")
	path := "/trust/matters/" + string(e.matter.ID)
	for _, query := range []string{"", "?as_of=2026-06-16", "?as_of=2026-06-15", "?to_date=2026-06-15"} {
		code, body := a05HTTPStatus(t, attorney, path+query)
		early := strings.HasSuffix(query, "06-15")
		html := string(body)
		if code != 200 || strings.Contains(html, "Ready to apply") == early ||
			early && (!strings.Contains(html, "Awaiting trust funds") || !strings.Contains(html, `Trust balance as of 2026-06-15</dt><dd class="">0.00</dd>`)) {
			t.Fatalf("wrong balance or fee status for %q: %d %s", query, code, body)
		}
	}
}

func TestPGA05InvertedLedgerRanges(t *testing.T) {
	e := newEnv(t)
	a05FreezeChicago(t, e)
	attorney := e.as(t, e.server(t), "attorney")
	paths := []string{"/trust/ledger?", "/trust/matters/" + string(e.matter.ID) + "?", "/trust/balances?", "/api/v1/trust-ledger?", "/api/v1/trust/accounts/" + string(e.account) + "/bank-lines?"}
	for _, format := range []string{"json", "csv", "html"} {
		paths = append(paths, "/api/v1/reports/trust-account-ledger?trust_account_id="+string(e.account)+"&format="+format+"&",
			"/api/v1/reports/trust-client-ledger?client_id="+string(e.clientID)+"&format="+format+"&")
	}
	for _, key := range []string{"as_of", "to_date"} {
		for _, path := range paths {
			url := path + "from_date=2026-06-16&" + key + "=2026-06-15"
			if code, body := a05HTTPStatus(t, attorney, url); code != 400 || !strings.Contains(string(body), "start date") {
				t.Errorf("%s: %d %.300s", url, code, body)
			}
		}
	}
	if _, err := e.svc.AccountLedger(e.ctx, e.attorney, e.account, "2026-06-16", "2026-06-15"); err == nil {
		t.Fatal("account ledger allowed an opening balance beyond the cutoff")
	}
	if _, err := e.svc.AccountLedger(e.ctx, e.attorney, e.account, "2026-06-15", "2026-06-15"); err != nil {
		t.Fatalf("same-day range: %v", err)
	}
}
