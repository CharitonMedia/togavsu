package billing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

type countingIdemGets struct {
	Store
	n int
}

func (s *countingIdemGets) Get(ctx context.Context, kind, id string, dst any) error {
	if kind == kindIdem {
		s.n++
	}
	return s.Store.Get(ctx, kind, id, dst)
}

func seedDummyInvoices(t *testing.T, r *realTrust, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		inv := Invoice{Status: StatusSent, DueOn: "2026-06-30"}
		inv.ID = id
		inv.Number = fmt.Sprintf("DUMMY-%d", i)
		inv.IssuedOn = "2026-06-01"
		if err := r.svc.d.Store.Put(r.ctx, kindInvoice, string(id), inv); err != nil {
			t.Fatal(err)
		}
	}
}

func wrapIdemGets(r *realTrust) *countingIdemGets {
	c := &countingIdemGets{Store: r.svc.d.Store}
	r.svc.d.Store = c
	return c
}

func TestPGApplyTrustFreshKeyLegacyLookupIsBounded(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Bounded legacy lookup", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 200_00)
	seedDummyInvoices(t, r, 50)

	counter := wrapIdemGets(r)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 40_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-fresh-bounded")
	if code != 200 {
		t.Fatalf("fresh key apply: %d %s", code, raw)
	}
	if counter.n >= 50 {
		t.Fatalf("fresh Idempotency-Key issued %d idempotency Store.Get calls with 50 extra invoices, want a bounded lookup", counter.n)
	}

	r.logTime(r.attorney, m.ID, "2026-06-02", 20, nil)
	invA := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-03", 20, nil)
	invB := r.sent(m.ID)
	seedBody := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 30_00}
	code, raw, _ = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", seedBody)
	if code != 200 {
		t.Fatalf("seed apply A: %d %s", code, raw)
	}
	legacy := legacyPaymentBody(t, raw)
	req, err := json.Marshal(seedBody)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", "a04-legacy-bounded-cross")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invB.ID)+"/apply-trust", seedBody, "Idempotency-Key", "a04-legacy-bounded-cross")
	if code != 409 {
		t.Fatalf("legacy URL key on invoice B: %d %s %v, want 409", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("legacy URL key on invoice B wrote %d ledger rows", r.ledgerRows()-before)
	}
	code, raw, hdr = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", seedBody, "Idempotency-Key", "a04-legacy-bounded-cross")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("legacy URL retry of invoice A: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("legacy URL retry of invoice A wrote %d ledger rows", r.ledgerRows()-before)
	}

	r.logTime(r.attorney, m.ID, "2026-06-04", 20, nil)
	invC := r.sent(m.ID)
	counter.n = 0
	form := url.Values{
		"funds":           {string(client) + "|" + string(r.account)},
		"amount":          {"20.00"},
		"idempotency_key": {"a04-html-fresh-bounded"},
	}
	code, loc := a.form(r.attorney, "/billing/invoices/"+string(invC.ID)+"/apply-trust", form, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("HTML fresh key apply: %d %s", code, loc)
	}
	if counter.n >= 50 {
		t.Fatalf("HTML fresh idempotency key issued %d idempotency Store.Get calls with many invoices, want a bounded lookup", counter.n)
	}
}

func TestPGApplyTrustLegacyReplayPreservesSavedPaymentAfterReverse(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Legacy replay after reverse", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 80_00)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed apply: %d %s", code, raw)
	}
	posted := decodeMap(t, raw)
	legacy := legacyPaymentBody(t, raw)
	saved := decodeMap(t, legacy)
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", "a04-legacy-reversed")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	payID := domain.ID(posted["id"].(string))
	if _, err := r.svc.ReversePayment(r.ctx, r.attorney, payID, "posted in error"); err != nil {
		t.Fatal(err)
	}
	live, err := r.svc.Payment(r.ctx, r.attorney, payID)
	if err != nil {
		t.Fatal(err)
	}
	if live.Status != PayReversed {
		t.Fatalf("live payment status %s, want reversed", live.Status)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-reversed")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("legacy replay after reverse: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("legacy replay after reverse wrote %d extra ledger rows", r.ledgerRows()-before)
	}
	got := decodeMap(t, raw)
	loadContract(t).check(t, "ApplyTrustResult", got)
	for _, field := range []string{"status", "refunded_cents", "refund_state", "reversed_at", "reverse_reason", "reversal_entry_id", "amount_cents", "notes"} {
		if _, ok := saved[field]; !ok && field == "notes" {
			continue
		}
		if fmt.Sprint(got[field]) != fmt.Sprint(saved[field]) {
			t.Fatalf("replay changed saved %s: got %#v want %#v body %s", field, got[field], saved[field], raw)
		}
	}
	if got["status"] != PayCompleted {
		t.Fatalf("replay status %v, want saved completed: %s", got["status"], raw)
	}
	label, _ := got["trust_account_label"].(string)
	if label == "" {
		t.Fatalf("replay missing trust_account_label: %s", raw)
	}
	pays, _ := got["payments"].([]any)
	if len(pays) != 1 {
		t.Fatalf("replay payments: %s", raw)
	}
	if got["applied_cents"] != float64(60_00) {
		t.Fatalf("replay applied_cents: %s", raw)
	}
}

func TestPGApplyTrustLegacyReplayPreservesSavedPaymentAfterRefund(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Legacy replay after refund", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 80_00)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed apply: %d %s", code, raw)
	}
	posted := decodeMap(t, raw)
	legacy := legacyPaymentBody(t, raw)
	saved := decodeMap(t, legacy)
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", "a04-legacy-refunded")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	payID := domain.ID(posted["id"].(string))
	live, err := r.svc.payment(r.ctx, payID)
	if err != nil {
		t.Fatal(err)
	}
	live.RefundedCents = 20_00
	live.RefundState = RefundPartial
	if err := r.svc.d.Store.Put(r.ctx, kindPayment, string(payID), live); err != nil {
		t.Fatal(err)
	}
	live, err = r.svc.payment(r.ctx, payID)
	if err != nil {
		t.Fatal(err)
	}
	if live.RefundedCents != 20_00 {
		t.Fatalf("live refunded_cents %d, want 2000", live.RefundedCents)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-refunded")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("legacy replay after refund: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("legacy replay after refund wrote %d extra ledger rows", r.ledgerRows()-before)
	}
	got := decodeMap(t, raw)
	loadContract(t).check(t, "ApplyTrustResult", got)
	if fmt.Sprint(got["refunded_cents"]) != fmt.Sprint(saved["refunded_cents"]) || fmt.Sprint(got["refund_state"]) != fmt.Sprint(saved["refund_state"]) || got["status"] != saved["status"] {
		t.Fatalf("replay used live refund fields: got status=%v refunded=%v state=%v saved status=%v refunded=%v state=%v body %s",
			got["status"], got["refunded_cents"], got["refund_state"], saved["status"], saved["refunded_cents"], saved["refund_state"], raw)
	}
	if got["trust_account_label"] == "" || got["applied_cents"] != float64(60_00) {
		t.Fatalf("replay missing hydrated fields: %s", raw)
	}
}

