package trust

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The sign-off screens (PRD batch 3 sections 7.7 and 7.8): Sign off on the worksheet,
// one page per stored reconciliation with its sign-off, report, CSV exports and
// versions, and the admin's Reopen form.

// signoffScreen holds what the reconciliation page shows.
type signoffScreen struct {
	Recon        Reconciliation
	AccountLabel string
	Signoff      *Signoff
	// Versions are every signed version for the same account and statement date,
	// newest first.
	Versions []Signoff
	// Live is the signed version for the date no reopen has ended, when it isn't this one.
	Live      *Signoff
	CanSign   bool
	CanReopen bool
	// Balanced is today's worksheet result for an unsigned reconciliation, and
	// UnbalancedAllowed is trust.recon_allow_unbalanced_signoff.
	Balanced, UnbalancedAllowed bool
	// UnmatchedBankLines are imported lines in the period that are still unresolved.
	UnmatchedBankLines []BankLine
	Sections           []reportLink
	Key                string
	// CurrentChanged is set when this live signed version's frozen figures or
	// matches no longer agree with the current worksheet.
	CurrentChanged bool
	// RawDifference is the statement balance less the ledger total. Signed and
	// reopened versions take both figures from the frozen signed snapshot.
	RawDifference int64
	// AdjustedDifference is the adjusted bank balance less the trust ledger, from
	// the frozen signed worksheet or the current draft worksheet.
	AdjustedDifference *int64
	// WorksheetHref is the worksheet for this date. Signed records use a date-only
	// link so the worksheet resolves the current balance when it is opened. An
	// unsigned reconciliation may still carry its saved typed balance when no
	// imported statement for the date supplies one.
	WorksheetHref string
}

type reportLink struct {
	Label, Href string
}

// worksheetSign fills the worksheet's Sign off card.
type worksheetSign struct {
	Show, CanSign, UnbalancedAllowed bool
	// Signed is the live sign-off for the end date, when there is one.
	Signed *Signoff
	// Changed is set when current figures or matching state differ from Signed.
	Changed bool
}

func (h *Handler) signoffPageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /trust/bank/{trust_account_id}/signoff", h.worksheetSignPost)
	mux.HandleFunc("GET /trust/reconciliations/{reconciliation_id}", h.signoffPage)
	mux.HandleFunc("POST /trust/reconciliations/{reconciliation_id}/signoff", h.signoffPost)
	mux.HandleFunc("POST /trust/reconciliations/{reconciliation_id}/reopen", h.reopenPost)
	mux.HandleFunc("GET /trust/reconciliations/{reconciliation_id}/report", h.reportDownload)
}

func reconPath(id domain.ID) string { return "/trust/reconciliations/" + string(id) }

// signedNotice is the result line after a sign-off.
func signedNotice(so Signoff) string {
	if so.Balanced {
		return fmt.Sprintf("Signed version %d for %s. It balances. The report is saved with the trust records.", so.Version, so.StatementOn)
	}
	return fmt.Sprintf("Signed version %d for %s with your explanation. It doesn't balance. The report is saved with the trust records.", so.Version, so.StatementOn)
}

// worksheetSignPost saves and signs the worksheet's reconciliation in one step.
func (h *Handler) worksheetSignPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	account := pathID(r, "trust_account_id")
	if err := r.ParseForm(); err != nil {
		back(w, r, "/trust/bank/"+string(account)+"/worksheet", domain.Invalid("body", "The form didn't arrive whole. Try again."), "")
		return
	}
	end, balText := strings.TrimSpace(r.FormValue("end")), strings.TrimSpace(r.FormValue("statement_balance"))
	ret := "/trust/bank/" + string(account) + "/worksheet?" + url.Values{"end": {end}, "statement_balance": {balText}}.Encode()
	in := SignWorksheetInput{TrustAccountID: account, EndOn: end, Explanation: r.FormValue("explanation")}
	if balText != "" {
		c, err := domain.ParseCents(balText)
		if err != nil {
			back(w, r, ret, domain.Invalid("statement_balance", "Enter the statement balance as an amount such as 1250.00."), "")
			return
		}
		n := int64(c)
		in.StatementBalanceCents = &n
	}
	so, err := h.Svc.SignWorksheet(r.Context(), p, in, r.FormValue("idempotency_key"))
	if err != nil {
		back(w, r, ret, err, "")
		return
	}
	back(w, r, reconPath(so.ReconciliationID), nil, signedNotice(so))
}

