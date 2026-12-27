package core

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A03 through the composed core: the signed PDF stays byte-identical after a
// same-day posting, and the live worksheet shows the new current total.
func TestTRCA03SignedReportStaysAfterPosting(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	end := time.Now().UTC().Format("2006-01-02")
	f.post(f.atty, matter, clientID, "deposit", 360_25)
	file := base64.StdEncoding.EncodeToString([]byte(trcOFX(end, end, "360.25", "360.25")))
	f.atty.must(http.StatusCreated, "POST", "/api/v1/trust/accounts/"+f.account+"/statements", map[string]any{
		"file_name": "a03.ofx", "content_base64": file,
	})
	ws := f.atty.must(http.StatusOK, "GET", "/api/v1/trust/accounts/"+f.account+"/worksheet?end="+end, nil).json
	if ws["balanced"] != true || num(t, ws, "book_cents") != 360_25 {
		t.Fatalf("fixture worksheet %v", ws)
	}
	rec := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-reconciliations", map[string]any{
		"trust_account_id": f.account, "statement_on": end, "statement_balance_cents": 360_25,
	})
	id := str(t, rec.json, "id")
	signed := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust/reconciliations/"+id+"/signoff", map[string]any{})
	if signed.json["balanced"] != true || num(t, signed.json, "version") != 1 {
		t.Fatalf("signed %s", signed.body)
	}
	first := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+id+"/report", nil)
	if !strings.HasPrefix(first.body, "%PDF") {
		t.Fatalf("report is not a PDF: %.40q", first.body)
	}
	if !strings.Contains(pdfText([]byte(first.body)), "360.25") {
		t.Fatalf("signed PDF lacks 360.25:\n%s", pdfText([]byte(first.body)))
	}

	f.post(f.atty, matter, clientID, "withdrawal", 15_05)
	live := f.atty.must(http.StatusOK, "GET", "/api/v1/trust/accounts/"+f.account+"/worksheet?end="+end, nil).json
	if num(t, live, "book_cents") != 345_20 {
		t.Fatalf("current worksheet %v", live)
	}
	kept := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+id+"/signoff", nil)
	wsKept := kept.json["worksheet"].(map[string]any)
	if num(t, wsKept, "book_cents") != 360_25 {
		t.Fatalf("signed snapshot moved %s", kept.body)
	}
	again := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+id+"/report", nil)
	if !bytes.Equal([]byte(again.body), []byte(first.body)) {
		t.Fatal("signed PDF is not byte-identical after the later posting")
	}
	if strings.Contains(pdfText([]byte(again.body)), "345.20") {
		t.Fatal("signed PDF picked up the later posting")
	}
	page := f.atty.must(http.StatusOK, "GET", "/trust/bank/"+f.account+"/worksheet?end="+end, nil)
	if !strings.Contains(page.body, "345.20") || !strings.Contains(page.body, "Current figures") {
		t.Fatalf("worksheet page %s", page.body)
	}
	if !strings.Contains(page.body, "/trust/reconciliations/"+id) {
		t.Fatalf("worksheet page does not link the signed version: %s", page.body)
	}
	if !strings.Contains(strings.ToLower(page.body), "review") {
		t.Fatalf("changed figures do not require review: %s", page.body)
	}
}
