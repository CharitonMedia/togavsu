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
		// A04 shares a timestamp. Older writers read the clock again for
		// costs, so prefer an exact match, then the nearest subsecond one.
		if row.CreatedAt.Before(primary.CreatedAt) || row.CreatedAt.Sub(primary.CreatedAt).Seconds() >= 1.0 {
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
	invs, err := listOf[Invoice](ctx, s.d.Store, kindInvoice)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(invs))
	for _, inv := range invs {
		if !inv.ID.IsZero() {
			ids = append(ids, string(inv.ID))
		}
	}
	return ids, nil
}

// otherApplyTrustAPILegacy finds a prior-release apply-trust claim for key on any invoice
// other than current. The saved id hashes the concrete invoice URL, so lookup has to
// recompute that hash for every invoice.
func (s *Service) otherApplyTrustAPILegacy(ctx context.Context, p domain.Principal, key, current string) (idemRecord, bool, error) {
	ids, err := s.applyTrustInvoiceIDs(ctx)
	if err != nil {
		return idemRecord{}, false, err
	}
	for _, invoiceID := range ids {
		if invoiceID == current {
			continue
		}
		rec, found, err := s.idemRecord(ctx, idemID(p.UserID, p.TokenID, p.ModuleID, http.MethodPost, applyTrustAPILegacyPath(invoiceID), key))
		if err != nil {
			return idemRecord{}, false, err
		}
		if found {
			return rec, true, nil
		}
	}
	return idemRecord{}, false, nil
}

func (s *Service) otherApplyTrustHTMLLegacy(ctx context.Context, user domain.ID, key, current string) (idemRecord, bool, error) {
	ids, err := s.applyTrustInvoiceIDs(ctx)
	if err != nil {
		return idemRecord{}, false, err
	}
	for _, invoiceID := range ids {
		if invoiceID == current {
			continue
		}
		rec, found, err := s.idemRecord(ctx, applyTrustHTMLLegacyID(user, invoiceID, key))
		if err != nil {
			return idemRecord{}, false, err
		}
		if found {
			return rec, true, nil
		}
	}
	return idemRecord{}, false, nil
}

func (h *Handler) hydrateApplyTrustReplay(ctx context.Context, body json.RawMessage, requested domain.Cents) (json.RawMessage, error) {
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
	pays, err := h.Svc.applyTrustReplayPayments(ctx, pay, requested)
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
