package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// TRC-01 through the core's MCP: postTrustEntry refuses a withdrawal by check with no
// check number and posts one with a number and date, which getTrustEntry returns.
func TestTRC01TrustEntryOverMCP(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	dep := f.admin.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{
		"trust_account_id": f.account, "client_id": clientID, "matter_id": matter,
		"entry_type": "deposit", "amount_cents": 300_00, "method": "check",
		"description": "synthetic deposit", "effective_on": "2026-12-02",
	})
	_ = str(t, dep.json, "entry", "id")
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

// TRC-01 on a pending trust refund by check: the refund is created pending with no number,
// and the check number comes with the later status update. Completing it without a
// number is refused and posts nothing; with one, the ledger entry and the refund carry
// it. A pending refund created with a number completes on that number, and a refund on a
// payment not made by check completes with no number.
func TestTRC01PendingCheckRefundThenComplete(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Sample Pending Refund", "pending.refund@client.example", nil)
	pay := f.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": clientID, "matter_id": matter, "amount_cents": 300_00,
		"destination": "trust", "trust_account_id": f.account, "method": "check", "reference_number": "5151"})
	payID := str(t, pay.json, "id")
	ledger := f.count(`SELECT count(*) FROM trust_ledger`)
	pending := f.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{"amount_cents": 60_00, "reason": "overpaid"})
	refundID := str(t, pending.json, "id")
	if pending.json["status"] != "pending" || f.count(`SELECT count(*) FROM trust_ledger`) != ledger {
		t.Fatalf("pending refund: %s", pending.body)
	}
	status := "/api/v1/payments/" + payID + "/refunds/" + refundID + "/status"

	r := f.atty.do("POST", status, map[string]any{"status": "completed"})
	if r.code != http.StatusBadRequest || !strings.Contains(r.body, "reference_number") || !strings.Contains(r.body, "Type the check number") {
		t.Fatalf("complete with no number: %d %s", r.code, r.body)
	}
	r = f.atty.do("POST", status, map[string]any{"status": "failed", "reference_number": "6030"})
	if r.code != http.StatusBadRequest || !strings.Contains(r.body, "reference_number") {
		t.Fatalf("number with failed: %d %s", r.code, r.body)
	}
	if f.count(`SELECT count(*) FROM trust_ledger`) != ledger || f.count(`SELECT count(*) FROM payment_refunds WHERE id = $1 AND status = 'pending'`, refundID) != 1 {
		t.Fatal("a refused completion changed the refund or the ledger")
	}

	done := f.atty.must(http.StatusOK, "POST", status, map[string]any{"status": "completed", "reference_number": " 6030 "})
	if done.json["status"] != "completed" || done.json["reference_number"] != "6030" {
		t.Fatalf("completed refund: %s", done.body)
	}
	entry := str(t, done.json, "trust_entry_id")
	e := f.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+entry, nil)
	if e.json["entry_type"] != "refund" || e.json["check_number"] != "6030" {
		t.Fatalf("refund entry: %s", e.body)
	}
	if n := f.count(`SELECT count(*) FROM payment_refunds WHERE id = $1 AND status = 'completed' AND reference_number = '6030' AND trust_entry_id = $2`, refundID, entry); n != 1 {
		t.Fatalf("payment_refunds row after completion: %d", n)
	}
	// A replay of completed writes nothing more.
	f.atty.must(http.StatusOK, "POST", status, map[string]any{"status": "completed"})
	if n := f.count(`SELECT count(*) FROM trust_ledger WHERE entry_type = 'refund' AND matter_id = $1`, matter); n != 1 {
		t.Fatalf("refund ledger rows after replay: %d", n)
	}

	// A pending refund created with the number completes on it.
	withNumber := f.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{"amount_cents": 40_00, "reason": "second check",
		"reference_number": "6031"})
	done = f.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+payID+"/refunds/"+str(t, withNumber.json, "id")+"/status", map[string]any{"status": "completed"})
	e = f.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+str(t, done.json, "trust_entry_id"), nil)
	if e.json["check_number"] != "6031" {
		t.Fatalf("refund created with a number: %s", e.body)
	}

	// Only check refunds need the number.
	ach := f.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": clientID, "matter_id": matter, "amount_cents": 100_00,
		"destination": "trust", "trust_account_id": f.account, "method": "ach"})
	achID := str(t, ach.json, "id")
	achRefund := f.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+achID+"/refunds", map[string]any{"amount_cents": 25_00, "reason": "ach overpaid"})
	done = f.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+achID+"/refunds/"+str(t, achRefund.json, "id")+"/status", map[string]any{"status": "completed"})
	e = f.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+str(t, done.json, "trust_entry_id"), nil)
	if e.json["entry_type"] != "refund" || e.json["check_number"] != nil {
		t.Fatalf("ach refund entry: %s", e.body)
	}
}

