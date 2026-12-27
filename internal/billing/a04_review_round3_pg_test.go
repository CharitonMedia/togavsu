package billing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPGApplyTrustLegacyURLKeyRefusesDifferentInvoice(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Legacy URL two invoices", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	invA := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-02", 20, nil)
	invB := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 200_00)

	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed apply A: %d %s", code, raw)
	}
	legacy := legacyPaymentBody(t, raw)
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", "a04-legacy-url-cross")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invB.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-url-cross")
	if code != 409 {
		t.Fatalf("legacy URL key on invoice B: %d %s %v, want 409", code, raw, hdr)
	}
	if hdr.Get("Idempotent-Replay") == "true" {
		t.Fatalf("legacy URL key on invoice B replayed: %s", raw)
	}
	if r.ledgerRows() != before {
		t.Fatalf("legacy URL key on invoice B wrote %d ledger rows", r.ledgerRows()-before)
	}
	paysB, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: invB.ID})
	if err != nil || len(paysB) != 0 {
		t.Fatalf("invoice B payments: %v %+v", err, paysB)
	}

	code, raw, hdr = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-url-cross")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("legacy URL retry of invoice A: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("legacy URL retry of invoice A wrote %d ledger rows", r.ledgerRows()-before)
	}

	r.logTime(r.attorney, m.ID, "2026-06-03", 20, nil)
	invC := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-04", 20, nil)
	invD := r.sent(m.ID)
	form := url.Values{
		"funds":           {string(client) + "|" + string(r.account)},
		"amount":          {"60.00"},
		"idempotency_key": {"a04-html-legacy-url-cross"},
	}
	htmlBefore := r.ledgerRows()
	code, loc := a.form(r.attorney, "/billing/invoices/"+string(invC.ID)+"/apply-trust", form, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("HTML seed apply C: %d %s", code, loc)
	}
	fields := map[string][]string{
		"amount":          {"60.00"},
		"funds":           {string(client) + "|" + string(r.account)},
		"idempotency_key": {"a04-html-legacy-url-cross"},
	}
	sent, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	htmlID := digest([]byte("form|" + string(r.attorney.UserID) + "|/billing/invoices/" + string(invC.ID) + "/apply-trust|a04-html-legacy-url-cross"))
	htmlBody, err := json.Marshal(map[string]domain.ID{"id": invC.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, htmlID, idemRecord{Fingerprint: digest(sent), Status: http.StatusSeeOther, Body: htmlBody}); err != nil {
		t.Fatal(err)
	}
	// Drop the new-scope HTML claim written by the seed post so lookup has to use the legacy URL row.
	newHTML := digest([]byte("form|" + string(r.attorney.UserID) + "|" + applyTrustHTMLScope + "|a04-html-legacy-url-cross"))
	if err := r.svc.d.Store.Delete(r.ctx, kindIdem, newHTML); err != nil {
		t.Fatal(err)
	}

	htmlBefore = r.ledgerRows()
	code, loc = a.form(r.attorney, "/billing/invoices/"+string(invD.ID)+"/apply-trust", form, true)
	if code == 303 && !strings.Contains(loc, "error=") {
		t.Fatalf("HTML legacy URL key on invoice D succeeded: %d %s", code, loc)
	}
	if r.ledgerRows() != htmlBefore {
		t.Fatalf("HTML legacy URL key on invoice D wrote %d ledger rows", r.ledgerRows()-htmlBefore)
	}
	paysD, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: invD.ID})
	if err != nil || len(paysD) != 0 {
		t.Fatalf("invoice D payments: %v %+v", err, paysD)
	}

	code, loc = a.form(r.attorney, "/billing/invoices/"+string(invC.ID)+"/apply-trust", form, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("HTML legacy URL retry of invoice C: %d %s", code, loc)
	}
	if r.ledgerRows() != htmlBefore {
		t.Fatalf("HTML legacy URL retry of invoice C wrote %d ledger rows", r.ledgerRows()-htmlBefore)
	}
}

