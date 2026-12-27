package trust

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// Handler serves the trust JSON API (the /api/v1 contract routes) and the trust pages.
// Principal authenticates the caller (the core's session or bearer check, including
// token scopes and CSRF). Every access decision is the service's.
//
// Scopes checks bearer token scopes the route table cannot: postTrustEntry and its bulk
// form need a scope per entry_type (the contract's entry_type_scopes), so the core must
// mount those two routes without a static scope list and wire Scopes to the caller's
// RequireScopes (a session passes, a token must hold every scope named). Nil means the
// core checked scopes before the handler, which is only correct for session callers.
type Handler struct {
	Svc       *Service
	Principal func(*http.Request) (domain.Principal, error)
	Scopes    func(r *http.Request, need ...string) error
	FS        fs.FS
	Templates *template.Template
	// Layouts keeps each user's arrangement and named setups of the trust screens
	// (internal/pagelayout). The core sets it to the dashboard; nil draws each screen's
	// declared arrangement with no setup controls.
	Layouts pagelayout.Layouts
	// Matters lists the matters the posting form's picker offers. The core sets it to the
	// practice service; nil leaves the picker a typed matter id box.
	Matters MatterLister
	// ReadAllIdem stores a replay-only receipt through the core's expiring
	// request-key transaction. The response remains 204, never the receipt.
	ReadAllIdem func(context.Context, domain.Principal, string, func(context.Context) ([]domain.ID, error)) error

	draftsMu      sync.Mutex
	pendingDrafts map[string]entryPrefill
}

// EntryTypeScopes is the contract's entry_type_scopes for postTrustEntry and
// bulkPostTrustEntries: a deposit needs trust:write, every debit or adjustment
// trust:withdraw. A trust:write-only token is scope_denied on the other four.
var EntryTypeScopes = map[string]string{
	TypeDeposit:    "trust:write",
	TypeWithdrawal: "trust:withdraw",
	TypeTransfer:   "trust:withdraw",
	TypeRefund:     "trust:withdraw",
	TypeAdjustment: "trust:withdraw",
}

// entryScopes checks the bearer scopes for every item before anything posts, so a
// batch with one scope-denied item posts nothing. An unknown entry_type needs no scope
// here; the service rejects it as a validation error.
func (h *Handler) entryScopes(r *http.Request, items ...PostInput) error {
	if h.Scopes == nil {
		return nil
	}
	seen := map[string]bool{}
	var need []string
	for _, in := range items {
		if sc, ok := EntryTypeScopes[in.EntryType]; ok && !seen[sc] {
			seen[sc] = true
			need = append(need, sc)
		}
	}
	if len(need) == 0 {
		return nil
	}
	err := h.Scopes(r, need...)
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == "scope_denied" {
		// identity's scope_denied is a 403 on the shared error table.
		return domain.Forbidden(api.Message)
	}
	return err
}

// NewHandler parses the trust templates from fsys (web/templates/trust). fsys may be nil
// for a JSON-only handler.
func NewHandler(svc *Service, fsys fs.FS, principal func(*http.Request) (domain.Principal, error)) (*Handler, error) {
	h := &Handler{Svc: svc, Principal: principal, FS: fsys}
	if fsys != nil {
		t, err := template.New("trust").Funcs(funcs).ParseFS(fsys, "*.html")
		if err != nil {
			return nil, err
		}
		h.Templates = t
	}
	return h, nil
}

