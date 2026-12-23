package billing

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// scopes checks need on a bearer token; identity's scope_denied is a 403.
func (h *Handler) scopes(r *http.Request, need ...string) error {
	if h.Scopes == nil || len(need) == 0 {
		return nil
	}
	err := h.Scopes(r, need...)
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == "scope_denied" {
		return domain.Forbidden(api.Message)
	}
	return err
}

// processorScopes is a granted processor call's token check: a trust deposit that
// completes needs trust:write on the module token too.
func (h *Handler) processorScopes(r *http.Request, p domain.Principal, grant string, completing bool) error {
	dest, err := h.Svc.ProcessorGrantDestination(r.Context(), p, grant)
	if err != nil {
		return err
	}
	if dest == DestTrust && completing {
		return h.scopes(r, "trust:write")
	}
	return nil
}

type invoicePaymentImportBody struct {
	ContactID       *domain.ID    `json:"contact_id"`
	AmountCents     *domain.Cents `json:"amount_cents"`
	Method          string        `json:"method"`
	ReferenceNumber string        `json:"reference_number"`
	ReceivedOn      string        `json:"received_on"`
	Source          string        `json:"source"`
}

type invoiceImportBody struct {
	MatterID     domain.ID `json:"matter_id"`
	Number       string    `json:"number"`
	IssuedOn     string    `json:"issued_on"`
	DueOn        string    `json:"due_on"`
	SentAt       *string   `json:"sent_at"`
	PaidAt       *string   `json:"paid_at"`
	Status       string    `json:"status"`
	SourceStatus *string   `json:"source_status"`
	Lines        []struct {
		Kind        string        `json:"kind"`
		SourceID    *domain.ID    `json:"source_id"`
		Description string        `json:"description"`
		AmountCents *domain.Cents `json:"amount_cents"`
		FeeItemID   *domain.ID    `json:"fee_item_id"`
	} `json:"lines"`
	Payments               []invoicePaymentImportBody `json:"payments"`
	SubtotalCents          *domain.Cents              `json:"subtotal_cents"`
	AdjustmentCents        *domain.Cents              `json:"adjustment_cents"`
	AdjustmentReason       string                     `json:"adjustment_reason"`
	InterestCents          *domain.Cents              `json:"interest_cents"`
	TotalCents             *domain.Cents              `json:"total_cents"`
	AmountPaidCents        *domain.Cents              `json:"amount_paid_cents"`
	BalanceDueCents        *domain.Cents              `json:"balance_due_cents"`
	WriteOffCents          *domain.Cents              `json:"write_off_cents"`
	WriteOffReason         string                     `json:"write_off_reason"`
	VoidReason             string                     `json:"void_reason"`
	DisputeStatus          string                     `json:"dispute_status"`
	DisputeNotes           string                     `json:"dispute_notes"`
	ClientMessage          string                     `json:"client_message"`
	InternalNotes          string                     `json:"internal_notes"`
	Source                 string                     `json:"source"`
	ExternalRef            string                     `json:"external_ref"`
	DocumentOfRecordFileID *domain.ID                 `json:"document_of_record_file_id"`
}