// signoffPage shows one reconciliation: its figures, its sign-off and report, the other
// versions for the date, and the Sign off or Reopen form.
func (h *Handler) signoffPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.bankBase(w, r, "Trust Reconciliation")
	if !ok {
		return
	}
	v.Path = "/trust/reconciliation"
	ctx := r.Context()
	id := pathID(r, "reconciliation_id")
	rec, rows, err := h.Svc.readSignoffs(ctx, p, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	a, err := h.Svc.account(ctx, rec.TrustAccountID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	sv := &signoffScreen{Recon: rec, AccountLabel: a.Bank + " " + accountLabel(a), Key: v.Bank.Key,
		CanSign: h.Svc.CanSign(ctx, p), CanReopen: h.Svc.allowReopen(ctx, p) == nil}
	live := map[domain.ID]bool{}
	for _, row := range liveSignoffs(rows) {
		live[row.ID] = true
	}
	for i := len(rows) - 1; !negative(int64(i)); i-- {
		row := rows[i]
		if row.Action != signoffAction || row.StatementOn != rec.StatementOn {
			continue
		}
		so, err := signoffView(row, rows)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		sv.Versions = append(sv.Versions, so)
		if row.Reconciliation == id {
			sv.Signoff = &sv.Versions[len(sv.Versions)-1]
		} else if live[row.ID] {
			sv.Live = &sv.Versions[len(sv.Versions)-1]
		}
	}
	if sv.Signoff != nil {
		sv.Recon = signedDisplayRecon(rec, sv.Signoff.Worksheet)
	}
	sv.RawDifference = rawDifference(sv.Recon.StatementBalanceCents, sv.Recon.LedgerTotalCents)
	q := url.Values{"end": {rec.StatementOn}}
	if sv.Signoff == nil {
		imported, err := h.Svc.importedStatementBalance(ctx, rec.TrustAccountID, rec.StatementOn)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		if imported == nil {
			q.Set("statement_balance", domain.Cents(rec.StatementBalanceCents).String())
		}
	}
	sv.WorksheetHref = "/trust/bank/" + string(rec.TrustAccountID) + "/worksheet?" + q.Encode()
	if sv.Signoff != nil {
		csvQ := url.Values{"format": {"csv"}}
		for _, sec := range []struct{ key, label string }{{SectionSummary, "Summary"}, {SectionInTransit, "Deposits in transit"},
			{SectionOutstanding, "Outstanding checks"}, {SectionClients, "Client balances"}, {SectionDifferences, "Differences"}, {SectionMatches, "Match groups"}} {
			csvQ.Set("section", sec.key)
			sv.Sections = append(sv.Sections, reportLink{Label: sec.label, Href: reconPath(id) + "/report?" + csvQ.Encode()})
		}
		sv.AdjustedDifference = adjustedDifference(sv.Signoff.Worksheet)
		if !sv.Signoff.Reopened {
			b, err := h.Svc.loadBook(ctx, rec.TrustAccountID)
			if err != nil {
				h.fail(w, r, err)
				return
			}
			typed, err := h.Svc.currentSignedWorksheetTyped(ctx, rec.TrustAccountID, rec.StatementOn)
			if err != nil {
				h.fail(w, r, err)
				return
			}
			ws, err := h.Svc.buildWorksheet(ctx, b, rec.StatementOn, typed)
			if err != nil {
				h.fail(w, r, err)
				return
			}
			sv.CurrentChanged = signedFiguresChanged(*sv.Signoff, ws, b.periodGroups(rec.StatementOn))
		}
	} else {
		b, err := h.Svc.loadBook(ctx, rec.TrustAccountID)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		bal := rec.StatementBalanceCents
		ws, err := h.Svc.buildWorksheet(ctx, b, rec.StatementOn, &bal)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		sv.Balanced = ws.Balanced
		sv.UnmatchedBankLines = ws.UnmatchedBankLines
		sv.AdjustedDifference = adjustedDifference(ws)
		sv.UnbalancedAllowed, err = h.Svc.unbalancedAllowed(ctx)
		if err != nil {
			h.fail(w, r, err)
			return
		}
	}
	v.Signoff = sv
	if !h.arrange(w, r, p, v, pagelayout.TrustSignoff(), signoffDrops(sv)...) {
		return
	}
	h.render(w, r, "signoff.html", v)
}

func (h *Handler) signoffPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id := pathID(r, "reconciliation_id")
	if err := r.ParseForm(); err != nil {
		back(w, r, reconPath(id), domain.Invalid("body", "The form didn't arrive whole. Try again."), "")
		return
	}
	so, err := h.Svc.SignReconciliation(r.Context(), p, id, SignoffInput{Explanation: r.FormValue("explanation")}, r.FormValue("idempotency_key"))
	if err != nil {
		back(w, r, reconPath(id), err, "")
		return
	}
	back(w, r, reconPath(id), nil, signedNotice(so))
}