// Routes returns the trust mux. There is no PUT, PATCH or DELETE on the ledger: the
// router answers 405 for them.
func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/trust-accounts", h.api(h.listAccounts))
	mux.HandleFunc("POST /api/v1/trust-accounts", h.api(h.createAccount))
	mux.HandleFunc("GET /api/v1/trust-accounts/{trust_account_id}", h.api(h.getAccount))
	mux.HandleFunc("PATCH /api/v1/trust-accounts/{trust_account_id}", h.api(h.patchAccount))
	mux.HandleFunc("GET /api/v1/trust-ledger", h.api(h.listEntries))
	mux.HandleFunc("POST /api/v1/trust-ledger", h.api(h.postEntry))
	mux.HandleFunc("POST /api/v1/trust-ledger:bulk", h.api(h.bulkEntries))
	mux.HandleFunc("GET /api/v1/trust-ledger/{trust_entry_id}", h.api(h.getEntry))
	mux.HandleFunc("POST /api/v1/trust-ledger/{trust_entry_id}/reversals", h.api(h.reverseEntry))
	mux.HandleFunc("GET /api/v1/trust/balances", h.api(h.balances))
	mux.HandleFunc("GET /api/v1/trust-flags", h.api(h.listFlags))
	mux.HandleFunc("GET /api/v1/trust-flags/{trust_flag_id}", h.api(h.getFlag))
	mux.HandleFunc("POST /api/v1/trust-flags/{trust_flag_id}/resolve", h.api(h.resolveFlag))
	mux.HandleFunc("GET /api/v1/trust-replenishment-requests", h.api(h.listRepl))
	mux.HandleFunc("POST /api/v1/trust-replenishment-requests", h.api(h.createRepl))
	mux.HandleFunc("POST /api/v1/trust-replenishment-requests:bulk", h.api(h.bulkRepl))
	mux.HandleFunc("GET /api/v1/trust-replenishment-requests/{replenishment_id}", h.api(h.getRepl))
	mux.HandleFunc("POST /api/v1/trust-replenishment-requests/{replenishment_id}/cancel", h.api(h.cancelRepl))
	mux.HandleFunc("POST /api/v1/trust-replenishment-requests/{replenishment_id}/satisfy", h.api(h.satisfyRepl))
	mux.HandleFunc("GET /api/v1/trust-reconciliations", h.api(h.listRecon))
	mux.HandleFunc("POST /api/v1/trust-reconciliations", h.api(h.createRecon))
	mux.HandleFunc("POST /api/v1/trust-reconciliations:bulk", h.api(h.bulkRecon))
	mux.HandleFunc("GET /api/v1/trust-reconciliations/{reconciliation_id}", h.api(h.getRecon))
	mux.HandleFunc("GET /api/v1/reports/trust-balances", h.api(h.reportBalances))
	mux.HandleFunc("GET /api/v1/reports/trust-client-ledger", h.api(h.reportClient))
	mux.HandleFunc("GET /api/v1/reports/trust-account-ledger", h.api(h.reportAccount))
	mux.HandleFunc("GET /api/v1/reports/reconciliations", h.api(h.reportRecon))
	mux.HandleFunc("GET /api/v1/widgets/trust-alerts", h.api(h.widgetAlerts))
	mux.HandleFunc("GET /api/v1/widgets/replenishment-requests", h.api(h.widgetRepl))
	mux.HandleFunc("GET /api/v1/notifications", h.api(h.listNotifications))
	mux.HandleFunc("POST /api/v1/notifications", h.api(h.sendNotification))
	mux.HandleFunc("GET /api/v1/notifications/{notification_id}", h.api(h.getNotification))
	mux.HandleFunc("DELETE /api/v1/notifications/{notification_id}", h.api(h.deleteNotification))
	mux.HandleFunc("POST /api/v1/notifications/{notification_id}/read", h.api(h.readNotification))
	mux.HandleFunc("POST /api/v1/notifications:read-all", h.api(h.readAll))
	mux.HandleFunc("GET /api/v1/pasu/notices", h.api(h.listPasuNoticeHistory))
	mux.HandleFunc("GET /api/v1/pasu/notices/{notification_id}", h.api(h.getPasuNoticeHistory))
	h.bankRoutes(mux)
	h.pageRoutes(mux)
	return mux
}

func (h *Handler) api(next func(http.ResponseWriter, *http.Request, domain.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Principal == nil {
			writeErr(w, domain.Unauthenticated("sign in is required"))
			return
		}
		p, err := h.Principal(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		next(w, r, p)
	}
}

func writeResult(w http.ResponseWriter, status int, result any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, status, result)
}

func writePage[T any](w http.ResponseWriter, page Page[T], err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	listJSON(w, page)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeErr(w http.ResponseWriter, err error) {
	var api *domain.APIError
	if errors.As(err, &api) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(api.HTTPStatus())
		_ = json.NewEncoder(w).Encode(api)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(domain.APIError{Code: "internal", Message: "Trust accounting couldn't finish that. Try again. If it keeps failing, use Report a problem at the bottom of the sidebar."})
}

// decode reads a JSON body and rejects unknown fields (the contract's
// additionalProperties false).
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeErr(w, domain.Invalid("body", "the body is not valid JSON for this operation: "+err.Error()))
		return false
	}
	return true
}

type pageJSON struct {
	Limit      int     `json:"limit"`
	NextCursor *string `json:"next_cursor"`
}