func (b invoiceImportBody) input(i int) (InvoiceImport, error) {
	in := InvoiceImport{MatterID: b.MatterID, Number: b.Number, IssuedOn: b.IssuedOn, DueOn: b.DueOn, Status: b.Status,
		AdjustmentReason: b.AdjustmentReason, WriteOffReason: b.WriteOffReason, VoidReason: b.VoidReason,
		DisputeStatus: b.DisputeStatus, DisputeNotes: b.DisputeNotes, ClientMessage: b.ClientMessage, InternalNotes: b.InternalNotes,
		Source: b.Source, ExternalRef: b.ExternalRef}
	if b.SentAt != nil {
		in.SentAtSet = true
		in.SentAt = *b.SentAt
	}
	if b.PaidAt != nil {
		in.PaidAtSet = true
		in.PaidAt = *b.PaidAt
	}
	if b.SourceStatus != nil {
		in.SourceStatusSet = true
		in.SourceStatus = *b.SourceStatus
	}
	if b.DocumentOfRecordFileID != nil {
		in.DocumentOfRecordFileID = *b.DocumentOfRecordFileID
	}
	for k, p := range b.Payments {
		if p.AmountCents == nil {
			return InvoiceImport{}, domain.Invalid(fmt.Sprintf("items/%d/payments/%d/amount_cents", i, k), "is required")
		}
		pi := InvoicePaymentImport{
			AmountCents: *p.AmountCents, Method: p.Method, ReferenceNumber: p.ReferenceNumber,
			ReceivedOn: p.ReceivedOn, Source: p.Source,
		}
		if p.ContactID != nil {
			pi.ContactID = *p.ContactID
		}
		in.Payments = append(in.Payments, pi)
	}
	for _, f := range []struct {
		name string
		src  *domain.Cents
		dst  *domain.Cents
	}{
		{"subtotal_cents", b.SubtotalCents, &in.SubtotalCents}, {"adjustment_cents", b.AdjustmentCents, &in.AdjustmentCents},
		{"interest_cents", b.InterestCents, &in.InterestCents}, {"total_cents", b.TotalCents, &in.TotalCents},
		{"amount_paid_cents", b.AmountPaidCents, &in.AmountPaidCents}, {"balance_due_cents", b.BalanceDueCents, &in.BalanceDueCents},
		{"write_off_cents", b.WriteOffCents, &in.WriteOffCents},
	} {
		if f.src == nil {
			return InvoiceImport{}, domain.Invalid(fmt.Sprintf("items/%d/%s", i, f.name), "is required")
		}
		*f.dst = *f.src
	}
	for _, l := range b.Lines {
		li := LineInput{Kind: l.Kind, Description: l.Description, AmountCents: l.AmountCents}
		if l.SourceID != nil {
			li.SourceID = *l.SourceID
		}
		if l.FeeItemID != nil {
			li.FeeItemID = *l.FeeItemID
		}
		in.Lines = append(in.Lines, li)
	}
	return in, nil
}

