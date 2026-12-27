package billing

import (
	"bytes"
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
		return true
	}
	var label string
	if raw, ok := m["trust_account_label"]; ok {
		_ = json.Unmarshal(raw, &label)
	}
	return label == ""
}

func savedTrustAccountID(saved map[string]any) string {
	id, _ := saved["trust_account_id"].(string)
	return id
}

func savedTrustEntryID(saved map[string]any) domain.ID {
	id, _ := saved["trust_entry_id"].(string)
	return domain.ID(id)
}

// recoverApplyTrustAccountID finds the funding account for a saved apply-trust
// body. origin/main paymentView stored trust_account_id as null on operating
// transfers, while the Payment row kept TrustAccountID and TrustEntryID.
func (s *Service) recoverApplyTrustAccountID(ctx context.Context, saved map[string]any, live Payment) domain.ID {
	if id := savedTrustAccountID(saved); id != "" {
		return domain.ID(id)
	}
	if id := s.recoverPaymentTrustAccountID(ctx, live); !id.IsZero() {
		return id
	}
	entryID := savedTrustEntryID(saved)
	if entryID.IsZero() {
		return ""
	}
	return s.trustAccountIDFromEntry(ctx, entryID)
}

// recoverPaymentTrustAccountID is the live payment's funding account, or the
// account on its trust ledger entry when the stored TrustAccountID is empty.
func (s *Service) recoverPaymentTrustAccountID(ctx context.Context, live Payment) domain.ID {
	if !live.TrustAccountID.IsZero() {
		return live.TrustAccountID
	}
	if live.TrustEntryID.IsZero() {
		return ""
	}
	return s.trustAccountIDFromEntry(ctx, live.TrustEntryID)
}

func (s *Service) trustAccountIDFromEntry(ctx context.Context, entryID domain.ID) domain.ID {
	if entryID.IsZero() {
		return ""
	}
	if link, ok := s.d.Trust.(*TrustLink); ok {
		if e, err := link.Svc.Entry(ctx, domain.SystemPrincipal(), entryID); err == nil {
			return e.TrustAccountID
		}
	}
	return ""
}

func applyTrustAccountLabel(ctx context.Context, s *Service, id domain.ID) string {
	if id.IsZero() {
		return ""
	}
	labels, err := s.trustAccountLabels(ctx)
	return applyTrustLabelFrom(labels, err, id)
}

func applyTrustLabelFrom(labels map[domain.ID]string, err error, id domain.ID) string {
	if id.IsZero() || err != nil {
		return ""
	}
	return labels[id]
}

func applyTrustReplayPaymentView(ctx context.Context, s *Service, p Payment) map[string]any {
	return applyTrustReplayPaymentViewFrom(ctx, s, p, nil, nil)
}

func applyTrustReplayPaymentViewFrom(ctx context.Context, s *Service, p Payment, labels map[domain.ID]string, labelErr error) map[string]any {
	if p.TrustAccountID.IsZero() {
		p.TrustAccountID = s.recoverPaymentTrustAccountID(ctx, p)
	}
	viewJSON := paymentView(p)
	if labels == nil && labelErr == nil && viewJSON.TrustAccountID != nil {
		labels, labelErr = s.trustAccountLabels(ctx)
	}
	if viewJSON.TrustAccountID != nil {
		viewJSON.TrustAccountLabel = trustPaymentLabel(labels, labelErr, *viewJSON.TrustAccountID)
	}
	raw, err := json.Marshal(viewJSON)
	if err != nil {
		return map[string]any{}
	}
	var view map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&view); err != nil {
		return map[string]any{}
	}
	if p.TrustAccountID.IsZero() {
		view["trust_account_id"] = nil
		view["trust_account_label"] = ""
		return view
	}
	view["trust_account_id"] = string(p.TrustAccountID)
	view["trust_account_label"] = applyTrustLabelFrom(labels, labelErr, p.TrustAccountID)
	return view
}