func TestPGApplyTrustLegacySplitReplayKeepsAppliedCentsAfterSiblingReverse(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Legacy split sibling reverse", "flat", 500_00, 0)
	r.expense(m.ID, 40_00, 0)
	inv := r.sent(m.ID)
	r.deposit(m.ID, client, 540_00)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed split apply: %d %s", code, raw)
	}
	posted := decodeMap(t, raw)
	legacy := legacyPaymentBody(t, raw)
	saved := decodeMap(t, legacy)
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", "a04-legacy-split-reversed")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	pays, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv.ID})
	if err != nil || len(pays) != 2 {
		t.Fatalf("split payments: %v %+v", err, pays)
	}
	var sibling domain.ID
	primary := domain.ID(posted["id"].(string))
	for _, row := range pays {
		if row.ID != primary {
			sibling = row.ID
		}
	}
	if sibling.IsZero() {
		t.Fatal("missing split sibling")
	}
	if _, err := r.svc.ReversePayment(r.ctx, r.attorney, sibling, "cost reversed"); err != nil {
		t.Fatal(err)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-split-reversed")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("split replay after sibling reverse: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("split replay after sibling reverse wrote %d extra ledger rows", r.ledgerRows()-before)
	}
	got := decodeMap(t, raw)
	loadContract(t).check(t, "ApplyTrustResult", got)
	if got["status"] != saved["status"] || fmt.Sprint(got["amount_cents"]) != fmt.Sprint(saved["amount_cents"]) {
		t.Fatalf("split replay changed saved primary fields: %s", raw)
	}
	replayed, _ := got["payments"].([]any)
	if len(replayed) != 2 {
		t.Fatalf("split replay payments: %s", raw)
	}
	if got["applied_cents"] != float64(540_00) {
		t.Fatalf("split replay applied_cents after sibling reverse: %s", raw)
	}
	if got["trust_account_label"] == "" {
		t.Fatalf("split replay missing trust_account_label: %s", raw)
	}
}

type countingFind struct {
	Store
	invoiceRows, idemRows   int
	invoiceBytes, idemBytes int
}

func (s *countingFind) Find(ctx context.Context, kind string, w Where) ([][]byte, []string, error) {
	rows, cursors, err := s.Store.Find(ctx, kind, w)
	switch kind {
	case kindInvoice:
		s.invoiceRows += len(rows)
		for _, b := range rows {
			s.invoiceBytes += len(b)
		}
	case kindIdem:
		s.idemRows += len(rows)
		for _, b := range rows {
			s.idemBytes += len(b)
		}
	}
	return rows, cursors, err
}

func seedDummyIdempotency(t *testing.T, r *realTrust, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		rec := idemRecord{Fingerprint: "unrelated-" + fmt.Sprintf("%d", i), Status: http.StatusOK, Body: json.RawMessage(`{"route":"/api/v1/payments"}`)}
		if err := r.svc.d.Store.Put(r.ctx, kindIdem, string(id), rec); err != nil {
			t.Fatal(err)
		}
	}
}

func decodeExactMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return m
}

func exactInt(t *testing.T, v any) int64 {
	t.Helper()
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			t.Fatalf("json.Number %s: %v", n, err)
		}
		return i
	case int64:
		return n
	default:
		t.Fatalf("want exact integer, got %#v", v)
		return 0
	}
}

func storeLegacyAPIClaim(t *testing.T, r *realTrust, inv Invoice, body map[string]any, key string, raw []byte) {
	t.Helper()
	legacy := legacyPaymentBody(t, raw)
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", key)
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}
}

func checkLegacyLookupPlan(t *testing.T, r *realTrust, prefix, suffix, skip string, wantProbes int) {
	t.Helper()
	var raw string
	err := r.pool.QueryRow(`EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) `+legacyApplyTrustIdemSQL,
		kindIdem, []byte(prefix), []byte(suffix), kindInvoice, skip).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	type node struct {
		Alias string
		Index string  `json:"Index Name"`
		Cond  string  `json:"Index Cond"`
		Loops int     `json:"Actual Loops"`
		Rows  float64 `json:"Actual Rows"`
		Plans []node
	}
	var plans []struct{ Plan node }
	if err := json.Unmarshal([]byte(raw), &plans); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, `"Join Filter"`) || strings.Contains(raw, `"Rows Removed by Join Filter"`) {
		t.Fatalf("legacy lookup compared invoice/claim pairs:\n%s", raw)
	}

	// Count only probes with both predicates on the same index scan. A kind-only
	// scan can still compare every claim with every candidate invoice.
	var probes int
	var invoices float64
	var indexedGuard bool
	var visit func(node)
	visit = func(n node) {
		if n.Alias == "inv" {
			if wantProbes == 0 && n.Loops != 0 {
				t.Fatalf("scanned invoices with no claims:\n%s", raw)
			}
			invoices += n.Rows * float64(n.Loops)
		}
		if n.Index == "billing_records_pkey" && strings.Contains(n.Cond, "kind = ") &&
			strings.Contains(n.Cond, "id = encode(sha256(") && strings.Contains(n.Cond, "convert_to(inv.id,") {
			probes += n.Loops
		} else if n.Loops > 1 && (n.Alias != "" || n.Index != "") {
			t.Fatalf("repeated scan without a full claim key:\n%s", raw)
		} else if n.Loops == 1 && strings.Contains(n.Cond, "kind = '"+kindIdem+"'") {
			indexedGuard = true
		}
		for _, child := range n.Plans {
			visit(child)
		}
	}
	visit(plans[0].Plan)
	if wantProbes == 0 && !indexedGuard {
		t.Fatalf("expected one index lookup for the empty claim set:\n%s", raw)
	}
	if plans[0].Plan.Rows != 0 || probes != wantProbes || invoices != float64(wantProbes) {
		t.Fatalf("want no matches and %d invoices/probes, got %v invoices and %d probes:\n%s", wantProbes, invoices, probes, raw)
	}
}