// bulkInvoices is bulkInvoice. The token needs each item's own scopes (ImportScopes) before
// the service checks roles and reconciliation; one failure writes nothing.
// preview=true validates and returns per-row results without writing (CORE-37 CSV preview).
func (h *Handler) bulkInvoices(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Items   []invoiceImportBody `json:"items"`
		Preview bool                `json:"preview"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		items := make([]InvoiceImport, 0, len(body.Items))
		seen := map[string]bool{}
		var need []string
		for i, b := range body.Items {
			in, err := b.input(i)
			if err != nil {
				return 0, nil, err
			}
			for _, sc := range ImportScopes(in) {
				if !seen[sc] {
					seen[sc] = true
					need = append(need, sc)
				}
			}
			items = append(items, in)
		}
		if err := h.scopes(r, need...); err != nil {
			return 0, nil, err
		}
		if body.Preview {
			results, err := h.Svc.BulkInvoicesPreview(r.Context(), p, items)
			if err != nil {
				return 0, nil, err
			}
			return http.StatusOK, map[string]any{"preview": true, "results": bulkInvoiceResultsView(results)}, nil
		}
		rows, results, err := h.Svc.BulkInvoicesDetailed(r.Context(), p, items)
		if err != nil {
			var api *domain.APIError
			if errors.As(err, &api) && len(results) > 0 {
				return api.HTTPStatus(), map[string]any{"code": api.Code, "message": api.Message, "field": api.Field, "results": bulkInvoiceResultsView(results)}, nil
			}
			return 0, nil, err
		}
		client := ClientOnly(p)
		out := map[string]any{"data": anys(rows, func(i Invoice) any { return invoiceView(forReader(p, i), client) })}
		out["results"] = bulkInvoiceResultsView(results)
		if skipped := skippedInvoiceResults(results); len(skipped) > 0 {
			sk := make([]map[string]any, 0, len(skipped))
			for _, s := range skipped {
				sk = append(sk, map[string]any{"index": s.Index, "external_ref": s.ExternalRef, "reason": s.SkipReason, "skipped": true})
			}
			out["skipped"] = sk
		}
		return http.StatusCreated, out, nil
	})
}

// bulkInvoiceResultsView keeps preview and commit outcomes identical, with both
// the existing zero-based index and the human-readable one-based row number.
func bulkInvoiceResultsView(results []BulkInvoiceResult) []map[string]any {
	out := make([]map[string]any, 0, len(results))
	for _, r := range results {
		row := map[string]any{"index": r.Index, "row": r.Row, "ok": r.PreviewOK}
		if !r.PreviewOK {
			row["error"] = r.PreviewError
		}
		if r.Skipped {
			row["skipped"] = true
			row["external_ref"] = r.ExternalRef
			row["reason"] = r.SkipReason
		}
		out = append(out, row)
	}
	return out
}

func skippedInvoiceResults(results []BulkInvoiceResult) []BulkInvoiceResult {
	var out []BulkInvoiceResult
	for _, r := range results {
		if r.Skipped {
			out = append(out, r)
		}
	}
	return out
}

// initiateProcessor is initiateProcessorPayment. A trust destination needs trust:write on
// the caller's token as well as payments:write.
func (h *Handler) initiateProcessor(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		ProcessorModuleID      string        `json:"processor_module_id"`
		FeeType                string        `json:"fee_type"`
		IsProBono              bool          `json:"is_pro_bono"`
		ContactID              domain.ID     `json:"contact_id"`
		MatterID               domain.ID     `json:"matter_id"`
		AmountCents            *domain.Cents `json:"amount_cents"`
		Destination            string        `json:"destination"`
		TrustAccountID         *domain.ID    `json:"trust_account_id"`
		InvoiceID              *domain.ID    `json:"invoice_id"`
		ReplenishmentRequestID *domain.ID    `json:"replenishment_request_id"`
		// The pay page's autopay box (batch 3 PRD 5.7 and 5.8), as on the LawPay pay call.
		Autopay                  bool          `json:"autopay"`
		AutopayCapCents          *domain.Cents `json:"autopay_cap_cents"`
		AutopayAuthorizationText string        `json:"autopay_authorization_text"`
	}
	h.writeClaimed(w, r, p, &body, func(ctx context.Context) (int, any, error) {
		if body.AmountCents == nil {
			return 0, nil, domain.Invalid("amount_cents", "is required")
		}
		in := ProcessorInput{IsProBono: body.IsProBono, FeeType: body.FeeType, ProcessorModuleID: body.ProcessorModuleID, ContactID: body.ContactID, MatterID: body.MatterID,
			AmountCents: *body.AmountCents, Destination: body.Destination, Autopay: body.Autopay, AutopayCapCents: body.AutopayCapCents,
			AutopayAuthorizationText: body.AutopayAuthorizationText, ClientIP: r.RemoteAddr}
		if h.ClientIP != nil {
			in.ClientIP = h.ClientIP(r)
		}
		if body.TrustAccountID != nil {
			in.TrustAccountID = *body.TrustAccountID
		}
		if body.InvoiceID != nil {
			in.InvoiceID = *body.InvoiceID
		}
		if body.ReplenishmentRequestID != nil {
			in.ReplenishmentRequestID = *body.ReplenishmentRequestID
		}
		if in.Destination == DestTrust {
			if err := h.scopes(r, "trust:write"); err != nil {
				return 0, nil, err
			}
		}
		row, err := h.Svc.InitiateProcessorPayment(ctx, p, in)
		view := ProcessorInitView(row)
		if row.AuthorizationURL != "" {
			// payment.plans.v1: the module's page for this payment, for the browser alone.
			// h.write never keeps an answer that carries it.
			view["authorization_url"] = row.AuthorizationURL
		}
		return http.StatusCreated, view, err
	})
}