func (s *Service) applyTrustReplayPayments(ctx context.Context, primary Payment, requested domain.Cents, accountID domain.ID) ([]Payment, error) {
	// Legacy requests required a positive amount and stored the fee first on a
	// split. The verified body tells us whether any costs belong to this request.
	out := []Payment{primary}
	if !primary.MatterFee || requested <= primary.AmountCents {
		return out, nil
	}
	if accountID.IsZero() {
		accountID = s.recoverPaymentTrustAccountID(ctx, primary)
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
		sibAccount := s.recoverPaymentTrustAccountID(ctx, *row)
		if row.InvoiceID != primary.InvoiceID || row.ContactID != primary.ContactID ||
			sibAccount != accountID || row.Method != primary.Method {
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
		sib := originalApplyTrustPayment(*cost)
		if sib.TrustAccountID.IsZero() {
			sib.TrustAccountID = s.recoverPaymentTrustAccountID(ctx, sib)
		}
		out = append(out, sib)
	}
	return out, nil
}

// originalApplyTrustPayment restores a freshly posted apply-trust payment. Replay
// matching reads the live row, which may later have been reversed or refunded.
func originalApplyTrustPayment(p Payment) Payment {
	p.Status = PayCompleted
	p.UpdatedAt = p.CreatedAt
	p.ReversedAt = nil
	p.ReverseReason = ""
	p.ReversalEntry = ""
	p.RefundedCents = noCents
	p.RefundState = ""
	p.RefundStartedAt = nil
	p.RefundedAt = nil
	p.RefundConfirmationID = ""
	p.FailureReason = ""
	return p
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

func applyTrustAPILegacyHashParts(p domain.Principal, key string) (prefix, suffix string) {
	who := string(p.TokenID)
	if p.ModuleID != "" {
		who = "module:" + p.ModuleID
	}
	return string(p.UserID) + "|" + who + "|" + http.MethodPost + "|/api/v1/invoices/",
		"/apply-trust|" + key
}

func applyTrustHTMLLegacyHashParts(user domain.ID, key string) (prefix, suffix string) {
	return "form|" + string(user) + "|/billing/invoices/", "/apply-trust|" + key
}

func (s *Service) findLegacyApplyTrustClaim(ctx context.Context, prefix, suffix, current string) (idemRecord, bool, error) {
	_, raw, found, err := s.d.Store.FindHashedIdem(ctx, prefix, suffix, current)
	if err != nil || !found {
		return idemRecord{}, false, err
	}
	var rec idemRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return rec, false, err
	}
	if rec.Fingerprint == "" {
		return rec, false, nil
	}
	return rec, true, nil
}

// otherApplyTrustAPILegacy finds a prior-release apply-trust claim for key on any invoice
// other than current. The saved id hashes the concrete invoice URL, so lookup recomputes
// that hash in the store and reads at most one idempotency row.
func (s *Service) otherApplyTrustAPILegacy(ctx context.Context, p domain.Principal, key, current string) (idemRecord, bool, error) {
	prefix, suffix := applyTrustAPILegacyHashParts(p, key)
	return s.findLegacyApplyTrustClaim(ctx, prefix, suffix, current)
}

func (s *Service) otherApplyTrustHTMLLegacy(ctx context.Context, user domain.ID, key, current string) (idemRecord, bool, error) {
	prefix, suffix := applyTrustHTMLLegacyHashParts(user, key)
	return s.findLegacyApplyTrustClaim(ctx, prefix, suffix, current)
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
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&saved); err != nil {
		return body, nil
	}
	id, _ := saved["id"].(string)
	if id == "" {
		return body, nil
	}
	live, err := h.Svc.payment(ctx, domain.ID(id))
	if err != nil {
		return nil, err
	}
	acct := h.Svc.recoverApplyTrustAccountID(ctx, saved, live)
	var labels map[domain.ID]string
	var labelErr error
	if !acct.IsZero() {
		labels, labelErr = h.Svc.trustAccountLabels(ctx)
		saved["trust_account_id"] = string(acct)
		saved["trust_account_label"] = applyTrustLabelFrom(labels, labelErr, acct)
	} else if _, ok := saved["trust_account_label"].(string); !ok {
		saved["trust_account_label"] = ""
	}
	// The live row supplies MatterFee and CreatedAt for split matching. Saved
	// amount_cents stays the original applied amount even if the row later changed.
	primary := live
	if primary.TrustAccountID.IsZero() && !acct.IsZero() {
		primary.TrustAccountID = acct
	}
	if amount := savedApplyTrustAmount(saved); positive(int64(amount)) {
		primary.AmountCents = amount
	}
	pays, err := h.Svc.applyTrustReplayPayments(ctx, primary, requested, acct)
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
	if label, _ := primaryView["trust_account_label"].(string); label == "" {
		if savedLabel, _ := saved["trust_account_label"].(string); savedLabel != "" {
			primaryView["trust_account_label"] = savedLabel
		} else {
			primaryView["trust_account_label"] = ""
		}
	}
	if id, _ := primaryView["trust_account_id"].(string); id == "" {
		if savedID := savedTrustAccountID(saved); savedID != "" {
			primaryView["trust_account_id"] = savedID
		}
	}
	payments := []any{primaryView}
	applied := savedApplyTrustAmount(saved)
	for _, row := range pays {
		if row.ID == primary.ID {
			continue
		}
		payments = append(payments, applyTrustReplayPaymentViewFrom(ctx, h.Svc, row, labels, labelErr))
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
