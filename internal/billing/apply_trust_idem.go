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

func (s *Service) applyTrustReplayPayments(ctx context.Context, primary Payment, requested domain.Cents) ([]Payment, error) {
	// Legacy requests required a positive amount and stored the fee first on a
	// split. The verified body tells us whether any costs belong to this request.
	out := []Payment{primary}
	if !primary.MatterFee || requested <= primary.AmountCents {
		return out, nil
	}
	rest := requested - primary.AmountCents
	rows, _, err := findOf[Payment](ctx, s.d.Store, kindPayment, Where{InvoiceID: primary.InvoiceID})
	if err != nil {
		return nil, err
	}
	var cost *Payment
	for i := range rows {
		row := &rows[i]
		if row.ID == primary.ID || row.MatterFee || row.AmountCents != rest || !row.fromTrust() {
			continue
		}
		if row.InvoiceID != primary.InvoiceID || row.ContactID != primary.ContactID ||
			row.TrustAccountID != primary.TrustAccountID || row.Method != primary.Method {
			continue
		}
		// A04 shares a timestamp. Legacy claims have no completion time,
		// so take the earliest matching cost at or after the fee.
		if row.CreatedAt.Before(primary.CreatedAt) {
			continue
		}
		if cost == nil || row.CreatedAt.Before(cost.CreatedAt) {
			cost = row
		}
	}
	if cost != nil {
		out = append(out, *cost)
	}
	return out, nil
}

func storedApplyTrustInvoiceID(body json.RawMessage) string {
	var top struct {
		InvoiceID string `json:"invoice_id"`
		Payment   *struct {
			InvoiceID string `json:"invoice_id"`
		} `json:"payment"`
		Payments []struct {
			InvoiceID string `json:"invoice_id"`
		} `json:"payments"`
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		return ""
	}
	if top.InvoiceID != "" {
		return top.InvoiceID
	}
	if top.Payment != nil && top.Payment.InvoiceID != "" {
		return top.Payment.InvoiceID
	}
	for _, pay := range top.Payments {
		if pay.InvoiceID != "" {
			return pay.InvoiceID
		}
	}
	return ""
}

func storedFormInvoiceID(body json.RawMessage) string {
	var top struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		return ""
	}
	return top.ID
}

func applyTrustAPILegacyPath(invoiceID string) string {
	return "/api/v1/invoices/" + invoiceID + "/apply-trust"
}

func applyTrustHTMLLegacyPath(invoiceID string) string {
	return "/billing/invoices/" + invoiceID + "/apply-trust"
}

func applyTrustHTMLLegacyID(user domain.ID, invoiceID, key string) string {
	return digest([]byte("form|" + string(user) + "|" + applyTrustHTMLLegacyPath(invoiceID) + "|" + key))
}

func (s *Service) applyTrustInvoiceIDs(ctx context.Context) ([]string, error) {
	_, ids, err := s.d.Store.Find(ctx, kindInvoice, Where{Head: true})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *Service) idempotencyIDs(ctx context.Context) (map[string]struct{}, error) {
	_, ids, err := s.d.Store.Find(ctx, kindIdem, Where{})
	if err != nil {
		return nil, err
	}
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out, nil
}

func (s *Service) findLegacyApplyTrustClaim(ctx context.Context, current string, idForInvoice func(invoiceID string) string) (idemRecord, bool, error) {
	held, err := s.idempotencyIDs(ctx)
	if err != nil {
		return idemRecord{}, false, err
	}
	if len(held) == 0 {
		return idemRecord{}, false, nil
	}
	ids, err := s.applyTrustInvoiceIDs(ctx)
	if err != nil {
		return idemRecord{}, false, err
	}
	for _, invoiceID := range ids {
		if invoiceID == "" || invoiceID == current {
			continue
		}
		id := idForInvoice(invoiceID)
		if _, ok := held[id]; !ok {
			continue
		}
		return s.idemRecord(ctx, id)
	}
	return idemRecord{}, false, nil
}

// otherApplyTrustAPILegacy finds a prior-release apply-trust claim for key on any invoice
// other than current. The saved id hashes the concrete invoice URL, so lookup recomputes
// that hash against the idempotency ids loaded in one query.
func (s *Service) otherApplyTrustAPILegacy(ctx context.Context, p domain.Principal, key, current string) (idemRecord, bool, error) {
	return s.findLegacyApplyTrustClaim(ctx, current, func(invoiceID string) string {
		return idemID(p.UserID, p.TokenID, p.ModuleID, http.MethodPost, applyTrustAPILegacyPath(invoiceID), key)
	})
}

func (s *Service) otherApplyTrustHTMLLegacy(ctx context.Context, user domain.ID, key, current string) (idemRecord, bool, error) {
	return s.findLegacyApplyTrustClaim(ctx, current, func(invoiceID string) string {
		return applyTrustHTMLLegacyID(user, invoiceID, key)
	})
}

func savedApplyTrustAmount(saved map[string]any) domain.Cents {
	switch v := saved["amount_cents"].(type) {
	case float64:
		return domain.Cents(v)
	case json.Number:
		n, _ := v.Int64()
		return domain.Cents(n)
	case int64:
		return domain.Cents(v)
	default:
		return noCents
	}
}

func (h *Handler) hydrateApplyTrustReplay(ctx context.Context, body json.RawMessage, requested domain.Cents) (json.RawMessage, error) {
	if !applyTrustReplayNeedsHydration(body) {
		return body, nil
	}
	var saved map[string]any
	if err := json.Unmarshal(body, &saved); err != nil {
		return body, nil
	}
	id, _ := saved["id"].(string)
	if id == "" {
		return body, nil
	}
	label, _ := saved["trust_account_label"].(string)
	if label == "" {
		if acct, _ := saved["trust_account_id"].(string); acct != "" {
			saved["trust_account_label"] = h.Svc.TrustAccountLabel(ctx, domain.ID(acct))
		}
	}
	live, err := h.Svc.payment(ctx, domain.ID(id))
	if err != nil {
		return nil, err
	}
	// The live row supplies MatterFee and CreatedAt for split matching. Saved
	// amount_cents stays the original applied amount even if the row later changed.
	primary := live
	if amount := savedApplyTrustAmount(saved); positive(int64(amount)) {
		primary.AmountCents = amount
	}
	pays, err := h.Svc.applyTrustReplayPayments(ctx, primary, requested)
	if err != nil {
		return nil, err
	}
	primaryView := make(map[string]any, len(saved)+1)
	for k, v := range saved {
		if k == "payments" || k == "applied_cents" {
			continue
		}
		primaryView[k] = v
	}
	if _, ok := primaryView["trust_account_label"]; !ok || primaryView["trust_account_label"] == "" {
		primaryView["trust_account_label"] = saved["trust_account_label"]
	}
	payments := []any{primaryView}
	applied := savedApplyTrustAmount(saved)
	for _, row := range pays {
		if row.ID == primary.ID {
			continue
		}
		payments = append(payments, h.Svc.labeledPaymentView(ctx, row))
		applied += row.AmountCents
	}
	saved["payments"] = payments
	saved["applied_cents"] = int64(applied)
	enc, err := json.Marshal(saved)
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
