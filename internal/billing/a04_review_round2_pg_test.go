package billing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPGApplyTrustIdempotencyKeyRefusesDifferentInvoice(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Idem two invoices", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv1 := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-02", 20, nil)
	inv2 := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 200_00)

	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv1.ID)+"/apply-trust", body, "Idempotency-Key", "a04-cross-invoice")
	if code != 200 {
		t.Fatalf("first apply: %d %s", code, raw)
	}
	if hdr.Get("Idempotent-Replay") == "true" {
		t.Fatal("first apply must not be a replay")
	}
	code, raw, hdr = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv1.ID)+"/apply-trust", body, "Idempotency-Key", "a04-cross-invoice")
	if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("same invoice replay: %d %s %v", code, raw, hdr)
	}
	code, raw, _ = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv1.ID)+"/apply-trust",
		map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 50_00}, "Idempotency-Key", "a04-cross-invoice")
	if code != 409 {
		t.Fatalf("same invoice different payload: %d %s, want 409", code, raw)
	}
	code, raw, _ = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv2.ID)+"/apply-trust", body, "Idempotency-Key", "a04-cross-invoice")
	if code != 409 {
		t.Fatalf("same key on a different invoice: %d %s, want 409", code, raw)
	}
	if r.ledgerRows() != before+1 {
		t.Fatalf("cross-invoice reuse wrote %d ledger rows, want 1", r.ledgerRows()-before)
	}
	pays1, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv1.ID})
	if err != nil || len(pays1) != 1 {
		t.Fatalf("invoice A payments: %v %+v", err, pays1)
	}
	pays2, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv2.ID})
	if err != nil || len(pays2) != 0 {
		t.Fatalf("invoice B payments: %v %+v", err, pays2)
	}

	r.logTime(r.attorney, m.ID, "2026-06-03", 20, nil)
	inv3 := r.sent(m.ID)
	r.logTime(r.attorney, m.ID, "2026-06-04", 20, nil)
	inv4 := r.sent(m.ID)
	htmlBefore := r.ledgerRows()
	form := url.Values{
		"funds":           {string(client) + "|" + string(r.account)},
		"amount":          {"60.00"},
		"idempotency_key": {"a04-html-cross-invoice"},
	}
	code, loc := a.form(r.attorney, "/billing/invoices/"+string(inv3.ID)+"/apply-trust", form, true)
	if code != 303 || strings.Contains(loc, "error=") {
		t.Fatalf("HTML first apply: %d %s", code, loc)
	}
	code, loc = a.form(r.attorney, "/billing/invoices/"+string(inv4.ID)+"/apply-trust", form, true)
	if code == 303 && !strings.Contains(loc, "error=") {
		t.Fatalf("HTML same key on a different invoice succeeded: %d %s", code, loc)
	}
	if r.ledgerRows() != htmlBefore+1 {
		t.Fatalf("HTML cross-invoice reuse wrote %d ledger rows, want 1", r.ledgerRows()-htmlBefore)
	}
}

func TestPGGetApplyTrustForbidsClientOnlySession(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, contact := r.matter("Client apply-trust read", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, contact, r.account, 80_00)

	cl := person(r.id(), domain.RoleClient)
	enc, _ := domain.MarshalRoles(cl.Roles)
	if err := r.pm.PutUser(r.ctx, domain.User{Meta: domain.Meta{ID: cl.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact}); err != nil {
		t.Fatal(err)
	}
	a.who[cl.UserID] = cl

	code, raw, _ := a.do(cl, http.MethodGet, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", nil)
	if code != 403 {
		t.Fatalf("client-only GET apply-trust: %d %s, want 403", code, raw)
	}
	code, raw, _ = a.do(r.attorney, http.MethodGet, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", nil)
	if code != 200 {
		t.Fatalf("attorney GET apply-trust: %d %s", code, raw)
	}
	code, raw, _ = a.do(r.accountant, http.MethodGet, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", nil)
	if code != 200 {
		t.Fatalf("accountant GET apply-trust: %d %s", code, raw)
	}

	_, otherContact := r.matter("Unrelated client matter", "hourly", 0, 0)
	stranger := person(r.id(), domain.RoleClient)
	if err := r.pm.PutUser(r.ctx, domain.User{Meta: domain.Meta{ID: stranger.UserID}, Name: "Stranger", Roles: enc, Active: true, ContactID: otherContact}); err != nil {
		t.Fatal(err)
	}
	a.who[stranger.UserID] = stranger
	code, raw, _ = a.do(stranger, http.MethodGet, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", nil)
	if code != 403 && code != 404 {
		t.Fatalf("unrelated client GET apply-trust: %d %s, want denied", code, raw)
	}
}

func TestPGApplyTrustReplaysLegacyPaymentBody(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	c := loadContract(t)

	replay := func(scope, key string) {
		t.Helper()
		m, client := r.matter("Legacy replay "+scope, "hourly", 0, 0)
		r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
		inv := r.sent(m.ID)
		r.depositOn(m.ID, client, r.account, 80_00)
		body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
		code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
		if code != 200 {
			t.Fatalf("seed apply: %d %s", code, raw)
		}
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
		req, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(req)
		path := "/api/v1/invoices/" + string(inv.ID) + "/apply-trust"
		if scope == "new" {
			path = "/api/v1/invoices/{invoice_id}/apply-trust"
		}
		id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, path, key)
		if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: stored}); err != nil {
			t.Fatal(err)
		}
		before := r.ledgerRows()
		code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", key)
		if code != 200 || hdr.Get("Idempotent-Replay") != "true" {
			t.Fatalf("%s replay: %d %s %v", scope, code, raw, hdr)
		}
		if r.ledgerRows() != before {
			t.Fatalf("%s replay wrote %d extra ledger rows", scope, r.ledgerRows()-before)
		}
		got := decodeMap(t, raw)
		c.check(t, "ApplyTrustResult", got)
		pays, _ := got["payments"].([]any)
		if len(pays) == 0 {
			t.Fatalf("%s replay missing payments: %s", scope, raw)
		}
		if got["applied_cents"] == nil {
			t.Fatalf("%s replay missing applied_cents: %s", scope, raw)
		}
		label, _ := got["trust_account_label"].(string)
		if label == "" {
			t.Fatalf("%s replay missing trust_account_label: %s", scope, raw)
		}
	}

	replay("legacy", "a04-legacy-concrete")
	replay("new", "a04-legacy-new-scope")
}

func TestPGApplyTrustReplaysLegacySplitPaymentBody(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Legacy split replay", "flat", 500_00, 0)
	r.expense(m.ID, 40_00, 0)
	inv := r.sent(m.ID)
	r.deposit(m.ID, client, 540_00)
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00}
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body)
	if code != 200 {
		t.Fatalf("seed split apply: %d %s", code, raw)
	}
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
	req, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(req)
	id := IdemID(r.attorney.UserID, r.attorney.TokenID, r.attorney.ModuleID, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", "a04-legacy-split")
	if err := r.svc.d.Store.Put(r.ctx, kindIdem, id, idemRecord{Fingerprint: hex.EncodeToString(sum[:]), Status: http.StatusOK, Body: stored}); err != nil {
		t.Fatal(err)
	}
	before := r.ledgerRows()
	code, raw, hdr := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-legacy-split")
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
	if label, _ := got["trust_account_label"].(string); label == "" {
		t.Fatalf("split replay missing trust_account_label: %s", raw)
	}
}
