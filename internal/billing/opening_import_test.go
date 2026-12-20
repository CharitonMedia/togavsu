package billing

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// openingImportItem is one CORE-37 opening InvoiceImport for service-level tests.
func openingImportItem(matter domain.ID, number, ref string, due domain.Cents) InvoiceImport {
	issued := "2026-01-15"
	return InvoiceImport{
		MatterID: matter, Number: number, IssuedOn: issued, Status: StatusSent,
		Lines: []LineInput{{
			Kind: LineAdjustment, Description: "Balance forward as of " + issued, AmountCents: cents(due),
		}},
		SubtotalCents: due, TotalCents: due, BalanceDueCents: due,
		Source: ImportSourceAPI, ExternalRef: ref,
	}
}

// TestBulkInvoicesPreviewAlreadyImportedAccessParity: preview runs authorizeImport before
// marking an already-imported external_ref skipped, so an unauthorized row reports the
// same error in preview as in commit (Codex P2).
func TestBulkInvoicesPreviewAlreadyImportedAccessParity(t *testing.T) {
	f := newFx(t)
	defer overrideSettings(f.svc, settingOverride{"billing.invoice_number_start": "9000"})()

	open, _ := f.matter("Open opening", "hourly", 0, 0)
	if _, err := f.svc.BulkInvoices(f.ctx, f.attorney, []InvoiceImport{
		openingImportItem(open.ID, "1002", "ref-open-seed", 80_00),
	}); err != nil {
		t.Fatalf("seed open import: %v", err)
	}
	item := openingImportItem(open.ID, "1002", "ref-open-seed", 80_00)

	// The accountant has no invoice write: an already-imported ref is forbidden both ways.
	preview, err := f.svc.BulkInvoicesPreview(f.ctx, f.accountant, []InvoiceImport{item})
	if err != nil || len(preview) != 1 {
		t.Fatalf("accountant preview: %v %+v", err, preview)
	}
	if row := preview[0]; row.Skipped || row.PreviewOK || row.PreviewError == "" {
		t.Fatalf("accountant preview must refuse, got skipped=%v ok=%v err=%q", row.Skipped, row.PreviewOK, row.PreviewError)
	}
	if _, _, err := f.svc.BulkInvoicesDetailed(f.ctx, f.accountant, []InvoiceImport{item}); code(err) != domain.CodeForbidden {
		t.Fatalf("accountant commit: %v", err)
	}
	if got := code(f.svc.authorizeImport(f.ctx, f.accountant, item)); got != domain.CodeForbidden {
		t.Fatalf("accountant authorizeImport %q", got)
	}

	// Control: the attorney sees skipped in preview and commit, not an error.
	prev, err := f.svc.BulkInvoicesPreview(f.ctx, f.attorney, []InvoiceImport{item})
	if err != nil || len(prev) != 1 || !prev[0].Skipped || !prev[0].PreviewOK {
		t.Fatalf("attorney preview skip: err=%v %+v", err, prev)
	}
	_, skipped, err := f.svc.BulkInvoicesDetailed(f.ctx, f.attorney, []InvoiceImport{item})
	if err != nil || len(skipped) != 1 || !skipped[0].Skipped {
		t.Fatalf("attorney commit skip: err=%v %+v", err, skipped)
	}
}
