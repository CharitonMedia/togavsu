package core

import (
	"net/http"
	"strings"
	"testing"
)

// TRC-01 through the core's MCP: postTrustEntry refuses a withdrawal by check with no
// check number and posts one with a number and date, which getTrustEntry returns.
func TestTRC01TrustEntryOverMCP(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	f.post(f.admin, matter, clientID, "deposit", 300_00)
	body := map[string]any{"trust_account_id": f.account, "client_id": clientID, "matter_id": matter,
		"entry_type": "withdrawal", "amount_cents": 45_00, "method": "check", "description": "Testcounty filing fee"}
	r := mcpCall(f.atty, "postTrustEntry", map[string]any{"body": body})
	if !strings.Contains(r.body, `"isError":true`) || !strings.Contains(r.body, "check_number") || !strings.Contains(r.body, "Type the check number") {
		t.Fatalf("MCP without a number: %s", r.body)
	}
	if n := f.count(`SELECT count(*) FROM trust_ledger WHERE amount_cents = -4500`); n != 0 {
		t.Fatalf("refused MCP post stored %d rows", n)
	}
	body["check_number"], body["effective_on"] = "2210", "2026-12-02"
	r = mcpCall(f.atty, "postTrustEntry", map[string]any{"body": body, "idempotency_key": "trc01-mcp"})
	if !strings.Contains(r.body, `"isError":false`) || !strings.Contains(r.body, `\"check_number\":\"2210\"`) {
		t.Fatalf("MCP with a number: %s", r.body)
	}
	var id string
	if err := f.app.Pool.QueryRow(`SELECT ledger_id FROM trust_ledger_details WHERE check_number = '2210' AND effective_on = '2026-12-02'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	g := mcpCall(f.atty, "getTrustEntry", map[string]any{"path": map[string]any{"trust_entry_id": id}})
	if !strings.Contains(g.body, `\"check_number\":\"2210\"`) || !strings.Contains(g.body, `\"effective_on\":\"2026-12-02\"`) {
		t.Fatalf("getTrustEntry over MCP: %s", g.body)
	}
}

// TRC-01 on a trust refund from billing: refunding a trust payment made by check posts a
// refund by check, so it needs the refund check's number in reference_number. Without
// one nothing is refunded; with one the ledger entry carries it.
func TestTRC01CheckPaymentRefund(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Sample Refund Estate", "refund.sample@client.example", nil)
	pay := f.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": clientID, "matter_id": matter, "amount_cents": 200_00,
		"destination": "trust", "trust_account_id": f.account, "method": "check", "reference_number": "5150"})
	payID := str(t, pay.json, "id")
	ledger := f.count(`SELECT count(*) FROM trust_ledger`)
	r := f.atty.do("POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{"amount_cents": 50_00, "reason": "overpaid", "status": "completed"})
	if r.code != http.StatusBadRequest || !strings.Contains(r.body, "Type the check number") {
		t.Fatalf("check refund with no number: %d %s", r.code, r.body)
	}
	if f.count(`SELECT count(*) FROM trust_ledger`) != ledger {
		t.Fatal("a refused refund stored a ledger row")
	}
	ref := f.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{"amount_cents": 50_00, "reason": "overpaid",
		"reference_number": "6021", "status": "completed"})
	entry := str(t, ref.json, "trust_entry_id")
	e := f.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+entry, nil)
	if e.json["entry_type"] != "refund" || e.json["check_number"] != "6021" || e.json["effective_on"] == nil {
		t.Fatalf("refund entry: %s", e.body)
	}
}
