package core

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

// trcOFX is a one-line synthetic OFX statement for the trust account ending in 4242.
func trcOFX(posted, end, amount, balance string) string {
	d := func(s string) string { return strings.ReplaceAll(s, "-", "") }
	return "OFXHEADER:100\nDATA:OFXSGML\nVERSION:103\n\n<OFX><BANKMSGSRSV1><STMTTRNRS><STMTRS><CURDEF>USD\n" +
		"<BANKACCTFROM><BANKID>111000025<ACCTID>5550004242<ACCTTYPE>CHECKING</BANKACCTFROM>\n" +
		"<BANKTRANLIST><DTSTART>" + d(posted) + "<DTEND>" + d(end) + "\n" +
		"<STMTTRN><TRNTYPE>CREDIT<DTPOSTED>" + d(posted) + "<TRNAMT>" + amount + "<FITID>TRC12-1<NAME>Deposit Avery Sample</STMTTRN>\n" +
		"</BANKTRANLIST><LEDGERBAL><BALAMT>" + balance + "<DTASOF>" + d(end) + "</LEDGERBAL></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>\n"
}

// TRC-12 and TRC-10 through the core's MCP: import_bank_statement imports a statement
// and matches its line to the deposit, list_bank_lines and get_reconciliation_worksheet
// show the result, and a token with trust:read alone cannot import. The import stores
// no full account number anywhere.
func TestTRC12BankReconciliationOverMCP(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	f.post(f.atty, matter, clientID, "deposit", 300_00)
	today := time.Now().UTC().Format("2006-01-02")
	end := time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02")
	file := base64.StdEncoding.EncodeToString([]byte(trcOFX(today, end, "300.00", "300.00")))
	args := map[string]any{"path": map[string]any{"trust_account_id": f.account},
		"body": map[string]any{"file_name": "trust.ofx", "content_base64": file}, "idempotency_key": "trc12-import"}

	reader := newClient(t, f.srv.URL)
	reader.bearer = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "trust reader", "scopes": []string{"trust:read"}}).json, "secret")
	if r := reader.do("POST", "/api/v1/trust/accounts/"+f.account+"/statements", map[string]any{"file_name": "trust.ofx", "content_base64": file}); r.code != http.StatusForbidden {
		t.Fatalf("trust:read token imported: %d %s", r.code, r.body)
	}
	if n := f.count(`SELECT count(*) FROM bank_statement_lines`); n != 0 {
		t.Fatalf("refused import stored %d lines", n)
	}

	r := mcpCall(f.atty, "import_bank_statement", args)
	if !strings.Contains(r.body, `"isError":false`) || !strings.Contains(r.body, `\"imported\":1`) || !strings.Contains(r.body, `\"auto_matched\":1`) {
		t.Fatalf("import over MCP: %s", r.body)
	}
	again := mcpCall(f.atty, "import_bank_statement", map[string]any{"path": args["path"], "body": args["body"], "idempotency_key": "trc12-again"})
	if !strings.Contains(again.body, `\"imported\":0`) || !strings.Contains(again.body, `\"already_imported\":1`) {
		t.Fatalf("second import over MCP: %s", again.body)
	}
	lines := mcpCall(f.acct, "list_bank_lines", map[string]any{"path": map[string]any{"trust_account_id": f.account}})
	if !strings.Contains(lines.body, `"isError":false`) || !strings.Contains(lines.body, `\"status\":\"matched\"`) {
		t.Fatalf("list_bank_lines over MCP: %s", lines.body)
	}
	ws := mcpCall(f.atty, "get_reconciliation_worksheet", map[string]any{"path": map[string]any{"trust_account_id": f.account}, "query": map[string]any{"end": end}})
	if !strings.Contains(ws.body, `"isError":false`) || !strings.Contains(ws.body, `\"balanced\":true`) || !strings.Contains(ws.body, `\"statement_balance_cents\":30000`) {
		t.Fatalf("get_reconciliation_worksheet over MCP: %s", ws.body)
	}
	if n := f.count(`SELECT count(DISTINCT group_id) FROM trust_matches WHERE automatic`); n != 1 {
		t.Fatalf("automatic match groups = %d, want 1", n)
	}

	// match_trust_entries matches two deposits to the one bank line that holds both. A
	// token with trust:read alone can't, and its refusal stores nothing.
	first := f.post(f.atty, matter, clientID, "deposit", 125_00)
	second := f.post(f.atty, matter, clientID, "deposit", 75_00)
	two := strings.ReplaceAll(trcOFX(today, end, "200.00", "500.00"), "TRC12-1", "TRC12-2")
	imp := mcpCall(f.atty, "import_bank_statement", map[string]any{"path": args["path"], "idempotency_key": "trc12-two",
		"body": map[string]any{"file_name": "trust-two.ofx", "content_base64": base64.StdEncoding.EncodeToString([]byte(two))}})
	if !strings.Contains(imp.body, `\"imported\":1`) || !strings.Contains(imp.body, `\"auto_matched\":0`) {
		t.Fatalf("second statement over MCP: %s", imp.body)
	}
	unmatched := f.atty.must(http.StatusOK, "GET", "/api/v1/trust/accounts/"+f.account+"/bank-lines?status=unmatched", nil)
	data, _ := unmatched.json["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("unmatched bank lines: %s", unmatched.body)
	}
	line := str(t, data[0].(map[string]any), "id")
	matchArgs := map[string]any{"body": map[string]any{"trust_account_id": f.account, "bank_line_ids": []string{line}, "ledger_ids": []string{first, second}},
		"idempotency_key": "trc12-match"}
	groups := f.count(`SELECT count(*) FROM trust_matches`)
	if refused := mcpCall(reader, "match_trust_entries", matchArgs); !strings.Contains(refused.body, `"isError":true`) {
		t.Fatalf("trust:read token matched over MCP: %s", refused.body)
	}
	if n := f.count(`SELECT count(*) FROM trust_matches`); n != groups {
		t.Fatalf("refused match stored %d rows", n-groups)
	}
	m := mcpCall(f.atty, "match_trust_entries", matchArgs)
	if !strings.Contains(m.body, `"isError":false`) || !strings.Contains(m.body, `\"amount_cents\":20000`) || !strings.Contains(m.body, `\"automatic\":false`) {
		t.Fatalf("match_trust_entries over MCP: %s", m.body)
	}
	if n := f.count(`SELECT count(*) FROM trust_matches WHERE NOT automatic AND action = 'match'`); n != 3 {
		t.Fatalf("hand match rows = %d, want 3", n)
	}
	for _, q := range []string{`SELECT count(*) FROM bank_statement_imports WHERE row_to_json(bank_statement_imports)::text LIKE '%5550004%'`,
		`SELECT count(*) FROM bank_statement_lines WHERE row_to_json(bank_statement_lines)::text LIKE '%5550004%'`} {
		if n := f.count(q); n != 0 {
			t.Fatalf("full account number stored: %s", q)
		}
	}
	if strings.Contains(r.body+lines.body+ws.body+imp.body+m.body, "5550004") {
		t.Fatal("a response shows the full account number")
	}
}