func TestPGApplyTrustLegacyBodyFingerprintRefusesDifferentInvoice(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Legacy body fingerprint two invoices", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	invA := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-02", 20, nil)
	invB := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 200_00)

	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invA.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed apply A: %d %s", code, raw)
	}
	posted := decodeMap(t, raw)
	legacy := legacyPaymentBody(t, raw)
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, applyTrustAPIScope, "a04-legacy-body-cross")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(invB.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-body-cross")
	if code != 409 {
		t.Fatalf("legacy body fingerprint on invoice B: %d %s %v, want 409", code, raw, hdr)
	}
	if hdr.Get("Idempotent-Replay") == "true" {
		t.Fatalf("legacy body fingerprint on invoice B replayed: %s", raw)
	}
	got := decodeMap(t, raw)
	if got["invoice_id"] == posted["invoice_id"] {
		t.Fatalf("invoice B replayed invoice A's invoice_id: %s", raw)
	}
	if r.ledgerRows() != before {
		t.Fatalf("legacy body fingerprint on invoice B wrote %d ledger rows", r.ledgerRows()-before)
	}
	paysB, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: invB.ID})
	if err != nil || len(paysB) != 0 {
		t.Fatalf("invoice B payments: %v %+v", err, paysB)
	}
}

func TestPGApplyTrustLegacyReplayKeepsSeparatePaymentsApart(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Separate fee and cost payments", "flat", 500_00, 0)
	r.expense(m.ID, 40_00, 0)
	inv := r.sent(m.ID)
	if inv.BalanceDueCents != 540_00 {
		t.Fatalf("invoice balance %d, want 540.00", inv.BalanceDueCents)
	}
	r.deposit(m.ID, client, 540_00)

	feeBody := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 500_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", feeBody)
	if code != 200 {
		t.Fatalf("seed fee apply: %d %s", code, raw)
	}
	feePosted := decodeMap(t, raw)
	r.now = r.now.Add(200 * time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	costBody := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 40_00}
	code, raw, _ = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", costBody)
	if code != 200 {
		t.Fatalf("seed cost apply: %d %s", code, raw)
	}

	legacy := legacyPaymentBody(t, mustJSON(t, feePosted))
	req, err := json.Marshal(feeBody)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", "a04-legacy-separate")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}

	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", feeBody, "Idempotency-Key", "a04-legacy-separate")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("separate fee replay: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("separate fee replay wrote %d extra ledger rows", r.ledgerRows()-before)
	}
	got := decodeMap(t, raw)
	loadContract(t).check(t, "ApplyTrustResult", got)
	pays, _ := got["payments"].([]any)
	if len(pays) != 1 {
		t.Fatalf("separate fee replay grouped another payment: %s", raw)
	}
	if got["applied_cents"] != float64(500_00) {
		t.Fatalf("separate fee replay applied_cents: %s", raw)
	}
}

func TestPGApplyTrustLegacyReplayKeepsSingleRequestSplit(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Single request split replay", "flat", 500_00, 0)
	r.expense(m.ID, 40_00, 0)
	inv := r.sent(m.ID)
	r.deposit(m.ID, client, 540_00)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed split apply: %d %s", code, raw)
	}
	legacy := legacyPaymentBody(t, raw)
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", "a04-legacy-split-exact")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: legacy}); err != nil {
		t.Fatal(err)
	}
	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-split-exact")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("split replay: %d %s %v", code, raw, hdr)
	}
	if r.ledgerRows() != before {
		t.Fatalf("split replay wrote %d extra ledger rows", r.ledgerRows()-before)
	}
	got := decodeMap(t, raw)
	loadContract(t).check(t, "ApplyTrustResult", got)
	pays, _ := got["payments"].([]any)
	if len(pays) != 2 {
		t.Fatalf("split replay payments: %s", raw)
	}
	if got["applied_cents"] != float64(540_00) {
		t.Fatalf("split replay applied_cents: %s", raw)
	}
}

func legacyPaymentBody(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()
	posted := decodeMap(t, raw)
	legacy := map[string]any{}
	for k, v := range posted {
		if k == "payments" || k == "applied_cents" || k == "trust_account_label" {
			continue
		}
		legacy[k] = v
	}
	stored, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