func listJSON[T any](w http.ResponseWriter, p Page[T]) {
	pj := pageJSON{Limit: p.Limit}
	if p.NextCursor != "" {
		c := p.NextCursor
		pj.NextCursor = &c
	}
	items := p.Items
	if items == nil {
		items = []T{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items, "page": pj})
}

func limitOf(r *http.Request) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || !positive(int64(n)) {
		return 0, domain.Invalid("limit", "limit must be a positive integer")
	}
	return n, nil
}

func optBool(r *http.Request, key string) (*bool, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return nil, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return nil, domain.Invalid(key, key+" must be true or false")
	}
	return &b, nil
}

func idKey(r *http.Request) string { return r.Header.Get("Idempotency-Key") }

func pathID(r *http.Request, name string) domain.ID { return domain.ID(r.PathValue(name)) }

func qID(r *http.Request, name string) domain.ID { return domain.ID(r.URL.Query().Get(name)) }

// Accounts.

func (h *Handler) listAccounts(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	active, err := optBool(r, "active")
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := h.Svc.Accounts(r.Context(), p, active, r.URL.Query().Get("cursor"), limit)
	writePage(w, page, err)
}

func (h *Handler) createAccount(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in AccountInput
	if !decode(w, r, &in) {
		return
	}
	a, err := h.Svc.CreateAccount(r.Context(), p, in, idKey(r))
	writeResult(w, http.StatusCreated, a, err)
}

func (h *Handler) getAccount(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	a, err := h.Svc.Account(r.Context(), p, pathID(r, "trust_account_id"))
	writeResult(w, http.StatusOK, a, err)
}

func (h *Handler) patchAccount(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in AccountPatch
	if !decode(w, r, &in) {
		return
	}
	a, err := h.Svc.UpdateAccount(r.Context(), p, pathID(r, "trust_account_id"), in)
	writeResult(w, http.StatusOK, a, err)
}

// Ledger.

func entryFilter(r *http.Request) (EntryFilter, error) {
	limit, err := limitOf(r)
	q := r.URL.Query()
	if err != nil {
		return EntryFilter{}, err
	}
	cutoff, err := cutoffFromQuery(q)
	return EntryFilter{Cursor: q.Get("cursor"), Limit: limit, MatterID: qID(r, "matter_id"), ClientID: qID(r, "client_id"),
		TrustAccountID: qID(r, "trust_account_id"), FromDate: q.Get("from_date"), ToDate: cutoff}, err
}