func TestPGApplyTrustFreshKeyLookupTransfersNoInvoiceOrIdempotencyBodies(t *testing.T) {
	r := realTrustFx(t)
	// Keep autoanalyze from racing the first plan checks in this disposable database.
	if _, err := r.pool.Exec("ALTER TABLE billing_records SET (autovacuum_enabled = false)"); err != nil {
		t.Fatal(err)
	}
	a := newAPI(t, r.fx)
	m, client := r.matter("Narrow legacy lookup", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 200_00)
	const candidates = 1205
	seedDummyInvoices(t, r, candidates)
	prefix, suffix := applyTrustAPILegacyHashParts(r.attorney, "a04-fresh-narrow")
	checkLegacyLookupPlan(t, r, prefix, suffix, string(inv.ID), 0)
	seedDummyIdempotency(t, r, candidates)
	checkLegacyLookupPlan(t, r, prefix, suffix, string(inv.ID), candidates)
	if _, err := r.pool.Exec("ANALYZE billing_records"); err != nil {
		t.Fatal(err)
	}
	checkLegacyLookupPlan(t, r, prefix, suffix, string(inv.ID), candidates)

	who := string(r.attorney.TokenID)
	if r.attorney.ModuleID != "" {
		who = "module:" + r.attorney.ModuleID
	}
	apiInput := string(r.attorney.UserID) + "|" + who + "|POST|/api/v1/invoices/" + string(inv.ID) + "/apply-trust|a04-hash-parity"
	htmlInput := "form|" + string(r.attorney.UserID) + "|/billing/invoices/" + string(inv.ID) + "/apply-trust|a04-hash-parity"
	for _, in := range []string{apiInput, htmlInput} {
		sum := sha256.Sum256([]byte(in))
		want := hex.EncodeToString(sum[:])
		var got string
		if err := r.pool.QueryRow(`SELECT encode(sha256(convert_to($1, 'UTF8')), 'hex')`, in).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("SQL hash %s != Go hash %s for %q", got, want, in)
		}
	}
	id, payload, found, err := r.svc.d.Store.FindHashedIdem(r.ctx, prefix, suffix, string(inv.ID))
	if err != nil {
		t.Fatal(err)
	}
	if found || id != "" || len(payload) != 0 {
		t.Fatalf("fresh key lookup returned id=%q body=%d bytes found=%v, want 0 rows", id, len(payload), found)
	}

	counter := &countingFind{Store: r.svc.d.Store}
	r.svc.d.Store = counter
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 40_00}
	start := time.Now()
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-fresh-narrow")
	elapsed := time.Since(start)
	if code != 200 {
		t.Fatalf("fresh key apply: %d %s", code, raw)
	}
	if counter.invoiceRows != 0 || counter.idemRows != 0 || counter.invoiceBytes != 0 || counter.idemBytes != 0 {
		t.Fatalf("fresh key loaded invoice rows=%d bytes=%d idempotency rows=%d bytes=%d, want 0",
			counter.invoiceRows, counter.invoiceBytes, counter.idemRows, counter.idemBytes)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("fresh key apply took %s with 1205 invoices and idempotency rows", elapsed)
	}

	r.logTime(r.attorney, m.ID, "2026-06-02", 20, nil)
	invA := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-03", 20, nil)
	invB := r.sent(m.ID)
	seedBody := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 30_00}
	code, raw, _ = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", seedBody)
	if code != 200 {
		t.Fatalf("seed apply A: %d %s", code, raw)
	}
	storeLegacyAPIClaim(t, r, invA, seedBody, "a04-legacy-narrow-cross", raw)
	payID := domain.ID(decodeMap(t, raw)["id"].(string))
	if _, err := r.svc.ReversePayment(r.ctx, r.attorney, payID, "void source"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.VoidInvoice(r.ctx, r.attorney, invA.ID, "rebill"); err != nil {
		t.Fatal(err)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invB.ID)+"/apply-trust", seedBody, "Idempotency-Key", "a04-legacy-narrow-cross")
	if code != 409 {
		t.Fatalf("legacy URL key on invoice B after voiding A: %d %s %v, want 409", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("legacy URL key on invoice B wrote %d ledger rows", r.ledgerRows()-before)
	}
	code, raw, hdr = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", seedBody, "Idempotency-Key", "a04-legacy-narrow-cross")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("legacy URL retry of voided invoice A: %d %s %v", code, raw, hdr)
	}

	r.logTime(r.attorney, m.ID, "2026-06-04", 20, nil)
	invC := r.sent(m.ID)
	counter.invoiceRows, counter.idemRows, counter.invoiceBytes, counter.idemBytes = 0, 0, 0, 0
	form := url.Values{
		"funds":           {string(client) + "|" + string(r.account)},
		"amount":          {"20.00"},
		"idempotency_key": {"a04-html-fresh-narrow"},
	}
	code, loc := a.form(r.attorney, "/billing/invoices/"+string(invC.ID)+"/apply-trust", form, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("HTML fresh key apply: %d %s", code, loc)
	}
	if counter.invoiceRows != 0 || counter.idemRows != 0 || counter.invoiceBytes != 0 || counter.idemBytes != 0 {
		t.Fatalf("HTML fresh key loaded invoice rows=%d bytes=%d idempotency rows=%d bytes=%d, want 0",
			counter.invoiceRows, counter.invoiceBytes, counter.idemRows, counter.idemBytes)
	}

	r.logTime(r.attorney, m.ID, "2026-06-05", 20, nil)
	invD := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-06", 20, nil)
	invE := r.sent(m.ID)
	htmlForm := url.Values{
		"funds":           {string(client) + "|" + string(r.account)},
		"amount":          {"15.00"},
		"idempotency_key": {"a04-html-legacy-void-cross"},
	}
	code, loc = a.form(r.attorney, "/billing/invoices/"+string(invD.ID)+"/apply-trust", htmlForm, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("HTML seed apply D: %d %s", code, loc)
	}
	fields := map[string][]string{
		"amount":          {"15.00"},
		"funds":           {string(client) + "|" + string(r.account)},
		"idempotency_key": {"a04-html-legacy-void-cross"},
	}
	sent, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	htmlID := digest([]byte("form|" + string(r.attorney.UserID) + "|/billing/invoices/" + string(invD.ID) + "/apply-trust|a04-html-legacy-void-cross"))
	htmlBody, err := json.Marshal(map[string]domain.ID{"id": invD.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, htmlID, idemRecord{Fingerprint: digest(sent), Status: http.StatusSeeOther, Body: htmlBody}); err != nil {
		t.Fatal(err)
	}
	newHTML := digest([]byte("form|" + string(r.attorney.UserID) + "|" + applyTrustHTMLScope + "|a04-html-legacy-void-cross"))
	if err := r.svc.d.Store.Delete(r.ctx, kindIdem, newHTML); err != nil {
		t.Fatal(err)
	}
	paysD, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: invD.ID})
	if err != nil || len(paysD) == 0 {
		t.Fatalf("invoice D payments: %v %+v", err, paysD)
	}
	if _, err := r.svc.ReversePayment(r.ctx, r.attorney, paysD[0].ID, "void HTML source"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.VoidInvoice(r.ctx, r.attorney, invD.ID, "rebill HTML"); err != nil {
		t.Fatal(err)
	}
	htmlBefore := r.ledgerRows()
	code, loc = a.form(r.attorney, "/billing/invoices/"+string(invE.ID)+"/apply-trust", htmlForm, true)
	if code == 303 && !strings.Contains(loc, "error=") {
		t.Fatalf("HTML legacy URL key on invoice E after voiding D succeeded: %d %s", code, loc)
	}
	if r.ledgerRows() != htmlBefore {
		t.Fatalf("HTML legacy URL key on invoice E wrote %d ledger rows", r.ledgerRows()-htmlBefore)
	}
	code, loc = a.form(r.attorney, "/billing/invoices/"+string(invD.ID)+"/apply-trust", htmlForm, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("HTML legacy URL retry of voided invoice D: %d %s", code, loc)
	}
}

func TestPGApplyTrustLegacyReplayPreservesLargeIntegerCents(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Legacy replay large cents", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 80_00)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed apply: %d %s", code, raw)
	}
	legacy := legacyPaymentBody(t, raw)
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(legacy, &stored); err != nil {
		t.Fatal(err)
	}
	stored["amount_cents"] = json.RawMessage("9007199254740993")
	legacy, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", "a04-legacy-large-cents")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-large-cents")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("legacy large cents replay: %d %s %v", code, raw, hdr)
	}
	got := decodeExactMap(t, raw)
	const want int64 = 9007199254740993
	if exactInt(t, got["amount_cents"]) != want {
		t.Fatalf("top-level amount_cents rounded: %s", raw)
	}
	if exactInt(t, got["applied_cents"]) != want {
		t.Fatalf("applied_cents rounded: %s", raw)
	}
	pays, _ := got["payments"].([]any)
	if len(pays) != 1 {
		t.Fatalf("replay payments: %s", raw)
	}
	pay, _ := pays[0].(map[string]any)
	if exactInt(t, pay["amount_cents"]) != want {
		t.Fatalf("payments[0].amount_cents rounded: %s", raw)
	}
}

func TestPGApplyTrustLegacySplitReplayPreservesSiblingLargeIntegerCents(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Legacy split large sibling cents", "flat", 500_00, 0)
	r.expense(m.ID, 40_00, 0)
	inv := r.sent(m.ID)
	r.deposit(m.ID, client, 540_00)
	seedBody := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", seedBody)
	if code != 200 {
		t.Fatalf("seed split apply: %d %s", code, raw)
	}
	posted := decodeMap(t, raw)
	legacy := legacyPaymentBody(t, raw)
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(legacy, &stored); err != nil {
		t.Fatal(err)
	}
	stored["amount_cents"] = json.RawMessage("50000")
	legacy, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}

	pays, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv.ID})
	if err != nil || len(pays) != 2 {
		t.Fatalf("split payments: %v %+v", err, pays)
	}
	primary := domain.ID(posted["id"].(string))
	var sibling Payment
	for _, row := range pays {
		if row.ID != primary {
			sibling = row
		}
	}
	if sibling.ID.IsZero() {
		t.Fatal("missing split sibling")
	}
	const siblingCents int64 = 9007199254740993
	const feeCents int64 = 50000
	const totalCents int64 = 9007199254790993
	sibling.AmountCents = domain.Cents(siblingCents)
	sibling.CreatedAt = sibling.CreatedAt.Add(1200 * time.Millisecond)
	sibling.UpdatedAt = sibling.CreatedAt
	if err := r.svc.d.Store.Put(r.ctx, kindPayment, string(sibling.ID), sibling); err != nil {
		t.Fatal(err)
	}

	replayBody := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": totalCents}
	req, err := json.Marshal(replayBody)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	key := "a04-legacy-split-large-sibling-cents"
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", key)
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", replayBody, "Idempotency-Key", key)
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("legacy split large sibling cents replay: %d %s %v", code, raw, hdr)
	}
	if !bytes.Contains(raw, []byte(`"amount_cents":9007199254740993`)) {
		t.Fatalf("raw JSON lost sibling amount_cents 9007199254740993: %s", raw)
	}
	got := decodeExactMap(t, raw)
	if exactInt(t, got["applied_cents"]) != totalCents {
		t.Fatalf("applied_cents rounded: %s", raw)
	}
	replayed, _ := got["payments"].([]any)
	if len(replayed) != 2 {
		t.Fatalf("split replay payments: %s", raw)
	}
	fee, _ := replayed[0].(map[string]any)
	sib, _ := replayed[1].(map[string]any)
	if exactInt(t, fee["amount_cents"]) != feeCents {
		t.Fatalf("payments[0].amount_cents: %s", raw)
	}
	if exactInt(t, sib["amount_cents"]) != siblingCents {
		t.Fatalf("payments[1].amount_cents rounded: %s", raw)
	}
}

