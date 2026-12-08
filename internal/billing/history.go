package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// History returns the audit rows for an invoice, time entry, expense or payment, newest first,
// after the same read check as the record itself (PRD 8.14 edit history).
// Edit history is staff-only: its rows carry internal notes, dispute notes, reasons and whole
// staff records that the client allowlist (InvoiceClient) hides, so a client-only principal is
// refused here for every surface (API, pages, MCP).
func (s *Service) History(ctx context.Context, p domain.Principal, entity string, id domain.ID) ([]domain.AuditEntry, error) {
	if ClientOnly(p) {
		return nil, domain.Forbidden("edit history is visible to firm users only")
	}
	switch entity {
	case "invoice":
		if _, err := s.Invoice(ctx, p, id); err != nil {
			return nil, err
		}
	case "time_entry":
		if _, err := s.TimeEntry(ctx, p, id); err != nil {
			return nil, err
		}
	case "expense":
		if _, err := s.Expense(ctx, p, id); err != nil {
			return nil, err
		}
	case "payment":
		if _, err := s.Payment(ctx, p, id); err != nil {
			return nil, err
		}
	default:
		return nil, domain.NotFound(entity)
	}
	rows, err := s.d.Audit.ForEntity(ctx, entity, id)
	if err != nil {
		return nil, err
	}
	if entity == "expense" {
		rows = flatExpenseHistory(rows)
	}
	out := make([]domain.AuditEntry, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, rows[i])
	}
	return out, nil
}

// flatExpenseHistory shows an expense's audit rows, oldest first, as one flat amount: it
// never shows a markup or the cost under it. Older expenses stored a cost and a markup
// percent, so every amount in their history (the create and delete records and each amount
// change) is shown with the markup in effect at that write folded in. Markup rows are
// dropped, and so is an amount change that only folded a markup in (the same flat amount
// before and after).
func flatExpenseHistory(rows []domain.AuditEntry) []domain.AuditEntry {
	out := make([]domain.AuditEntry, 0, len(rows))
	markup := int(0)
	for i := 0; i < len(rows); {
		// One write's rows come together, from one actor with one reason, each field once;
		// its markup change applies to the amount written with it.
		j := sameWrite(rows, i)
		before, after := markup, markup
		for _, r := range rows[i:j] {
			switch {
			case r.Field == "create":
				after = blobMarkup(r.NewValue)
			case isMarkupField(r.Field):
				after = atoiOr(r.NewValue, after)
			}
		}
		for _, r := range rows[i:j] {
			switch {
			case isMarkupField(r.Field):
				continue
			case r.Field == "create" || r.Field == "delete":
				r.OldValue, r.NewValue = flatBlob(r.OldValue), flatBlob(r.NewValue)
			case fieldKey(r.Field) == "amountcents":
				r.OldValue, r.NewValue = foldAmount(r.OldValue, before), foldAmount(r.NewValue, after)
				if r.OldValue == r.NewValue {
					continue
				}
			}
			out = append(out, r)
		}
		markup = after
		i = j
	}
	return out
}

// sameWrite returns the end of the write whose first audit row is rows[i].
func sameWrite(rows []domain.AuditEntry, i int) int {
	seen := map[string]bool{rows[i].Field: true}
	j := i + 1
	for ; j < len(rows); j++ {
		r := rows[j]
		if r.ActorID != rows[i].ActorID || r.Reason != rows[i].Reason || seen[r.Field] || r.Field == "create" ||
			r.CreatedAt.Sub(rows[i].CreatedAt) > domain.AuditWriteWindow {
			break
		}
		seen[r.Field] = true
	}
	return j
}

func fieldKey(f string) string { return strings.ToLower(strings.ReplaceAll(f, "_", "")) }

func isMarkupField(f string) bool { return strings.Contains(fieldKey(f), "markup") }

func atoiOr(v string, or int) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return or
	}
	return n
}

// foldAmount shows an audited amount with markup folded in.
func foldAmount(v string, markup int) string {
	if isZero(int64(markup)) {
		return v
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return v
	}
	flat, err := expenseAmount(domain.Cents(n), markup)
	if err != nil {
		return v
	}
	return fmt.Sprint(int64(flat))
}

func decodeBlob(v string) (map[string]any, bool) {
	if !strings.HasPrefix(strings.TrimSpace(v), "{") {
		return nil, false
	}
	var rec map[string]any
	dec := json.NewDecoder(strings.NewReader(v))
	dec.UseNumber()
	if dec.Decode(&rec) != nil {
		return nil, false
	}
	return rec, true
}

// blobMarkup is the markup percent a whole expense record in the audit log carries.
func blobMarkup(v string) int {
	rec, ok := decodeBlob(v)
	if !ok {
		return int(0)
	}
	for k, val := range rec {
		if isMarkupField(k) {
			return atoiOr(fmt.Sprint(val), int(0))
		}
	}
	return int(0)
}

// flatBlob shows a whole expense record kept in the audit log as one flat amount: its own
// markup is folded into the amount and the markup key is dropped.
func flatBlob(v string) string {
	rec, ok := decodeBlob(v)
	if !ok {
		return v
	}
	markup := blobMarkup(v)
	changed := false
	for k, val := range rec {
		switch {
		case isMarkupField(k):
			delete(rec, k)
			changed = true
		case fieldKey(k) == "amountcents" && !isZero(int64(markup)):
			if n, err := strconv.Atoi(fmt.Sprint(val)); err == nil {
				if flat, err := expenseAmount(domain.Cents(n), markup); err == nil {
					rec[k] = int64(flat)
					changed = true
				}
			}
		}
	}
	if !changed {
		return v
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return v
	}
	return string(b)
}

// ClientInvoice keeps only the fields of the client allowlist (InvoiceClient) plus the due date
// and matter labels the client already sees on the PDF. Pages render a client's invoice from it.
func ClientInvoice(i Invoice) Invoice {
	var out Invoice
	out.ID, out.MatterID, out.Number, out.IssuedOn, out.Status = i.ID, i.MatterID, i.Number, i.IssuedOn, i.Status
	for _, l := range i.Lines {
		out.Lines = append(out.Lines, Line{Kind: l.Kind, Description: l.Description, AmountCents: l.AmountCents})
	}
	out.SubtotalCents, out.AdjustmentCents, out.InterestCents = i.SubtotalCents, i.AdjustmentCents, i.InterestCents
	out.TotalCents, out.AmountPaidCents, out.BalanceDueCents = i.TotalCents, i.AmountPaidCents, i.BalanceDueCents
	out.SentAt, out.PaidAt, out.ClientMessage = i.SentAt, i.PaidAt, i.ClientMessage
	out.DueOn, out.MatterName, out.MatterNum = i.DueOn, i.MatterName, i.MatterNum
	// CORE-37: portal and statements show the document of record for opening imports.
	out.Imported, out.DocumentOfRecordFileID = i.Imported, i.DocumentOfRecordFileID
	out.DocumentOfRecordVersionID = i.DocumentOfRecordVersionID
	return out
}
