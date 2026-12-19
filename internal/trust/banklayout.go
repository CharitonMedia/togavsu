package trust

import (
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The Bank statements, bank lines, import, worksheet, sign-off and notification screens
// draw their sections as panels the viewer arranges (pagelayout.TrustBankPages), the
// way the other trust screens do. A panel with nothing to show on this visit, such as
// the worksheet's sign-off before a worksheet is drawn, is left off, as the section was.

// importDrops leaves out the import screen's panels that the current step has nothing
// for: after an import, the choice panels; while a file waits for a choice, what an
// import did. With no import under way (the screen opened to customize it) every panel
// shows, each saying what appears in it.
func importDrops(bv *bankView) []string {
	switch {
	case bv.Result != nil:
		return []string{pagelayout.PanelTrustImportChoose, pagelayout.PanelTrustImportSample}
	case bv.Preview != nil:
		drop := []string{pagelayout.PanelTrustImportResult, pagelayout.PanelTrustImportNext}
		return append(drop, dropUnless(bv.Preview.Proposal != nil && len(bv.Preview.Proposal.Sample) > 0, pagelayout.PanelTrustImportSample)...)
	}
	return nil
}

// worksheetDrops leaves out the worksheet panels with nothing to show: every result
// panel until a worksheet is drawn, the sign-off when it is not offered, and the bank
// lines with no ledger entry when there are none.
func worksheetDrops(bv *bankView) []string {
	if bv.Worksheet == nil {
		return []string{pagelayout.PanelTrustThreeWay, pagelayout.PanelTrustInTransit, pagelayout.PanelTrustOutstanding,
			pagelayout.PanelTrustClients, pagelayout.PanelTrustWorksheetSign, pagelayout.PanelTrustBankOnly}
	}
	drop := dropUnless(bv.Sign != nil && bv.Sign.Show, pagelayout.PanelTrustWorksheetSign)
	return append(drop, dropUnless(len(bv.Worksheet.UnmatchedBankLines) > 0, pagelayout.PanelTrustBankOnly)...)
}

// signoffDrops leaves out the report until the reconciliation is signed, Reopen unless
// the viewer may reopen a signed version still standing, and the versions when the date
// has none.
func signoffDrops(sv *signoffScreen) []string {
	signed := sv.Signoff != nil
	drop := dropUnless(signed, pagelayout.PanelTrustReconReport)
	drop = append(drop, dropUnless(signed && sv.CanReopen && !sv.Signoff.Reopened, pagelayout.PanelTrustReopen)...)
	return append(drop, dropUnless(len(sv.Versions) > 0, pagelayout.PanelTrustVersions)...)
}

// renderWorksheet arranges and draws the worksheet as it stands: with an error and no
// worksheet, only the statement form.
func (h *Handler) renderWorksheet(w http.ResponseWriter, r *http.Request, p domain.Principal, v *view) {
	if !h.arrange(w, r, p, v, pagelayout.TrustWorksheet(), worksheetDrops(v.Bank)...) {
		return
	}
	h.render(w, r, "worksheet.html", v)
}

// writeImport arranges and draws the import screen for the step it is on.
func (h *Handler) writeImport(w http.ResponseWriter, r *http.Request, p domain.Principal, status int, v *view) {
	// A file waiting for a column choice or a statement pick stays on the layout return
	// address, so Customize and a panel move come back to the same preview.
	if v.Bank != nil && !v.Bank.UploadID.IsZero() {
		q := r.URL.Query()
		q.Set("upload_id", string(v.Bank.UploadID))
		r.URL.RawQuery = q.Encode()
	}
	if !h.arrange(w, r, p, v, pagelayout.TrustBankImport(), importDrops(v.Bank)...) {
		return
	}
	h.write(w, r, status, "bankimport.html", v)
}

// importPage is the import screen with no import under way: where Customize on an
// import result or a column choice returns, so the viewer arranges the screen's panels
// here. It reads the account as the bank lines screen does, so a walled account stays
// not found.
func (h *Handler) importPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.bankBase(w, r, "Import Bank Statement")
	if !ok {
		return
	}
	b, _, err := h.Svc.readBook(r.Context(), p, pathID(r, "trust_account_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Bank.Account, v.Bank.AccountLabel = b.account, accountLabel(b.account)
	if id := domain.ID(strings.TrimSpace(r.URL.Query().Get("upload_id"))); !id.IsZero() {
		name, data, err := h.Svc.stagedUpload(r.Context(), p, b.account.ID, id)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		// The first mapping ask: the form, not an error, for the file already staged.
		h.importAsk(w, r, p, b.account.ID, ImportInput{FileName: name, ContentBase64: base64.StdEncoding.EncodeToString(data)}, data, id, &domain.APIError{Code: "validation", Field: "mapping"})
		return
	}
	h.writeImport(w, r, p, http.StatusOK, v)
}