func TestPGApplyTrustLegacySplitReplayKeepsSiblingSnapshotAfterReverseOrRefund(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *realTrust, domain.ID)
	}{
		{"reverse", func(t *testing.T, r *realTrust, sibling domain.ID) {
			t.Helper()
			live, err := r.svc.payment(r.ctx, sibling)
			if err != nil {
				t.Fatal(err)
			}
			now := live.UpdatedAt.Add(time.Minute)
			live.Status, live.ReversedAt, live.ReverseReason, live.UpdatedAt = PayReversed, &now, "cost reversed", now
			if err := r.svc.d.Store.Put(r.ctx, kindPayment, string(sibling), live); err != nil {
				t.Fatal(err)
			}
		}},
		{"refund", func(t *testing.T, r *realTrust, sibling domain.ID) {
			t.Helper()
			live, err := r.svc.payment(r.ctx, sibling)
			if err != nil {
				t.Fatal(err)
			}
			live.RefundedCents = 10_00
			live.RefundState = RefundPartial
			live.UpdatedAt = live.UpdatedAt.Add(time.Minute)
			if err := r.svc.d.Store.Put(r.ctx, kindPayment, string(sibling), live); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := realTrustFx(t)
			a := newAPI(t, r.fx)
			m, client := r.matter("Legacy split sibling "+tc.name, "flat", 500_00, 0)
			r.expense(m.ID, 40_00, 0)
			inv := r.sent(m.ID)
			r.deposit(m.ID, client, 540_00)
			body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00}
			code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
			if code != 200 {
				t.Fatalf("seed split apply: %d %s", code, raw)
			}
			posted := decodeMap(t, raw)
			originalPays, _ := posted["payments"].([]any)
			if len(originalPays) != 2 {
				t.Fatalf("seed split payments: %s", raw)
			}
			originalSibling, _ := originalPays[1].(map[string]any)
			legacy := legacyPaymentBody(t, raw)
			req, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(req)
			key := "a04-legacy-split-sibling-" + tc.name
			id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", key)
			if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
				t.Fatal(err)
			}

			pays, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv.ID})
			if err != nil || len(pays) != 2 {
				t.Fatalf("split payments: %v %+v", err, pays)
			}
			var sibling Payment
			primary := domain.ID(posted["id"].(string))
			for _, row := range pays {
				if row.ID != primary {
					sibling = row
				}
			}
			if sibling.ID.IsZero() {
				t.Fatal("missing split sibling")
			}
			sibling.CreatedAt = sibling.CreatedAt.Add(1200 * time.Millisecond)
			sibling.UpdatedAt = sibling.CreatedAt
			if err := r.svc.d.Store.Put(r.ctx, kindPayment, string(sibling.ID), sibling); err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, r, sibling.ID)
			off := false
			if _, err := r.tr.UpdateAccount(r.ctx, r.admin, r.account, trust.AccountPatch{Active: &off}); err != nil {
				t.Fatal(err)
			}
			label := r.svc.TrustAccountLabel(r.ctx, r.account)
			if label == "" || label == string(r.account) {
				t.Fatalf("deactivated account label %q", label)
			}

			before := r.ledgerRows()
			code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", key)
			if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
				t.Fatalf("split replay after sibling %s: %d %s %v", tc.name, code, raw, hdr)
			}
			if r.ledgerRows() != before {
				t.Fatalf("split replay after sibling %s wrote %d extra ledger rows", tc.name, r.ledgerRows()-before)
			}
			got := decodeMap(t, raw)
			loadContract(t).check(t, "ApplyTrustResult", got)
			if got["applied_cents"] != float64(540_00) {
				t.Fatalf("split replay applied_cents after sibling %s: %s", tc.name, raw)
			}
			replayed, _ := got["payments"].([]any)
			if len(replayed) != 2 {
				t.Fatalf("split replay payments: %s", raw)
			}
			sib, _ := replayed[1].(map[string]any)
			if sib["status"] != PayCompleted {
				t.Fatalf("sibling status %v, want original posted %s: %s", sib["status"], PayCompleted, raw)
			}
			if sib["reversed_at"] != nil || sib["reverse_reason"] != nil || sib["reversal_entry_id"] != nil {
				t.Fatalf("sibling leaked reversal metadata: %s", raw)
			}
			if fmt.Sprint(sib["refunded_cents"]) != "0" || sib["refund_state"] != RefundNone {
				t.Fatalf("sibling leaked refund metadata: %s", raw)
			}
			if sib["updated_at"] != sib["created_at"] {
				t.Fatalf("sibling updated_at %v != created_at %v: %s", sib["updated_at"], sib["created_at"], raw)
			}
			if sib["trust_account_label"] != label {
				t.Fatalf("sibling trust_account_label %v, want deactivated label %q: %s", sib["trust_account_label"], label, raw)
			}
			if fmt.Sprint(sib["amount_cents"]) != fmt.Sprint(originalSibling["amount_cents"]) || sib["id"] != originalSibling["id"] {
				t.Fatalf("sibling identity changed: got %#v want %#v body %s", sib, originalSibling, raw)
			}
		})
	}
}

func TestPGApplyTrustAPIKeyWithRawFFByte(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("API key raw 0xff", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 200_00)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 40_00}
	key := "a04-api-\xff-fresh"
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", key)
	if code != 200 {
		t.Fatalf("fresh API key with 0xff: %d %s %v, want 200", code, raw, hdr)
	}
	if hdr.Get("Idempotent-Replay") == "true" {
		t.Fatal("fresh API key with 0xff must not be a replay")
	}

	before := r.ledgerRows()
	code, raw, hdr = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", key)
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("same-invoice replay of API key with 0xff: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("same-invoice replay of API key with 0xff wrote %d ledger rows", r.ledgerRows()-before)
	}

	r.logTime(r.attorney, m.ID, "2026-06-02", 20, nil)
	invB := r.sent(m.ID)
	code, raw, hdr = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invB.ID)+"/apply-trust", body, "Idempotency-Key", key)
	if code != 409 {
		t.Fatalf("cross-invoice retry of API key with 0xff: %d %s %v, want 409", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("cross-invoice retry of API key with 0xff wrote %d ledger rows", r.ledgerRows()-before)
	}

	r.logTime(r.attorney, m.ID, "2026-06-03", 20, nil)
	invA := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-04", 20, nil)
	invC := r.sent(m.ID)
	seedBody := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 30_00}
	code, raw, _ = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", seedBody)
	if code != 200 {
		t.Fatalf("seed apply A: %d %s", code, raw)
	}
	legacyKey := "a04-api-\xff-legacy"
	storeLegacyAPIClaim(t, r, invA, seedBody, legacyKey, raw)
	legacyBefore := r.ledgerRows()
	code, raw, hdr = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", seedBody, "Idempotency-Key", legacyKey)
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("legacy API key with 0xff retry of invoice A: %d %s %v", code, raw, hdr)
	}
	code, raw, hdr = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invC.ID)+"/apply-trust", seedBody, "Idempotency-Key", legacyKey)
	if code != 409 {
		t.Fatalf("legacy API key with 0xff on invoice C: %d %s %v, want 409", code, raw, hdr)
	}
	if r.ledgerRows() != legacyBefore {
		t.Fatalf("legacy API key with 0xff wrote %d ledger rows", r.ledgerRows()-legacyBefore)
	}
}

