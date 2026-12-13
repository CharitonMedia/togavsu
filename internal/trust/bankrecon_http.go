package trust

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// JSON endpoints for bank import, matching and the worksheet (PRD batch 3 section 7.10).

func (h *Handler) bankRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/trust/accounts/{trust_account_id}/statements", h.listStatements)
	mux.HandleFunc("POST /api/v1/trust/accounts/{trust_account_id}/statements", h.importStatement)
	mux.HandleFunc("POST /api/v1/trust/accounts/{trust_account_id}/statements:preview", h.previewStatement)
	mux.HandleFunc("GET /api/v1/trust/accounts/{trust_account_id}/bank-lines", h.listBankLines)
	mux.HandleFunc("GET /api/v1/trust/accounts/{trust_account_id}/unmatched-entries", h.listUnmatched)
	mux.HandleFunc("GET /api/v1/trust/accounts/{trust_account_id}/worksheet", h.worksheet)
	mux.HandleFunc("POST /api/v1/trust/matches", h.createMatch)
	mux.HandleFunc("GET /api/v1/trust/matches/{match_id}", h.getMatch)
	mux.HandleFunc("POST /api/v1/trust/matches/{match_id}/unmatch", h.unmatch)
	mux.HandleFunc("GET /api/v1/trust/match-suggestions", h.listSuggestions)
	mux.HandleFunc("POST /api/v1/trust/reconciliations/{reconciliation_id}/signoff", h.signRecon)
	mux.HandleFunc("GET /api/v1/trust/reconciliations/{reconciliation_id}/signoff", h.getSignoff)
	mux.HandleFunc("POST /api/v1/trust/reconciliations/{reconciliation_id}/reopen", h.reopenRecon)
	mux.HandleFunc("GET /api/v1/trust/reconciliations/{reconciliation_id}/report", h.signoffReport)
	h.bankPageRoutes(mux)
}

// uploadLimit is the largest statement file, files.max_upload_bytes.
func (s *Service) uploadLimit(ctx context.Context) int64 {
	n, err := s.intSetting(ctx, "files.max_upload_bytes")
	if err != nil || !positive(int64(n)) {
		return 1 << 30
	}
	return int64(n)
}

// decodeImport reads an import body. Base64 makes the body a third larger than the file.
func (h *Handler) decodeImport(w http.ResponseWriter, r *http.Request, dst *ImportInput) error {
	max := h.Svc.uploadLimit(r.Context())
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, max/3*4+1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return domain.Invalid("content_base64", "the file is larger than files.max_upload_bytes allows")
		}
		return domain.Invalid("body", "the body is not valid JSON for this operation: "+err.Error())
	}
	return nil
}

func (h *Handler) listStatements(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := h.Svc.Statements(r.Context(), p, pathID(r, "trust_account_id"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	listJSON(w, page)
}

func (h *Handler) importStatement(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	var in ImportInput
	if err := h.decodeImport(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	res, err := h.Svc.ImportStatement(r.Context(), p, pathID(r, "trust_account_id"), in, idKey(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (h *Handler) previewStatement(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	var in ImportInput
	if err := h.decodeImport(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	res, err := h.Svc.PreviewStatement(r.Context(), p, pathID(r, "trust_account_id"), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) listBankLines(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	page, err := h.Svc.BankLines(r.Context(), p, pathID(r, "trust_account_id"), BankLineFilter{Status: q.Get("status"), FromDate: q.Get("from_date"),
		ToDate: q.Get("to_date"), Cursor: q.Get("cursor"), Limit: limit})
	if err != nil {
		writeErr(w, err)
		return
	}
	listJSON(w, page)
}

func (h *Handler) listUnmatched(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := h.Svc.UnmatchedEntries(r.Context(), p, pathID(r, "trust_account_id"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	listJSON(w, page)
}

// typedBalance reads statement_balance_cents from the query, nil when absent.
func typedBalance(r *http.Request) (*int64, error) {
	v := r.URL.Query().Get("statement_balance_cents")
	if v == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return nil, domain.Invalid("statement_balance_cents", "statement_balance_cents is a whole number of cents, such as 125000.")
	}
	return &n, nil
}

func (h *Handler) worksheet(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	bal, err := typedBalance(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	ws, err := h.Svc.Worksheet(r.Context(), p, pathID(r, "trust_account_id"), r.URL.Query().Get("end"), bal)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (h *Handler) createMatch(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	var in MatchInput
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	m, err := h.Svc.Match(r.Context(), p, in, idKey(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (h *Handler) getMatch(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	m, err := h.Svc.MatchGroup(r.Context(), p, pathID(r, "match_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (h *Handler) unmatch(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	m, err := h.Svc.Unmatch(r.Context(), p, pathID(r, "match_id"), idKey(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (h *Handler) listSuggestions(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := h.Svc.Suggestions(r.Context(), p, qID(r, "trust_account_id"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	listJSON(w, page)
}

func (h *Handler) signRecon(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	var in SignoffInput
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	so, err := h.Svc.SignReconciliation(r.Context(), p, pathID(r, "reconciliation_id"), in, idKey(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, so)
}

func (h *Handler) getSignoff(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	so, err := h.Svc.ReconciliationSignoff(r.Context(), p, pathID(r, "reconciliation_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, so)
}

func (h *Handler) reopenRecon(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	var in ReopenInput
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	res, err := h.Svc.ReopenReconciliation(r.Context(), p, pathID(r, "reconciliation_id"), in, idKey(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// signoffReport answers the saved PDF, or one section as CSV with format=csv.
func (h *Handler) signoffReport(w http.ResponseWriter, r *http.Request) {
	p, ok := h.who(w, r)
	if !ok {
		return
	}
	h.writeSignoffReport(w, r, p, pathID(r, "reconciliation_id"), writeErr)
}

// writeSignoffReport streams the report for the JSON route and the screens. fail
// answers errors the way each caller does.
func (h *Handler) writeSignoffReport(w http.ResponseWriter, r *http.Request, p domain.Principal, id domain.ID, fail func(http.ResponseWriter, error)) {
	q := r.URL.Query()
	switch q.Get("format") {
	case "", "pdf":
		pdf, so, err := h.Svc.SignoffReport(r.Context(), p, id)
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="trust-reconciliation-%s-v%d.pdf"`, so.StatementOn, so.Version))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(pdf)
	case "csv":
		section := q.Get("section")
		if section == "" {
			section = SectionSummary
		}
		body, so, err := h.Svc.ReportCSV(r.Context(), p, id, section)
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="trust-reconciliation-%s-v%d-%s.csv"`, so.StatementOn, so.Version, section))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
	default:
		fail(w, domain.Invalid("format", "format is pdf or csv."))
	}
}
