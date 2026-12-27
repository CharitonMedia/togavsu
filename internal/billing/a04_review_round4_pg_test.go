package billing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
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
