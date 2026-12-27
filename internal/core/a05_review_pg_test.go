package core

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestA05ThreeWayReversalIdentityInSignedPDF checks the real signed PDF names
// each reversal and the original entry it undoes.
func TestA05ThreeWayReversalIdentityInSignedPDF(t *testing.T) {
	now := time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC)
	f := newFin(t, func(c *Config) { c.Now = func() time.Time { return now } })
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	matter, clientID := f.matter("Sample v. Reversal", "reversal.sample@client.example", nil)
	dep := f.post(f.staff, matter, clientID, "deposit", 250_00)
	f.post(f.staff, matter, clientID, "deposit", 400_00)
	wd := f.post(f.atty, matter, clientID, "withdrawal", 80_00)
	f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+dep+"/reversals", map[string]any{"reason": "keyed twice"})
	f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+wd+"/reversals", map[string]any{"reason": "check spoiled"})

	end := "2026-06-15"
	ws := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/accounts/"+f.account+"/worksheet?end="+end+"&statement_balance_cents=0", nil)
	body := ws.body
	if !strings.Contains(body, `"entry_type":"reversal"`) || !strings.Contains(body, dep) || !strings.Contains(body, wd) {
		t.Fatalf("worksheet JSON missing reversal identity: %s", body)
	}
	page := f.acct.must(http.StatusOK, "GET", "/trust/bank/"+f.account+"/worksheet?end="+end+"&statement_balance=0.00", nil)
	if !strings.Contains(page.body, "reversal") || !strings.Contains(page.body, dep) || !strings.Contains(page.body, wd) {
		t.Fatalf("worksheet HTML missing reversal identity: %s", page.body)
	}

	rec := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-reconciliations", map[string]any{
		"trust_account_id": f.account, "statement_on": end, "statement_balance_cents": 0,
	})
	recID := str(t, rec.json, "id")
	f.atty.must(http.StatusCreated, "POST", "/api/v1/trust/reconciliations/"+recID+"/signoff", map[string]any{"explanation": "synthetic reversal identity"})
	pdf := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+recID+"/report", nil)
	if !strings.HasPrefix(pdf.body, "%PDF") {
		t.Fatalf("report is not a PDF: %.40q", pdf.body)
	}
	for _, path := range []string{"/trust/reconciliations/" + recID + "/report", "/api/v1/trust/reconciliations/" + recID + "/report"} {
		if got := f.acct.must(http.StatusOK, "GET", path+"?as_of="+end, nil); got.body != pdf.body {
			t.Fatalf("signed PDF changed at %s", path)
		}
		f.acct.must(http.StatusBadRequest, "GET", path+"?to_date=2026-06-14", nil)
		f.acct.must(http.StatusBadRequest, "GET", path+"?as_of=bogus", nil)
	}
	text := pdfText([]byte(pdf.body))
	flat := strings.ReplaceAll(text, "\n", "")
	if !strings.Contains(text, "reversal") || !strings.Contains(flat, dep[:13]) || !strings.Contains(flat, wd[:13]) {
		t.Fatalf("signed PDF missing reversal identity:\n%s", text)
	}
	for _, section := range []string{"deposits_in_transit", "outstanding_checks"} {
		csv := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+recID+"/report?format=csv&section="+section, nil)
		if strings.Contains(csv.body, "reversal") {
			if !strings.Contains(csv.body, dep) && !strings.Contains(csv.body, wd) {
				t.Fatalf("signed CSV %s has reversal without original link: %s", section, csv.body)
			}
		}
	}
	inTransit := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+recID+"/report?format=csv&section=deposits_in_transit", nil)
	outstanding := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+recID+"/report?format=csv&section=outstanding_checks", nil)
	joined := inTransit.body + outstanding.body
	if !strings.Contains(joined, "reversal") || !strings.Contains(joined, dep) || !strings.Contains(joined, wd) {
		t.Fatalf("signed CSV missing reversal identity:\nin transit %s\nout %s", inTransit.body, outstanding.body)
	}
}
