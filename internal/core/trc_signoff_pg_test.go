package core

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// trcSignoffFixture builds a synthetic account with one matched deposit, one deposit in
// transit and one outstanding check, and stores a reconciliation for the statement date.
// It returns the reconciliation id, the statement date and the worksheet.
func trcSignoffFixture(t *testing.T, f *fin) (string, string, map[string]any) {
	t.Helper()
	matter, clientID := f.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	f.post(f.atty, matter, clientID, "deposit", 300_00)
	f.post(f.atty, matter, clientID, "deposit", 125_00)
	f.post(f.atty, matter, clientID, "withdrawal", 40_00)
	today := time.Now().UTC().Format("2006-01-02")
	end := time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02")
	file := base64.StdEncoding.EncodeToString([]byte(trcOFX(today, end, "300.00", "300.00")))
	f.atty.must(http.StatusCreated, "POST", "/api/v1/trust/accounts/"+f.account+"/statements", map[string]any{"file_name": "trust.ofx", "content_base64": file})
	ws := f.atty.must(http.StatusOK, "GET", "/api/v1/trust/accounts/"+f.account+"/worksheet?end="+end, nil).json
	if ws["balanced"] != true || num(t, ws, "deposits_in_transit_cents") != 125_00 || num(t, ws, "outstanding_checks_cents") != 40_00 {
		t.Fatalf("fixture worksheet %v", ws)
	}
	rec := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-reconciliations", map[string]any{"trust_account_id": f.account, "statement_on": end, "statement_balance_cents": 300_00})
	return str(t, rec.json, "id"), end, ws
}

// TRC-09: the PDF saved at sign-off, drawn by the core's PDF writer, lists every client
// balance, deposit in transit and outstanding check from the worksheet, and its totals
// equal the worksheet's. It is kept as a trust record that the files screens never show.
func TestTRC09SignoffReportPDF(t *testing.T) {
	f := newFin(t)
	rec, end, ws := trcSignoffFixture(t, f)
	signed := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust/reconciliations/"+rec+"/signoff", map[string]any{})
	if signed.json["balanced"] != true || num(t, signed.json, "version") != 1 || str(t, signed.json, "signer_name") != "Ada Attorney" {
		t.Fatalf("signed %s", signed.body)
	}
	r := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+rec+"/report", nil)
	if !strings.HasPrefix(r.body, "%PDF") {
		t.Fatalf("report is not a PDF: %.40q", r.body)
	}
	text := pdfText([]byte(r.body))
	money := func(c int64) string { return domain.Cents(c).String() }
	want := []string{"Trust account reconciliation", "Synthetic Bank IOLTA ****4242", end, "Ada Attorney", "Balanced",
		"Deposits in transit", "Outstanding checks and withdrawals", "Client balances",
		money(num(t, ws, "statement_balance_cents")), money(num(t, ws, "adjusted_bank_cents")), money(num(t, ws, "book_cents")), money(num(t, ws, "client_balances_cents")),
		money(num(t, ws, "deposits_in_transit_cents")), money(num(t, ws, "outstanding_checks_cents"))}
	for _, key := range []string{"deposits_in_transit", "outstanding_checks"} {
		for _, e := range ws[key].([]any) {
			row := e.(map[string]any)
			want = append(want, row["description"].(string), money(num(t, row, "amount_cents")), row["book_on"].(string))
			if n, _ := row["check_number"].(string); n != "" {
				want = append(want, n)
			}
		}
	}
	for _, c := range ws["client_balances"].([]any) {
		row := c.(map[string]any)
		want = append(want, row["client_name"].(string), money(num(t, row, "balance_cents")))
	}
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("report PDF lacks %q:\n%s", w, text)
		}
	}
	if strings.Contains(r.body, "5550004") {
		t.Fatal("the report shows the full account number")
	}
	// No bank account number in the sign-off row or the saved file's record.
	for _, q := range []string{`SELECT count(*) FROM trust_reconciliation_signoffs WHERE row_to_json(trust_reconciliation_signoffs)::text LIKE '%5550004%'`,
		`SELECT count(*) FROM files WHERE row_to_json(files)::text LIKE '%5550004%'`} {
		if n := f.count(q); n != 0 {
			t.Fatalf("full account number stored: %s", q)
		}
	}
	// Kept on the core's files as a trust record, hidden from the files screens and API.
	if n := f.count(`SELECT count(*) FROM files WHERE financial_class = 'trust_record'`); n != 1 {
		t.Fatalf("trust record files = %d", n)
	}
	if r := f.admin.do("GET", "/api/v1/files/"+str(t, signed.json, "report_file_id"), nil); r.code == http.StatusOK {
		t.Fatalf("files API shows the trust record: %s", r.body)
	}
	// Doc Tender never reads the report: no job on arrival, none from the nightly sweep,
	// and none when something asks for one, so its text never goes to a model provider.
	reportFile := str(t, signed.json, "report_file_id")
	jobs := `SELECT count(*) FROM doc_tender_jobs WHERE file_id = $1`
	if n := f.count(jobs, reportFile); n != 0 {
		t.Fatalf("sign-off queued %d Doc Tender jobs for the report", n)
	}
	ctx := context.Background()
	if _, err := f.app.DocTender.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.count(jobs, reportFile); n != 0 {
		t.Fatalf("the nightly sweep queued %d Doc Tender jobs for the report", n)
	}
	var version string
	if err := f.app.Pool.QueryRowContext(ctx, `SELECT current_version_id FROM files WHERE id = $1`, reportFile).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.DocTender.Enqueue(ctx, domain.ID(reportFile), domain.ID(version), "", "test"); err == nil || f.count(jobs, reportFile) != 0 {
		t.Fatalf("Doc Tender queued the report: %v", err)
	}
	// Each section as CSV, with the worksheet's totals.
	csv := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+rec+"/report?format=csv&section=outstanding_checks", nil).body
	if !strings.Contains(csv, "Total,,,,,,"+money(num(t, ws, "outstanding_checks_cents"))) || !strings.Contains(csv, "1001") {
		t.Fatalf("outstanding checks CSV %s", csv)
	}
	if r := f.acct.do("GET", "/api/v1/trust/reconciliations/"+rec+"/report?format=csv&section=nothing", nil); r.code != http.StatusBadRequest {
		t.Fatalf("unknown section %d", r.code)
	}
}