func (h *Handler) reopenPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id := pathID(r, "reconciliation_id")
	if err := r.ParseForm(); err != nil {
		back(w, r, reconPath(id), domain.Invalid("body", "The form didn't arrive whole. Try again."), "")
		return
	}
	res, err := h.Svc.ReopenReconciliation(r.Context(), p, id, ReopenInput{Reason: r.FormValue("reason")}, r.FormValue("idempotency_key"))
	if err != nil {
		back(w, r, reconPath(id), err, "")
		return
	}
	back(w, r, reconPath(res.Reconciliation.ID), nil, fmt.Sprintf("Reopened version %d for %s. Its report is kept. Matches in the period can change again. Sign this new version when it's ready.",
		res.Reopened.Version, res.Reopened.StatementOn))
}

// reportDownload is the screen's PDF and CSV link. Errors draw the error page.
func (h *Handler) reportDownload(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.writeSignoffReport(w, r, p, pathID(r, "reconciliation_id"), func(w http.ResponseWriter, err error) { h.fail(w, r, err) })
}

// worksheetSignCard works out the worksheet's Sign off card.
func (h *Handler) worksheetSignCard(r *http.Request, p domain.Principal, account domain.ID, ws Worksheet) *worksheetSign {
	ctx := r.Context()
	out := &worksheetSign{Show: ws.StatementBalanceCents != nil, CanSign: h.Svc.CanSign(ctx, p)}
	out.UnbalancedAllowed, _ = h.Svc.unbalancedAllowed(ctx)
	rows, err := h.Svc.signoffRows(ctx, account)
	if err != nil {
		return out
	}
	for _, row := range liveSignoffs(rows) {
		if row.StatementOn == ws.EndOn {
			if so, err := signoffView(row, rows); err == nil {
				out.Signed = &so
				if b, err := h.Svc.loadBook(ctx, account); err == nil {
					out.Changed = signedFiguresChanged(so, ws, b.periodGroups(ws.EndOn))
				}
			}
		}
	}
	return out
}

// signoffStates labels each listed reconciliation's sign-off for the history table.
func (h *Handler) signoffStates(r *http.Request, recons []Reconciliation) map[domain.ID]string {
	out, err := h.Svc.signoffLabels(r.Context(), recons)
	if err != nil {
		return map[domain.ID]string{}
	}
	return out
}