func TestPGApplyTrustHTMLFormKeyWithNULByte(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("HTML key NUL", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 200_00)
	form := url.Values{
		"funds":           {string(client) + "|" + string(r.account)},
		"amount":          {"20.00"},
		"idempotency_key": {"a04-html-\x00-fresh"},
	}
	if !strings.Contains(form.Encode(), "%00") {
		t.Fatalf("HTML form key did not encode as %%00: %s", form.Encode())
	}
	code, loc := a.form(r.attorney, "/billing/invoices/"+string(inv.ID)+"/apply-trust", form, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("fresh HTML form key with %%00: %d %s, want 303 success", code, loc)
	}

	r.logTime(r.attorney, m.ID, "2026-06-02", 20, nil)
	invA := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-03", 20, nil)
	invB := r.sent(m.ID)
	legacyKey := "a04-html-\x00-legacy"
	htmlForm := url.Values{
		"funds":           {string(client) + "|" + string(r.account)},
		"amount":          {"15.00"},
		"idempotency_key": {legacyKey},
	}
	code, loc = a.form(r.attorney, "/billing/invoices/"+string(invA.ID)+"/apply-trust", htmlForm, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("HTML seed apply A: %d %s", code, loc)
	}
	fields := map[string][]string{
		"amount":          {"15.00"},
		"funds":           {string(client) + "|" + string(r.account)},
		"idempotency_key": {legacyKey},
	}
	sent, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	htmlID := digest([]byte("form|" + string(r.attorney.UserID) + "|/billing/invoices/" + string(invA.ID) + "/apply-trust|" + legacyKey))
	htmlBody, err := json.Marshal(map[string]domain.ID{"id": invA.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, htmlID, idemRecord{Fingerprint: digest(sent), Status: http.StatusSeeOther, Body: htmlBody}); err != nil {
		t.Fatal(err)
	}
	newHTML := digest([]byte("form|" + string(r.attorney.UserID) + "|" + applyTrustHTMLScope + "|" + legacyKey))
	if err := r.svc.d.Store.Delete(r.ctx, kindIdem, newHTML); err != nil {
		t.Fatal(err)
	}

	htmlBefore := r.ledgerRows()
	code, loc = a.form(r.attorney, "/billing/invoices/"+string(invA.ID)+"/apply-trust", htmlForm, true)
	if code != 303 || strings.Contains(loc, "error=") || !strings.Contains(loc, "Already+saved") && !strings.Contains(loc, "Already%20saved") {
		t.Fatalf("legacy HTML key with \\x00 retry of invoice A: %d %s, want 303 already-saved notice", code, loc)
	}
	code, loc = a.form(r.attorney, "/billing/invoices/"+string(invB.ID)+"/apply-trust", htmlForm, true)
	if code != 303 || !strings.Contains(loc, "error=") {
		t.Fatalf("legacy HTML key with \\x00 on invoice B: %d %s, want 303 conflict", code, loc)
	}
	if !strings.Contains(loc, "already+sent+with+other+details") && !strings.Contains(loc, "already%20sent%20with%20other%20details") {
		t.Fatalf("legacy HTML key with \\x00 on invoice B missing conflict message: %s", loc)
	}
	if r.ledgerRows() != htmlBefore {
		t.Fatalf("legacy HTML key with \\x00 wrote %d ledger rows", r.ledgerRows()-htmlBefore)
	}
}

func originMainApplyTrustBody(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()
	posted := decodeMap(t, raw)
	legacy := map[string]any{}
	for k, v := range posted {
		if k == "payments" || k == "applied_cents" || k == "trust_account_label" {
			continue
		}
		legacy[k] = v
	}
	// origin/main paymentView cleared trust_account_id for operating payments,
	// including apply-trust transfers, and never emitted trust_account_label.
	legacy["trust_account_id"] = nil
	stored, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	saved := decodeMap(t, stored)
	if saved["trust_account_id"] != nil {
		t.Fatalf("origin/main-shaped body kept trust_account_id: %s", stored)
	}
	if _, ok := saved["trust_account_label"]; ok {
		t.Fatalf("origin/main-shaped body kept trust_account_label: %s", stored)
	}
	if _, ok := saved["payments"]; ok {
		t.Fatalf("origin/main-shaped body kept payments: %s", stored)
	}
	return stored
}

func requireTrustAccountString(t *testing.T, got map[string]any, field, wantID, wantLabel string, raw []byte) {
	t.Helper()
	if got[field] != wantID {
		t.Fatalf("%s %v, want %s: %s", field, got[field], wantID, raw)
	}
	label, ok := got["trust_account_label"].(string)
	if !ok || label == "" || label != wantLabel {
		t.Fatalf("trust_account_label %#v, want non-null string %q: %s", got["trust_account_label"], wantLabel, raw)
	}
}

func TestPGApplyTrustLegacyReplayRecoversOriginMainNullTrustAccount(t *testing.T) {
	for _, tc := range []struct {
		name   string
		split  bool
		mutate func(*testing.T, *realTrust, domain.ID)
	}{
		{name: "active"},
		{name: "deactivated", mutate: func(t *testing.T, r *realTrust, _ domain.ID) {
			t.Helper()
			off := false
			if _, err := r.tr.UpdateAccount(r.ctx, r.admin, r.account, trust.AccountPatch{Active: &off}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "reversed", mutate: func(t *testing.T, r *realTrust, payID domain.ID) {
			t.Helper()
			if _, err := r.svc.ReversePayment(r.ctx, r.attorney, payID, "posted in error"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "refunded", mutate: func(t *testing.T, r *realTrust, payID domain.ID) {
			t.Helper()
			live, err := r.svc.payment(r.ctx, payID)
			if err != nil {
				t.Fatal(err)
			}
			live.RefundedCents = 20_00
			live.RefundState = RefundPartial
			if err := r.svc.d.Store.Put(r.ctx, kindPayment, string(payID), live); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "split", split: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := realTrustFx(t)
			a := newAPI(t, r.fx)
			var inv Invoice
			var client domain.ID
			amount := 60_00
			if tc.split {
				m, c := r.matter("Origin/main split "+tc.name, "flat", 500_00, 0)
				client = c
				r.expense(m.ID, 40_00, 0)
				inv = r.sent(m.ID)
				r.deposit(m.ID, client, 540_00)
				amount = 540_00
			} else {
				m, c := r.matter("Origin/main replay "+tc.name, "hourly", 0, 0)
				client = c
				r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
				inv = r.sent(m.ID)
				r.depositOn(m.ID, client, r.account, 60_00)
			}
			body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": amount}
			code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
			if code != 200 {
				t.Fatalf("seed apply: %d %s", code, raw)
			}
			posted := decodeMap(t, raw)
			payID := domain.ID(posted["id"].(string))
			live, err := r.svc.payment(r.ctx, payID)
			if err != nil {
				t.Fatal(err)
			}
			if live.TrustAccountID != r.account {
				t.Fatalf("stored payment TrustAccountID %s, want %s", live.TrustAccountID, r.account)
			}
			if live.TrustEntryID.IsZero() {
				t.Fatal("stored payment missing TrustEntryID")
			}
			legacy := originMainApplyTrustBody(t, raw)
			saved := decodeMap(t, legacy)
			req, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(req)
			key := "a04-origin-main-null-" + tc.name
			id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", key)
			if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
				t.Fatal(err)
			}
			if tc.mutate != nil {
				tc.mutate(t, r, payID)
			}
			live, err = r.svc.payment(r.ctx, payID)
			if err != nil {
				t.Fatal(err)
			}
			if live.TrustAccountID != r.account {
				t.Fatalf("live payment lost TrustAccountID after mutation: %s", live.TrustAccountID)
			}
			label := r.svc.TrustAccountLabel(r.ctx, r.account)
			if label == "" || label == string(r.account) {
				t.Fatalf("trust account label %q", label)
			}

			before := r.ledgerRows()
			code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", key)
			if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
				t.Fatalf("origin/main replay: %d %s %v", code, raw, hdr)
			}
			if r.ledgerRows() != before {
				t.Fatalf("origin/main replay wrote %d extra ledger rows", r.ledgerRows()-before)
			}
			got := decodeMap(t, raw)
			loadContract(t).check(t, "ApplyTrustResult", got)
			requireTrustAccountString(t, got, "trust_account_id", string(r.account), label, raw)
			pays, _ := got["payments"].([]any)
			wantPays := 1
			if tc.split {
				wantPays = 2
			}
			if len(pays) != wantPays {
				t.Fatalf("replay payments: %s", raw)
			}
			primary, _ := pays[0].(map[string]any)
			requireTrustAccountString(t, primary, "trust_account_id", string(r.account), label, raw)
			for _, field := range []string{"status", "refunded_cents", "refund_state", "reversed_at", "reverse_reason", "reversal_entry_id", "amount_cents", "notes"} {
				if _, ok := saved[field]; !ok && field == "notes" {
					continue
				}
				if fmt.Sprint(got[field]) != fmt.Sprint(saved[field]) {
					t.Fatalf("replay changed saved %s: got %#v want %#v body %s", field, got[field], saved[field], raw)
				}
				if fmt.Sprint(primary[field]) != fmt.Sprint(saved[field]) {
					t.Fatalf("payments[0] changed saved %s: got %#v want %#v body %s", field, primary[field], saved[field], raw)
				}
			}
			if got["status"] != PayCompleted {
				t.Fatalf("replay status %v, want saved completed: %s", got["status"], raw)
			}
			if tc.split && got["applied_cents"] != float64(540_00) {
				t.Fatalf("split replay applied_cents: %s", raw)
			}
		})
	}
}

func requireEmptyTrustAccountLabel(t *testing.T, got map[string]any, raw []byte) {
	t.Helper()
	label, ok := got["trust_account_label"].(string)
	if !ok || label != "" {
		t.Fatalf("trust_account_label %#v, want empty string: %s", got["trust_account_label"], raw)
	}
}

func deleteTrustAccountRowKeepLedger(t *testing.T, r *realTrust) {
	t.Helper()
	if _, err := r.pool.Exec(`SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(`DELETE FROM trust_accounts WHERE id = $1`, string(r.account)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(`SET session_replication_role = origin`); err != nil {
		t.Fatal(err)
	}
	var accounts, ledger int
	if err := r.pool.QueryRow(`SELECT count(*) FROM trust_accounts WHERE id = $1`, string(r.account)).Scan(&accounts); err != nil {
		t.Fatal(err)
	}
	if err := r.pool.QueryRow(`SELECT count(*) FROM trust_ledger WHERE trust_account_id = $1`, string(r.account)).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if accounts != 0 {
		t.Fatalf("trust account row still present after delete")
	}
	if ledger == 0 {
		t.Fatal("trust ledger was removed with the account row")
	}
}

func TestPGApplyTrustLegacyReplayMissingAccountRowReturnsEmptyLabel(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Origin/main missing account row", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 60_00)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed apply: %d %s", code, raw)
	}
	posted := decodeMap(t, raw)
	payID := domain.ID(posted["id"].(string))
	live, err := r.svc.payment(r.ctx, payID)
	if err != nil {
		t.Fatal(err)
	}
	if live.TrustEntryID.IsZero() {
		t.Fatal("stored payment missing TrustEntryID")
	}
	var ledgerAccount string
	if err := r.pool.QueryRow(`SELECT trust_account_id FROM trust_ledger WHERE id = $1`, string(live.TrustEntryID)).Scan(&ledgerAccount); err != nil {
		t.Fatal(err)
	}
	if ledgerAccount != string(r.account) {
		t.Fatalf("ledger account %s, want %s", ledgerAccount, r.account)
	}
	legacy := originMainApplyTrustBody(t, raw)
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	key := "a04-origin-main-missing-account"
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", key)
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	deleteTrustAccountRowKeepLedger(t, r)
	if label := r.svc.TrustAccountLabel(r.ctx, r.account); label != string(r.account) {
		t.Fatalf("worklist TrustAccountLabel after missing row %q, want id fallback", label)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", key)
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("origin/main replay after missing account row: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("origin/main replay after missing account row wrote %d extra ledger rows", r.ledgerRows()-before)
	}
	got := decodeMap(t, raw)
	loadContract(t).check(t, "ApplyTrustResult", got)
	if got["trust_account_id"] != ledgerAccount {
		t.Fatalf("trust_account_id %v, want ledger account %s: %s", got["trust_account_id"], ledgerAccount, raw)
	}
	requireEmptyTrustAccountLabel(t, got, raw)
	pays, _ := got["payments"].([]any)
	if len(pays) != 1 {
		t.Fatalf("replay payments: %s", raw)
	}
	primary, _ := pays[0].(map[string]any)
	if primary["trust_account_id"] != ledgerAccount {
		t.Fatalf("payments[0].trust_account_id %v, want ledger account %s: %s", primary["trust_account_id"], ledgerAccount, raw)
	}
	requireEmptyTrustAccountLabel(t, primary, raw)
}

func TestPGApplyTrustLegacySplitReplayRecoversEmptyLiveTrustAccountID(t *testing.T) {
	for _, tc := range []struct {
		name         string
		clearFee     bool
		clearSibling bool
	}{
		{name: "fee", clearFee: true},
		{name: "sibling", clearSibling: true},
		{name: "both", clearFee: true, clearSibling: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := realTrustFx(t)
			a := newAPI(t, r.fx)
			m, client := r.matter("Legacy split empty account "+tc.name, "flat", 500_00, 0)
			r.expense(m.ID, 40_00, 0)
			inv := r.sent(m.ID)
			r.deposit(m.ID, client, 540_00)
			body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00}
			code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
			if code != 200 {
				t.Fatalf("seed split apply: %d %s", code, raw)
			}
			posted := decodeMap(t, raw)
			legacy := originMainApplyTrustBody(t, raw)
			req, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(req)
			key := "a04-legacy-split-empty-account-" + tc.name
			id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", key)
			if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
				t.Fatal(err)
			}

			pays, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv.ID})
			if err != nil || len(pays) != 2 {
				t.Fatalf("split payments: %v %+v", err, pays)
			}
			primaryID := domain.ID(posted["id"].(string))
			var fee, sibling Payment
			for _, row := range pays {
				if row.ID == primaryID {
					fee = row
				} else {
					sibling = row
				}
			}
			if fee.ID.IsZero() || sibling.ID.IsZero() {
				t.Fatal("missing split fee or sibling")
			}
			sibling.CreatedAt = sibling.CreatedAt.Add(1200 * time.Millisecond)
			sibling.UpdatedAt = sibling.CreatedAt
			if tc.clearSibling {
				if sibling.TrustEntryID.IsZero() {
					t.Fatal("sibling missing TrustEntryID")
				}
				sibling.TrustAccountID = ""
			}
			if err := r.svc.d.Store.Put(r.ctx, kindPayment, string(sibling.ID), sibling); err != nil {
				t.Fatal(err)
			}
			if tc.clearFee {
				if fee.TrustEntryID.IsZero() {
					t.Fatal("fee payment missing TrustEntryID")
				}
				fee.TrustAccountID = ""
				if err := r.svc.d.Store.Put(r.ctx, kindPayment, string(fee.ID), fee); err != nil {
					t.Fatal(err)
				}
			}
			liveFee, err := r.svc.payment(r.ctx, fee.ID)
			if err != nil {
				t.Fatal(err)
			}
			liveSibling, err := r.svc.payment(r.ctx, sibling.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.clearFee && !liveFee.TrustAccountID.IsZero() {
				t.Fatalf("fee TrustAccountID still %s", liveFee.TrustAccountID)
			}
			if tc.clearSibling && !liveSibling.TrustAccountID.IsZero() {
				t.Fatalf("sibling TrustAccountID still %s", liveSibling.TrustAccountID)
			}
			label := r.svc.TrustAccountLabel(r.ctx, r.account)
			if label == "" || label == string(r.account) {
				t.Fatalf("trust account label %q", label)
			}

			before := r.ledgerRows()
			code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", key)
			if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
				t.Fatalf("split replay with empty live TrustAccountID: %d %s %v", code, raw, hdr)
			}
			if r.ledgerRows() != before {
				t.Fatalf("split replay with empty live TrustAccountID wrote %d extra ledger rows", r.ledgerRows()-before)
			}
			got := decodeMap(t, raw)
			loadContract(t).check(t, "ApplyTrustResult", got)
			if got["applied_cents"] != float64(540_00) {
				t.Fatalf("split replay applied_cents: %s", raw)
			}
			replayed, _ := got["payments"].([]any)
			if len(replayed) != 2 {
				t.Fatalf("split replay payments: %s", raw)
			}
			requireTrustAccountString(t, got, "trust_account_id", string(r.account), label, raw)
			feeView, _ := replayed[0].(map[string]any)
			sibView, _ := replayed[1].(map[string]any)
			requireTrustAccountString(t, feeView, "trust_account_id", string(r.account), label, raw)
			requireTrustAccountString(t, sibView, "trust_account_id", string(r.account), label, raw)
			if fmt.Sprint(feeView["amount_cents"]) != "50000" || fmt.Sprint(sibView["amount_cents"]) != "4000" {
				t.Fatalf("split replay amounts: %s", raw)
			}
		})
	}
}

func TestPGFindHashedIdemBinaryKeyParityWithMemory(t *testing.T) {
	r := realTrustFx(t)
	mem := NewMemory()
	pg := NewPostgres(r.pool)
	invA, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	invB, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	utf8ID := domain.ID("inv-café-测试")
	for _, st := range []Store{mem, pg} {
		for _, id := range []domain.ID{invA, invB, utf8ID} {
			inv := Invoice{Status: StatusSent, DueOn: "2026-06-30"}
			inv.ID = id
			inv.Number = "PARITY-" + string(id)
			inv.IssuedOn = "2026-06-01"
			if err := st.Put(r.ctx, kindInvoice, string(id), inv); err != nil {
				t.Fatal(err)
			}
		}
	}

	cases := []struct {
		name, prefix, suffix, skip, match string
	}{
		{"nul-in-suffix", "form|user|/billing/invoices/", "/apply-trust|a04-\x00-key", string(invB), string(invA)},
		{"ff-in-suffix", "user|token|POST|/api/v1/invoices/", "/apply-trust|a04-\xff-key", string(invB), string(invA)},
		{"nul-and-ff", "pre\x00fix", "suf\xffix", string(invB), string(invA)},
		{"empty-prefix", "", "/apply-trust|empty-prefix", string(invB), string(invA)},
		{"empty-suffix", "form|user|/billing/invoices/", "", string(invB), string(invA)},
		{"utf8-invoice", "pre\xff", "suf\x00", string(invB), string(utf8ID)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := digest([]byte(tc.prefix + tc.match + tc.suffix))
			body := []byte(`{"fingerprint":"parity-` + tc.name + `","status":200,"body":{"ok":true}}`)
			for _, st := range []Store{mem, pg} {
				if err := st.Put(r.ctx, kindIdem, id, json.RawMessage(body)); err != nil {
					t.Fatal(err)
				}
			}
			memID, memBody, memFound, memErr := mem.FindHashedIdem(r.ctx, tc.prefix, tc.suffix, tc.skip)
			pgID, pgBody, pgFound, pgErr := pg.FindHashedIdem(r.ctx, tc.prefix, tc.suffix, tc.skip)
			if memErr != nil {
				t.Fatalf("memory lookup: %v", memErr)
			}
			if pgErr != nil {
				t.Fatalf("postgres lookup: %v", pgErr)
			}
			if memFound != pgFound || memID != pgID || !bytes.Equal(memBody, pgBody) {
				t.Fatalf("parity mismatch: memory found=%v id=%q body=%q; postgres found=%v id=%q body=%q",
					memFound, memID, memBody, pgFound, pgID, pgBody)
			}
			if !pgFound || pgID != id {
				t.Fatalf("postgres lookup found=%v id=%q, want %q", pgFound, pgID, id)
			}
			missID, missBody, missFound, missErr := pg.FindHashedIdem(r.ctx, tc.prefix, tc.suffix, tc.match)
			if missErr != nil {
				t.Fatal(missErr)
			}
			if tc.match != string(utf8ID) && (missFound || missID != "" || len(missBody) != 0) {
				t.Fatalf("skipping the matching invoice returned id=%q body=%d found=%v", missID, len(missBody), missFound)
			}
		})
	}
}

type countingAllAccounts struct {
	*TrustLink
	n int
}

func (c *countingAllAccounts) AllAccounts(ctx context.Context, p domain.Principal) ([]TrustAccount, error) {
	c.n++
	return c.TrustLink.AllAccounts(ctx, p)
}

func wrapAllAccounts(t *testing.T, r *realTrust) *countingAllAccounts {
	t.Helper()
	link, ok := r.svc.d.Trust.(*TrustLink)
	if !ok {
		t.Fatalf("trust seam %T, want *TrustLink", r.svc.d.Trust)
	}
	c := &countingAllAccounts{TrustLink: link}
	r.svc.d.Trust = c
	return c
}

func paymentListRows(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	got := decodeMap(t, raw)
	rows, _ := got["data"].([]any)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		m, _ := row.(map[string]any)
		out = append(out, m)
	}
	return out
}

func TestPGPaymentListLoadsTrustAccountLabelsOnce(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	second, err := r.tr.CreateAccount(r.ctx, r.admin, trust.AccountInput{Bank: "Synthetic Bank", Name: "Second IOLTA", IOLTA: true, LastFour: "7777"}, "")
	if err != nil {
		t.Fatal(err)
	}
	m, client := r.matter("Label batch list", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 40, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 800_00)
	r.depositOn(m.ID, client, second.ID, 20_00)
	want := map[string]string{}
	for i := 0; i < 25; i++ {
		pay, _, err := r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, r.account, 20_00)
		if err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
		want[string(pay.ID)] = r.svc.TrustAccountLabel(r.ctx, r.account)
	}
	closed, _, err := r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, second.ID, 20_00)
	if err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := r.tr.UpdateAccount(r.ctx, r.admin, second.ID, trust.AccountPatch{Active: &off}); err != nil {
		t.Fatal(err)
	}
	closedLabel := r.svc.TrustAccountLabel(r.ctx, second.ID)
	if closedLabel == "" || closedLabel == string(second.ID) {
		t.Fatalf("deactivated account label %q", closedLabel)
	}
	want[string(closed.ID)] = closedLabel

	counter := wrapAllAccounts(t, r)
	code, raw, _ := a.do(r.attorney, http.MethodGet, "/api/v1/payments?limit=200", nil)
	if code != 200 {
		t.Fatalf("GET payments: %d %s", code, raw)
	}
	if counter.n > 1 {
		t.Fatalf("payment list called AllAccounts %d times, want at most 1", counter.n)
	}
	if counter.n == 0 {
		t.Fatal("payment list with trust payments never loaded account labels")
	}
	seen := 0
	for _, row := range paymentListRows(t, raw) {
		id, _ := row["id"].(string)
		label, _ := row["trust_account_label"].(string)
		if expect, ok := want[id]; ok {
			seen++
			if label != expect {
				t.Fatalf("payment %s trust_account_label %q, want %q: %s", id, label, expect, raw)
			}
		}
		if acct, _ := row["trust_account_id"].(string); acct != "" && label == "" {
			t.Fatalf("trust payment missing label: %s", raw)
		}
	}
	if seen != len(want) {
		t.Fatalf("listed %d labeled trust payments, want %d: %s", seen, len(want), raw)
	}

	counter.n = 0
	code, raw, _ = a.do(r.attorney, http.MethodGet, "/api/v1/payments?invoice_id="+string(inv.ID)+"&limit=200", nil)
	if code != 200 {
		t.Fatalf("GET invoice payments: %d %s", code, raw)
	}
	if counter.n > 1 {
		t.Fatalf("invoice payment list called AllAccounts %d times, want at most 1", counter.n)
	}
	for _, row := range paymentListRows(t, raw) {
		id, _ := row["id"].(string)
		if expect, ok := want[id]; ok {
			if label, _ := row["trust_account_label"].(string); label != expect {
				t.Fatalf("invoice payment %s label %q, want %q", id, label, expect)
			}
		}
	}

	counter.n = 0
	pageCode, paymentsPage := a.page(r.attorney, "/billing/payments")
	if pageCode != 200 {
		t.Fatalf("HTML payments: %d", pageCode)
	}
	if counter.n > 1 {
		t.Fatalf("HTML payment list called AllAccounts %d times, want at most 1", counter.n)
	}
	if !strings.Contains(paymentsPage, want[string(closed.ID)]) {
		t.Fatalf("HTML payments missing deactivated label %q", closedLabel)
	}

	counter.n = 0
	invCode, invoicePage := a.page(r.attorney, "/billing/invoices/"+string(inv.ID))
	if invCode != 200 {
		t.Fatalf("HTML invoice: %d", invCode)
	}
	if counter.n > 1 {
		t.Fatalf("HTML invoice detail called AllAccounts %d times, want at most 1", counter.n)
	}
	if !strings.Contains(invoicePage, closedLabel) {
		t.Fatalf("HTML invoice missing deactivated label %q", closedLabel)
	}
}

func TestPGOperatingPaymentListSkipsTrustAccountLabels(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Operating only list", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	for i := 0; i < 3; i++ {
		if _, err := r.svc.CreatePayment(r.ctx, r.staff, PaymentInput{ContactID: client, MatterID: m.ID, AmountCents: 10_00,
			Destination: DestOperating, Method: "check", InvoiceID: inv.ID}); err != nil {
			t.Fatal(err)
		}
	}
	counter := wrapAllAccounts(t, r)
	code, raw, _ := a.do(r.attorney, http.MethodGet, "/api/v1/payments?limit=200", nil)
	if code != 200 {
		t.Fatalf("GET operating payments: %d %s", code, raw)
	}
	if counter.n != 0 {
		t.Fatalf("operating-only payment list called AllAccounts %d times, want 0", counter.n)
	}
	for _, row := range paymentListRows(t, raw) {
		if acct, _ := row["trust_account_id"].(string); acct != "" {
			t.Fatalf("operating payment carried trust_account_id: %s", raw)
		}
	}
	pageCode, _ := a.page(r.attorney, "/billing/payments")
	if pageCode != 200 {
		t.Fatalf("HTML operating payments: %d", pageCode)
	}
	if counter.n != 0 {
		t.Fatalf("operating-only HTML payment list called AllAccounts %d times, want 0", counter.n)
	}
}

func TestPGOpenInvoiceOperatingPaymentSkipsTrustAccountLabels(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Open invoice operating only", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	if _, err := r.svc.CreatePayment(r.ctx, r.staff, PaymentInput{ContactID: client, MatterID: m.ID, AmountCents: 10_00,
		Destination: DestOperating, Method: "check", InvoiceID: inv.ID}); err != nil {
		t.Fatal(err)
	}
	live, err := r.svc.Invoice(r.ctx, r.attorney, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !live.Open() {
		t.Fatalf("invoice status %s, want open after a partial operating payment", live.Status)
	}
	if held := r.heldOn(m.ID, client, r.account); held != 0 {
		t.Fatalf("trust funds %d, want 0", held)
	}

	counter := wrapAllAccounts(t, r)
	pageCode, invoicePage := a.page(r.attorney, "/billing/invoices/"+string(inv.ID))
	if pageCode != 200 {
		t.Fatalf("HTML invoice: %d", pageCode)
	}
	if counter.n != 0 {
		t.Fatalf("open invoice with an operating payment and no trust funds called AllAccounts %d times, want 0", counter.n)
	}
	if !strings.Contains(invoicePage, inv.Number) {
		t.Fatalf("HTML invoice missing number %s", inv.Number)
	}
}

func TestPGApplyTrustSplitLoadsTrustAccountLabelsOnce(t *testing.T) {
	splitInvoice := func(t *testing.T, r *realTrust, name string) (Invoice, domain.ID) {
		t.Helper()
		m, client := r.matter(name, "flat", 500_00, 0)
		r.expense(m.ID, 40_00, 0)
		inv := r.sent(m.ID)
		r.deposit(m.ID, client, 540_00)
		return inv, client
	}

	t.Run("direct without claim", func(t *testing.T) {
		r := realTrustFx(t)
		inv, client := splitInvoice(t, r, "Direct split no claim")
		counter := wrapAllAccounts(t, r)
		res, err := r.svc.ApplyTrustResultOn(context.Background(), r.attorney, inv.ID, client, r.account, 540_00, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Payments) != 2 {
			t.Fatalf("direct split payments %d, want 2", len(res.Payments))
		}
		if counter.n > 1 {
			t.Fatalf("direct ApplyTrustResultOn without a claim called AllAccounts %d times, want at most 1", counter.n)
		}
	})

	t.Run("direct with claim", func(t *testing.T) {
		r := realTrustFx(t)
		inv, client := splitInvoice(t, r, "Direct split with claim")
		counter := wrapAllAccounts(t, r)
		ctx := context.WithValue(context.Background(), idemClaimKey{}, &idemClaim{ID: "a04-direct-split-claim", Fingerprint: "direct-split"})
		res, err := r.svc.ApplyTrustResultOn(ctx, r.attorney, inv.ID, client, r.account, 540_00, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Payments) != 2 {
			t.Fatalf("direct split payments %d, want 2", len(res.Payments))
		}
		if counter.n > 1 {
			t.Fatalf("direct ApplyTrustResultOn with a claim called AllAccounts %d times, want at most 1", counter.n)
		}
		var stored idemRecord
		if err := r.svc.d.Store.Get(r.ctx, kindIdem, "a04-direct-split-claim", &stored); err != nil {
			t.Fatal(err)
		}
		got := decodeMap(t, stored.Body)
		if label, _ := got["trust_account_label"].(string); label == "" {
			t.Fatalf("claimed split body missing trust_account_label: %s", stored.Body)
		}
		pays, _ := got["payments"].([]any)
		if len(pays) != 2 {
			t.Fatalf("claimed split payments: %s", stored.Body)
		}
	})

	t.Run("http", func(t *testing.T) {
		r := realTrustFx(t)
		a := newAPI(t, r.fx)
		inv, client := splitInvoice(t, r, "HTTP split labels")
		counter := wrapAllAccounts(t, r)
		body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00}
		code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
		if code != 200 {
			t.Fatalf("HTTP split apply: %d %s", code, raw)
		}
		if counter.n > 1 {
			t.Fatalf("HTTP apply-trust split called AllAccounts %d times, want at most 1", counter.n)
		}
		got := decodeMap(t, raw)
		if label, _ := got["trust_account_label"].(string); label == "" {
			t.Fatalf("HTTP split missing trust_account_label: %s", raw)
		}
		pays, _ := got["payments"].([]any)
		if len(pays) != 2 {
			t.Fatalf("HTTP split payments: %s", raw)
		}
	})

	t.Run("http keyed", func(t *testing.T) {
		r := realTrustFx(t)
		a := newAPI(t, r.fx)
		inv, client := splitInvoice(t, r, "HTTP split labels keyed")
		counter := wrapAllAccounts(t, r)
		body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00}
		code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-http-split-labels")
		if code != 200 {
			t.Fatalf("HTTP keyed split apply: %d %s", code, raw)
		}
		if counter.n > 1 {
			t.Fatalf("HTTP keyed apply-trust split called AllAccounts %d times, want at most 1", counter.n)
		}
		got := decodeMap(t, raw)
		if label, _ := got["trust_account_label"].(string); label == "" {
			t.Fatalf("HTTP keyed split missing trust_account_label: %s", raw)
		}
		pays, _ := got["payments"].([]any)
		if len(pays) != 2 {
			t.Fatalf("HTTP keyed split payments: %s", raw)
		}
	})
}