// TRC-12 (sign-off): sign_reconciliation, getReconciliationSignoff,
// reopenTrustReconciliation and getReconciliationReport work through MCP; a token
// without trust:write can't sign, and nothing is stored when it is refused. TRC-08
// through the API: a signed period's match can't be undone until an admin reopens it.
func TestTRC12SignoffOverMCP(t *testing.T) {
	f := newFin(t)
	rec, _, _ := trcSignoffFixture(t, f)
	// The admin's tokens: one with trust:read alone, one with trust:write too. The admin's
	// role may sign, so only the scope stops the first.
	token := func(name string, scopes ...string) *client {
		c := newClient(t, f.srv.URL)
		c.bearer = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": name, "scopes": scopes}).json, "secret")
		return c
	}
	reader, writer := token("trust reader", "trust:read"), token("trust writer", "trust:read", "trust:write")
	path := map[string]any{"reconciliation_id": rec}
	if r := reader.do("POST", "/api/v1/trust/reconciliations/"+rec+"/signoff", map[string]any{}); r.code != http.StatusForbidden {
		t.Fatalf("trust:read token signed: %d %s", r.code, r.body)
	}
	if r := mcpCall(reader, "sign_reconciliation", map[string]any{"path": path, "body": map[string]any{}, "idempotency_key": "trc12-reader"}); !strings.Contains(r.body, `"isError":true`) {
		t.Fatalf("trust:read token signed over MCP: %s", r.body)
	}
	if n := f.count(`SELECT count(*) FROM trust_reconciliation_signoffs`); n != 0 {
		t.Fatalf("refused sign-off stored %d rows", n)
	}
	// The accountant can't sign until the firm adds the role.
	if r := mcpCall(f.acct, "sign_reconciliation", map[string]any{"path": path, "body": map[string]any{}, "idempotency_key": "trc12-acct"}); !strings.Contains(r.body, `"isError":true`) || !strings.Contains(r.body, "role can't sign") {
		t.Fatalf("accountant signed over MCP: %s", r.body)
	}
	// Not signed yet: the sign-off and the report are not_found through the API.
	if r := f.acct.do("GET", "/api/v1/trust/reconciliations/"+rec+"/signoff", nil); r.code != http.StatusNotFound {
		t.Fatalf("unsigned sign-off %d %s", r.code, r.body)
	}
	r := mcpCall(writer, "sign_reconciliation", map[string]any{"path": path, "body": map[string]any{}, "idempotency_key": "trc12-sign"})
	if !strings.Contains(r.body, `"isError":false`) || !strings.Contains(r.body, `\"version\":1`) || !strings.Contains(r.body, `\"balanced\":true`) {
		t.Fatalf("sign_reconciliation over MCP: %s", r.body)
	}
	got := mcpCall(f.acct, "getReconciliationSignoff", map[string]any{"path": path})
	if !strings.Contains(got.body, `"isError":false`) || !strings.Contains(got.body, `\"signer_name\":\"Avery Admin\"`) {
		t.Fatalf("getReconciliationSignoff over MCP: %s", got.body)
	}
	report := mcpCall(f.acct, "getReconciliationReport", map[string]any{"path": path, "query": map[string]any{"format": "csv", "section": "deposits_in_transit"}})
	if !strings.Contains(report.body, `"isError":false`) || !strings.Contains(report.body, "125.00") {
		t.Fatalf("getReconciliationReport over MCP: %s", report.body)
	}
	// TRC-08 over the API: the period's match is locked.
	var group string
	if err := f.app.Pool.QueryRow(`SELECT group_id FROM trust_matches LIMIT 1`).Scan(&group); err != nil {
		t.Fatal(err)
	}
	if r := f.acct.do("POST", "/api/v1/trust/matches/"+group+"/unmatch", nil); r.code != http.StatusConflict {
		t.Fatalf("unmatch in a signed period %d %s", r.code, r.body)
	}
	if r := mcpCall(f.atty, "reopenTrustReconciliation", map[string]any{"path": path, "body": map[string]any{"reason": "Synthetic"}, "idempotency_key": "trc12-atty"}); !strings.Contains(r.body, `"isError":true`) {
		t.Fatalf("attorney reopened over MCP: %s", r.body)
	}
	reopen := mcpCall(f.admin, "reopenTrustReconciliation", map[string]any{"path": path, "body": map[string]any{"reason": "Synthetic statement correction"}, "idempotency_key": "trc12-reopen"})
	if !strings.Contains(reopen.body, `"isError":false`) || !strings.Contains(reopen.body, `\"reopened\":true`) {
		t.Fatalf("reopenTrustReconciliation over MCP: %s", reopen.body)
	}
	var out struct {
		Result struct {
			Structured struct {
				Reconciliation struct {
					ID string `json:"id"`
				} `json:"reconciliation"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(reopen.body), &out); err != nil || out.Result.Structured.Reconciliation.ID == "" || out.Result.Structured.Reconciliation.ID == rec {
		t.Fatalf("reopen result %v %s", err, reopen.body)
	}
	f.acct.must(http.StatusOK, "POST", "/api/v1/trust/matches/"+group+"/unmatch", nil)
	if r := f.atty.do("POST", "/api/v1/trust/reconciliations/"+out.Result.Structured.Reconciliation.ID+"/signoff",
		map[string]any{"explanation": "Synthetic: the deposit was unmatched for review."}); r.code != http.StatusConflict || !strings.Contains(r.body, "imported bank line") {
		t.Fatalf("sign-off with unmatched imported line %d %s", r.code, r.body)
	}
	var lineID, ledgerID string
	if err := f.app.Pool.QueryRow(`SELECT bank_line_id FROM trust_matches WHERE group_id = $1 AND action = 'match' AND bank_line_id IS NOT NULL`, group).Scan(&lineID); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Pool.QueryRow(`SELECT ledger_id FROM trust_matches WHERE group_id = $1 AND action = 'match' AND ledger_id IS NOT NULL`, group).Scan(&ledgerID); err != nil {
		t.Fatal(err)
	}
	f.acct.must(http.StatusCreated, "POST", "/api/v1/trust/matches", map[string]any{"trust_account_id": f.account, "bank_line_ids": []string{lineID}, "ledger_ids": []string{ledgerID}})
	// The first version's report still opens, through the API and MCP, and the API's
	// sign-off shows the reopen.
	if r := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+rec+"/report", nil); !strings.HasPrefix(r.body, "%PDF") {
		t.Fatal("first report after reopen")
	}
	if pdf := mcpCall(f.acct, "getReconciliationReport", map[string]any{"path": path}); !strings.Contains(pdf.body, `"isError":false`) {
		t.Fatalf("getReconciliationReport PDF over MCP: %s", pdf.body)
	}
	first := f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+rec+"/signoff", nil)
	if first.json["reopened"] != true || str(t, first.json, "reopen_reason") != "Synthetic statement correction" {
		t.Fatalf("first sign-off after reopen %s", first.body)
	}
	// Reopen through the API: attorneys are refused; the second version is reopened by
	// the admin further down.
	next := out.Result.Structured.Reconciliation.ID
	if r := f.atty.do("POST", "/api/v1/trust/reconciliations/"+rec+"/reopen", map[string]any{"reason": "Synthetic"}); r.code != http.StatusForbidden {
		t.Fatalf("attorney reopened through the API %d %s", r.code, r.body)
	}
	// Once the firm adds the accountant, the accountant signs the new version.
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/trust.recon_signoff_roles", map[string]any{"value": "attorney,admin,accountant"})
	if r := f.admin.do("PATCH", "/api/v1/settings/trust.recon_signoff_roles", map[string]any{"value": "attorney,partner"}); r.code != http.StatusBadRequest {
		t.Fatalf("unknown role saved: %d %s", r.code, r.body)
	}
	v2 := f.acct.must(http.StatusCreated, "POST", "/api/v1/trust/reconciliations/"+out.Result.Structured.Reconciliation.ID+"/signoff",
		map[string]any{})
	if num(t, v2.json, "version") != 2 || str(t, v2.json, "signer_name") != "Ari Accountant" {
		t.Fatalf("second version %s", v2.body)
	}
	again := f.admin.must(http.StatusOK, "POST", "/api/v1/trust/reconciliations/"+next+"/reopen", map[string]any{"reason": "Synthetic second correction"})
	if !strings.Contains(again.body, `"reopened":true`) || str(t, again.json["reconciliation"].(map[string]any), "id") == next {
		t.Fatalf("reopen through the API %s", again.body)
	}
	// B3-ALL-04: no response, report or sign-off row holds the bank account or routing
	// number, as text, hex or base64.
	bodies := r.body + got.body + report.body + reopen.body + v2.body + first.body + again.body
	for _, q := range []string{"/signoff", "/report", "/report?format=csv&section=summary", "/report?format=csv&section=match_groups"} {
		bodies += f.acct.must(http.StatusOK, "GET", "/api/v1/trust/reconciliations/"+rec+q, nil).body
	}
	var rows string
	if err := f.app.Pool.QueryRow(`SELECT string_agg(row_to_json(s)::text, '') FROM trust_reconciliation_signoffs s`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"5550004242", "111000025"} {
		for _, enc := range []string{n, hex.EncodeToString([]byte(n)), base64.StdEncoding.EncodeToString([]byte(n)), base64.StdEncoding.EncodeToString([]byte(" " + n)), base64.StdEncoding.EncodeToString([]byte("  " + n))} {
			enc = strings.TrimRight(enc, "=")
			if len(enc) > 8 && (strings.Contains(bodies, enc[2:len(enc)-2]) || strings.Contains(rows, enc[2:len(enc)-2])) {
				t.Fatalf("a response or sign-off row holds %s as %s", n, enc)
			}
		}
	}
}