func (h *Handler) listEntries(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	f, err := entryFilter(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := h.Svc.Entries(r.Context(), p, f)
	writePage(w, page, err)
}

func (h *Handler) postEntry(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in PostInput
	if !decode(w, r, &in) {
		return
	}
	if err := h.entryScopes(r, in); err != nil {
		writeErr(w, err)
		return
	}
	res, err := h.Svc.Post(r.Context(), p, in, idKey(r))
	writeResult(w, http.StatusCreated, res, err)
}

func (h *Handler) bulkEntries(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in struct {
		Items []PostInput `json:"items"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := h.entryScopes(r, in.Items...); err != nil {
		writeErr(w, err)
		return
	}
	res, err := h.Svc.PostBulk(r.Context(), p, in.Items, idKey(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": res})
}

func (h *Handler) getEntry(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	e, err := h.Svc.Entry(r.Context(), p, pathID(r, "trust_entry_id"))
	writeResult(w, http.StatusOK, e, err)
}

func (h *Handler) reverseEntry(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in ReverseInput
	if !decode(w, r, &in) {
		return
	}
	if err := h.Svc.reversible(r.Context(), p, pathID(r, "trust_entry_id")); err != nil {
		writeErr(w, err)
		return
	}
	res, err := h.Svc.Reverse(r.Context(), p, pathID(r, "trust_entry_id"), in, idKey(r))
	writeResult(w, http.StatusCreated, res, err)
}

func reportCutoff(r *http.Request) (string, error) {
	return cutoffFromQuery(r.URL.Query())
}

func cutoffFromQuery(q map[string][]string) (string, error) {
	return dateCutoff(q, "to_date", "as_of")
}

// All supplied values, including repeated query parameters, must agree.
func dateCutoff(q map[string][]string, keys ...string) (string, error) {
	var day string
	for _, key := range keys {
		for _, value := range q[key] {
			if !validDate(value) {
				return "", domain.Invalid(key, "use YYYY-MM-DD")
			}
			if day != "" && value != day {
				return "", domain.Invalid(key, "The cutoff dates must name the same day.")
			}
			day = value
		}
	}
	for _, from := range q["from_date"] {
		if err := validateDateRange(from, day); err != nil {
			return "", err
		}
	}
	return day, nil
}

// A signed report belongs to one statement. Never recalculate a frozen version.
func checkStatementCutoff(r *http.Request, statement string) error {
	cutoff, err := reportCutoff(r)
	if err != nil {
		return err
	}
	if cutoff != "" && cutoff != statement {
		return domain.Invalid("to_date", "The cutoff must match the statement date.")
	}
	return nil
}

func (h *Handler) balances(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	f, err := entryFilter(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Svc.Balances(r.Context(), p, f)
	if err != nil {
		writeErr(w, err)
		return
	}
	limit, err := h.Svc.pageLimit(r.Context(), f.Limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	// Balance rows have no id; the cursor is the row's position.
	var start int
	if f.Cursor != "" {
		n, convErr := strconv.Atoi(f.Cursor)
		if convErr != nil || negative(int64(n)) {
			writeErr(w, domain.Invalid("cursor", "cursor is not a cursor from this list"))
			return
		}
		start = n
	}
	if start > len(rows) {
		start = len(rows)
	}
	page := Page[BalanceRow]{Limit: limit, Items: rows[start:]}
	if len(page.Items) > limit {
		page.Items, page.NextCursor = page.Items[:limit], strconv.Itoa(start+limit)
	}
	if page.Items == nil {
		page.Items = []BalanceRow{}
	}
	listJSON(w, page)
}

// Flags.

func (h *Handler) listFlags(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	page, err := h.Svc.Flags(r.Context(), p, FlagFilter{Status: q.Get("status"), MatterID: qID(r, "matter_id"), TrustAccountID: qID(r, "trust_account_id"),
		Scope: q.Get("flag_scope"), Cursor: q.Get("cursor"), Limit: limit})
	writePage(w, page, err)
}

func (h *Handler) getFlag(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	f, err := h.Svc.Flag(r.Context(), p, pathID(r, "trust_flag_id"))
	writeResult(w, http.StatusOK, f, err)
}

func (h *Handler) resolveFlag(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in struct {
		Note string `json:"note"`
	}
	if !decode(w, r, &in) {
		return
	}
	f, err := h.Svc.ResolveFlag(r.Context(), p, pathID(r, "trust_flag_id"), in.Note)
	writeResult(w, http.StatusOK, f, err)
}

// Replenishment.

func (h *Handler) listRepl(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	if s := q.Get("status"); s != "" && s != ReplenishActive && s != ReplenishSatisfied && s != ReplenishCancelled {
		writeErr(w, domain.Invalid("status", "status is active, satisfied, or cancelled"))
		return
	}
	page, err := h.Svc.Replenishments(r.Context(), p, qID(r, "matter_id"), q.Get("status"), q.Get("cursor"), limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	if clientOnly(p) {
		rows := make([]ClientReplenishment, 0, len(page.Items))
		for _, item := range page.Items {
			rows = append(rows, clientReplenishment(item))
		}
		listJSON(w, Page[ClientReplenishment]{Items: rows, Limit: page.Limit, NextCursor: page.NextCursor})
		return
	}
	listJSON(w, page)
}

func (h *Handler) createRepl(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in ReplenishmentInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.Svc.CreateReplenishment(r.Context(), p, in, idKey(r))
	writeResult(w, http.StatusCreated, out, err)
}

func (h *Handler) bulkRepl(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in struct {
		Items []ReplenishmentInput `json:"items"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := h.Svc.CreateReplenishments(r.Context(), p, in.Items, idKey(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": out})
}

func (h *Handler) getRepl(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	out, err := h.Svc.Replenishment(r.Context(), p, pathID(r, "replenishment_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if clientOnly(p) {
		writeJSON(w, http.StatusOK, clientReplenishment(out))
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) cancelRepl(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	out, err := h.Svc.CancelReplenishment(r.Context(), p, pathID(r, "replenishment_id"))
	writeResult(w, http.StatusOK, out, err)
}

func (h *Handler) satisfyRepl(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	out, err := h.Svc.SatisfyReplenishment(r.Context(), p, pathID(r, "replenishment_id"))
	writeResult(w, http.StatusOK, out, err)
}

// Reconciliation.

func (h *Handler) listRecon(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := h.Svc.Reconciliations(r.Context(), p, qID(r, "trust_account_id"), r.URL.Query().Get("cursor"), limit)
	writePage(w, page, err)
}

func (h *Handler) createRecon(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in ReconcileInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.Svc.Reconcile(r.Context(), p, in, idKey(r))
	writeResult(w, http.StatusCreated, out, err)
}

func (h *Handler) bulkRecon(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in struct {
		Items []ReconcileInput `json:"items"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := h.Svc.ReconcileBulk(r.Context(), p, in.Items, idKey(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": out})
}

func (h *Handler) getRecon(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	out, err := h.Svc.Reconciliation(r.Context(), p, pathID(r, "reconciliation_id"))
	writeResult(w, http.StatusOK, out, err)
}

// Reports and widgets.

func writeReport(w http.ResponseWriter, r *http.Request, rep Report, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	switch r.URL.Query().Get("format") {
	case "", "json":
		writeJSON(w, http.StatusOK, rep)
	case "csv":
		b, err := rep.CSV()
		if err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+rep.Report+`.csv"`)
		_, _ = w.Write(b)
	default:
		writeErr(w, domain.Invalid("format", "format is json or csv"))
	}
}

func (h *Handler) reportBalances(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	cutoff, err := reportCutoff(r)
	if err != nil {
		writeReport(w, r, Report{}, err)
		return
	}
	rep, err := h.Svc.BalancesReport(r.Context(), p, qID(r, "trust_account_id"), cutoff)
	writeReport(w, r, rep, err)
}

func (h *Handler) reportClient(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	cutoff, err := reportCutoff(r)
	if err != nil {
		writeReport(w, r, Report{}, err)
		return
	}
	rep, err := h.Svc.ClientLedger(r.Context(), p, qID(r, "client_id"), qID(r, "matter_id"), cutoff)
	writeReport(w, r, rep, err)
}

func (h *Handler) reportAccount(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	q := r.URL.Query()
	cutoff, err := reportCutoff(r)
	if err != nil {
		writeReport(w, r, Report{}, err)
		return
	}
	rep, err := h.Svc.AccountLedger(r.Context(), p, qID(r, "trust_account_id"), q.Get("from_date"), cutoff)
	writeReport(w, r, rep, err)
}

func (h *Handler) reportRecon(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	cutoff, err := reportCutoff(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rep, err := h.Svc.reconciliationReport(r.Context(), p, qID(r, "trust_account_id"), cutoff)
	writeReport(w, r, rep, err)
}

func (h *Handler) widgetAlerts(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	out, err := h.Svc.TrustAlertsWidget(r.Context(), p, qID(r, "matter_id"))
	writeResult(w, http.StatusOK, out, err)
}

func (h *Handler) widgetRepl(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	out, err := h.Svc.ReplenishmentWidget(r.Context(), p, qID(r, "matter_id"))
	writeResult(w, http.StatusOK, out, err)
}

// Notifications.

func (h *Handler) listNotifications(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	limit, err := limitOf(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	read, err := optBool(r, "read")
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := h.Svc.Notifications(r.Context(), p, read, r.URL.Query().Get("cursor"), limit)
	for i := range page.Items {
		page.Items[i] = page.Items[i].withPasuHistoryLink()
	}
	writePage(w, page, err)
}

func (h *Handler) readNotification(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	n, err := h.Svc.MarkRead(r.Context(), p, pathID(r, "notification_id"))
	writeResult(w, http.StatusOK, n.withPasuHistoryLink(), err)
}

func (h *Handler) getNotification(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	n, err := h.Svc.Notification(r.Context(), p, pathID(r, "notification_id"))
	writeResult(w, http.StatusOK, n.withPasuHistoryLink(), err)
}

func (h *Handler) deleteNotification(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	if err := h.Svc.DeleteNotification(r.Context(), p, pathID(r, "notification_id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) sendNotification(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body NotificationWrite
	if !decode(w, r, &body) {
		return
	}
	out, err := h.Svc.CreateNotification(r.Context(), p, body)
	writeResult(w, http.StatusCreated, out, err)
}

func (h *Handler) readAll(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var err error
	if key := idKey(r); key != "" {
		if h.ReadAllIdem == nil {
			writeErr(w, errors.New("notification replay store is unavailable"))
			return
		}
		err = h.ReadAllIdem(r.Context(), p, key, func(ctx context.Context) ([]domain.ID, error) {
			return h.Svc.markAllReadIDs(ctx, p, true)
		})
	} else {
		_, err = h.Svc.MarkAllRead(r.Context(), p)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
