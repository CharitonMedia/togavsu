package billing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Apply-trust idempotency is scoped to the action, not the concrete invoice URL, so one
// Idempotency-Key cannot post the same payload to two invoices. The invoice id is part of
// the request fingerprint. Records saved by the prior release under the concrete path
// still replay.
const (
	applyTrustAPIScope  = "/api/v1/invoices/{invoice_id}/apply-trust"
	applyTrustHTMLScope = "/billing/invoices/{invoice_id}/apply-trust"
)

func applyTrustAPI(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/invoices/") && strings.HasSuffix(r.URL.Path, "/apply-trust")
}

func applyTrustHTML(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/billing/invoices/") && strings.HasSuffix(r.URL.Path, "/apply-trust")
}

func applyTrustInvoiceID(r *http.Request) string {
	if id := r.PathValue("invoice_id"); id != "" {
		return id
	}
	path := strings.TrimSuffix(r.URL.Path, "/apply-trust")
	slash := strings.LastIndex(path, "/")
	if slash == strings.LastIndex("apply-trust", "/") {
		return ""
	}
	return path[slash+len("/"):]
}

func bodyFingerprint(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func applyTrustFingerprint(raw []byte, invoiceID string) string {
	sum := sha256.Sum256([]byte(string(raw) + "\n" + invoiceID))
	return hex.EncodeToString(sum[:])
}

func fingerprintMatches(got string, want ...string) bool {
	for _, w := range want {
		if w != "" && got == w {
			return true
		}
	}
	return false
}

func applyTrustAPILookup(p domain.Principal, r *http.Request, key string, raw []byte) (id, legacyID, fp, legacyFP string) {
	legacyFP = bodyFingerprint(raw)
	if !applyTrustAPI(r) {
		return idemID(p.UserID, p.TokenID, p.ModuleID, r.Method, r.URL.Path, key), "", legacyFP, ""
	}
	invoiceID := applyTrustInvoiceID(r)
	return idemID(p.UserID, p.TokenID, p.ModuleID, r.Method, applyTrustAPIScope, key),
		idemID(p.UserID, p.TokenID, p.ModuleID, r.Method, r.URL.Path, key),
		applyTrustFingerprint(raw, invoiceID),
		legacyFP
}

func (s *Service) idemRecord(ctx context.Context, id string) (idemRecord, bool, error) {
	var rec idemRecord
	if id == "" {
		return rec, false, nil
	}
	err := s.d.Store.Get(ctx, kindIdem, id, &rec)
	if errors.Is(err, ErrNotFound) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, err
	}
	if rec.Fingerprint == "" {
		return rec, false, nil
	}
	return rec, true, nil
}

func applyTrustReplayNeedsHydration(body json.RawMessage) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return false
	}
	if _, ok := m["payments"]; !ok {
		return true
	}
	if _, ok := m["applied_cents"]; !ok {
		return true
	}
	var acct string
	if raw, ok := m["trust_account_id"]; ok && string(raw) != "null" {
		_ = json.Unmarshal(raw, &acct)
	}
	if acct == "" {
		return false
	}
	var label string
	if raw, ok := m["trust_account_label"]; ok {
		_ = json.Unmarshal(raw, &label)
	}
	return label == ""
}

func (s *Service) applyTrustReplayPayments(ctx context.Context, primary Payment) ([]Payment, error) {
	rows, _, err := findOf[Payment](ctx, s.d.Store, kindPayment, Where{InvoiceID: primary.InvoiceID})
	if err != nil {
		return nil, err
	}
	var siblings []Payment
	for _, row := range rows {
		if row.ID == primary.ID || row.InvoiceID != primary.InvoiceID || !row.fromTrust() {
			continue
		}
		if row.ContactID != primary.ContactID || row.TrustAccountID != primary.TrustAccountID {
			continue
		}
		if row.CreatedAt.Equal(primary.CreatedAt) || splitApplySibling(primary, row) {
			siblings = append(siblings, row)
		}
	}
	out := []Payment{primary}
	for _, row := range siblings {
		if primary.MatterFee && !row.MatterFee {
			out = append(out, row)
			continue
		}
		if !primary.MatterFee && row.MatterFee {
			out = append([]Payment{row}, out...)
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

func splitApplySibling(a, b Payment) bool {
	return a.MatterFee != b.MatterFee && a.CreatedAt.Unix() == b.CreatedAt.Unix()
}

func (h *Handler) hydrateApplyTrustReplay(ctx context.Context, body json.RawMessage) (json.RawMessage, error) {
	if !applyTrustReplayNeedsHydration(body) {
		return body, nil
	}
	var stored struct {
		ID             domain.ID `json:"id"`
		TrustAccountID domain.ID `json:"trust_account_id"`
		AmountCents    int64     `json:"amount_cents"`
	}
	if err := json.Unmarshal(body, &stored); err != nil || stored.ID.IsZero() {
		return body, nil
	}
	pay, err := h.Svc.payment(ctx, stored.ID)
	if err != nil {
		return nil, err
	}
	pays, err := h.Svc.applyTrustReplayPayments(ctx, pay)
	if err != nil {
		return nil, err
	}
	applied := noCents
	for _, row := range pays {
		applied += row.AmountCents
	}
	enc, err := json.Marshal(h.Svc.applyTrustView(ctx, ApplyTrustResult{Payment: pay, Payments: pays, AppliedCents: applied}))
	if err != nil {
		return nil, err
	}
	return enc, nil
}

func (s *Service) allowApplyTrustOptions(ctx context.Context, p domain.Principal, inv Invoice) error {
	if ClientOnly(p) {
		return domain.Forbidden("apply-trust funding options are limited to billing roles")
	}
	return s.readBilling(ctx, p, inv.MatterID)
}