// TRC-01 on the module refund-grant path: a processor completes a pending trust refund by
// check with its refund_authorization grant, and the check number comes in the same call.
func TestTRC01PendingCheckRefundByGrant(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	inbox := &processorInbox{}
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("pay-proc", inbox)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(refundProcessorManifest))); problem != "" {
		t.Fatalf("install pay-proc: %s", problem)
	}
	x.approveOnTab("pay-proc")
	matter, clientID := x.matter("Grant Check Refund Estate", "grant-check@client.example", nil)
	deliver := func() {
		t.Helper()
		if _, err := x.app.Modules.Pump(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := x.app.Modules.Deliver(ctx); err != nil {
			t.Fatal(err)
		}
	}
	init := x.staff.must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", map[string]any{
		"processor_module_id": "pay-proc", "contact_id": clientID, "matter_id": matter,
		"amount_cents": 120_00, "destination": "trust", "trust_account_id": x.account,
	})
	payID := str(t, init.json, "payment_id")
	deliver()
	_, grant := inbox.last(t)
	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last("pay-proc").Secrets["togavsu_api_token"]
	created := bot.do("POST", "/api/v1/payments", map[string]any{
		"contact_id": clientID, "matter_id": matter, "amount_cents": 120_00,
		"destination": "trust", "trust_account_id": x.account, "method": "check", "reference_number": "7001",
	}, modules.TaskAuthorizationHeader, grant)
	if created.code != http.StatusCreated || created.json["id"] != payID || created.json["method"] != "check" {
		t.Fatalf("check payment via grant: %d %s", created.code, created.body)
	}
	inbox.mu.Lock()
	inbox.bodies, inbox.grants = nil, nil
	inbox.mu.Unlock()

	pending := x.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{
		"amount_cents": 30_00, "reason": "check refund via processor",
	})
	refundID := str(t, pending.json, "id")
	deliver()
	_, refundGrant := inbox.last(t)
	status := "/api/v1/payments/" + payID + "/refunds/" + refundID + "/status"
	ledger := x.count(`SELECT count(*) FROM trust_ledger`)
	r := bot.do("POST", status, map[string]any{"status": "completed"}, modules.TaskAuthorizationHeader, refundGrant)
	if r.code != http.StatusBadRequest || !strings.Contains(r.body, "Type the check number") {
		t.Fatalf("grant completion with no number: %d %s", r.code, r.body)
	}
	if x.count(`SELECT count(*) FROM trust_ledger`) != ledger {
		t.Fatal("a refused grant completion stored a ledger row")
	}
	done := bot.do("POST", status, map[string]any{"status": "completed", "reference_number": "7002"}, modules.TaskAuthorizationHeader, refundGrant)
	if done.code != http.StatusOK || done.json["status"] != "completed" || done.json["reference_number"] != "7002" {
		t.Fatalf("grant completion with a number: %d %s", done.code, done.body)
	}
	e := x.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+str(t, done.json, "trust_entry_id"), nil)
	if e.json["entry_type"] != "refund" || e.json["check_number"] != "7002" {
		t.Fatalf("grant refund entry: %s", e.body)
	}
}
