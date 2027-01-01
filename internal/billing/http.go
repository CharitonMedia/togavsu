package billing

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// Handler serves the billing JSON API under /api/v1 and the billing screens under /billing.
// Principal is the core's authenticated caller; the core has already checked token scopes and
// session CSRF. Every access decision is made again in the Service.
type Handler struct {
	Svc       *Service
	Principal func(*http.Request) (domain.Principal, error)
	// Scopes checks bearer token scopes the route table cannot: bulkInvoice's per-item
	// privileges and a processor's trust destination. The core wires the caller's
	// RequireScopes (a session passes). Nil checks nothing beyond the route's scopes.
	Scopes    func(r *http.Request, need ...string) error
	Templates *template.Template
	FS        fs.FS
	// Layouts keeps each user's arrangement and named setups of the billing screens
	// (layouts.go). The core sets it to the dashboard; nil draws each screen's declared
	// arrangement with no setup controls.
	Layouts pagelayout.Layouts
	// Matters lists the matters the screens' matter pickers offer. The core sets it to the
	// practice service; nil leaves each picker a typed matter id box.
	Matters MatterLister
	// ClientIP is the address a request came from, stored with a client's autopay
	// authorization. The core sets it to the module runtime's ClientIP; nil stores the
	// request's RemoteAddr.
	ClientIP func(*http.Request) string
}

// MatterLister lists the matters p can pick, scope checked by practice. *practice.Service
// satisfies it.
type MatterLister interface {
	PickerMatters(ctx context.Context, p domain.Principal) (practice.MatterLists, error)
}

// NewHandler parses the billing templates in fsys. fsys may be nil for an API-only handler.
func NewHandler(svc *Service, fsys fs.FS, principal func(*http.Request) (domain.Principal, error)) (*Handler, error) {
	h := &Handler{Svc: svc, Principal: principal, FS: fsys}
	if fsys != nil {
		set, err := template.New("billing").Funcs(funcs).ParseFS(fsys, "*.html")
		if err != nil {
			return nil, err
		}
		h.Templates = set
	}
	return h, nil
}

// Routes returns the billing mux.
func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	api := func(pattern string, fn func(http.ResponseWriter, *http.Request, domain.Principal)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			r = r.WithContext(withTrustAccountLabelCache(r.Context()))
			p, err := h.principal(r)
			if err != nil {
				writeErr(w, err)
				return
			}
			fn(w, r, p)
		})
	}
	api("GET /api/v1/fee-agreements", h.listFeeAgreements)
	api("POST /api/v1/fee-agreements", h.createFeeAgreement)
	api("POST /api/v1/fee-agreements:bulk", h.bulkFeeAgreements)
	api("GET /api/v1/fee-agreements/{fee_agreement_id}", h.getFeeAgreement)
	api("PATCH /api/v1/fee-agreements/{fee_agreement_id}", h.patchFeeAgreement)
	api("GET /api/v1/fee-agreements/{fee_agreement_id}/history", h.feeAgreementHistory)
	api("GET /api/v1/fee-items", h.listFeeItems)
	api("POST /api/v1/fee-items", h.createFeeItem)
	api("GET /api/v1/fee-items/{fee_item_id}", h.getFeeItem)
	api("PATCH /api/v1/fee-items/{fee_item_id}", h.patchFeeItem)
	for _, t := range []struct {
		path, param string
		expense     bool
	}{{"/api/v1/activity-types", "activity_type_id", false}, {"/api/v1/expense-types", "expense_type_id", true}} {
		t := t
		api("GET "+t.path, func(w http.ResponseWriter, r *http.Request, p domain.Principal) { h.listTypes(w, r, p, t.expense) })
		api("POST "+t.path, func(w http.ResponseWriter, r *http.Request, p domain.Principal) { h.createType(w, r, p, t.expense) })
		api("GET "+t.path+"/{"+t.param+"}", func(w http.ResponseWriter, r *http.Request, p domain.Principal) {
			row, err := h.Svc.Type(r.Context(), p, t.expense, domain.ID(r.PathValue(t.param)))
			respond(w, http.StatusOK, typeViewOf(t.expense)(row), err)
		})
		api("PATCH "+t.path+"/{"+t.param+"}", func(w http.ResponseWriter, r *http.Request, p domain.Principal) {
			h.patchType(w, r, p, t.expense, t.param)
		})
		api("DELETE "+t.path+"/{"+t.param+"}", func(w http.ResponseWriter, r *http.Request, p domain.Principal) {
			h.write(w, r, p, nil, func() (int, any, error) {
				return http.StatusNoContent, nil, h.Svc.DeleteType(r.Context(), p, t.expense, domain.ID(r.PathValue(t.param)))
			})
		})
	}
	api("GET /api/v1/time-entries", h.listTime)
	api("POST /api/v1/time-entries", h.createTime)
	api("POST /api/v1/time-entries:bulk", h.bulkTime)
	api("GET /api/v1/time-entries/{time_entry_id}", h.getTime)
	api("PATCH /api/v1/time-entries/{time_entry_id}", h.patchTime)
	api("DELETE /api/v1/time-entries/{time_entry_id}", h.deleteTime)
	api("GET /api/v1/time-entries/{time_entry_id}/history", h.history("time_entry", "time_entry_id"))
	api("PUT /api/v1/time-entries/{time_entry_id}/custom-fields", h.putCustom(practice.RecordTimeEntry, "time_entry_id"))
	api("GET /api/v1/timers", h.listTimers)
	api("POST /api/v1/timers", h.startTimer)
	api("GET /api/v1/timers/{timer_id}", h.getTimer)
	api("PATCH /api/v1/timers/{timer_id}", h.patchTimer)
	api("DELETE /api/v1/timers/{timer_id}", h.discardTimer)
	api("POST /api/v1/timers/{timer_id}/reset", h.moveTimer(h.Svc.ResetTimer))
	api("POST /api/v1/timers/{timer_id}/save", h.saveTimer)
	api("POST /api/v1/timers/{timer_id}/pause", h.moveTimer(h.Svc.PauseTimer))
	api("POST /api/v1/timers/{timer_id}/resume", h.moveTimer(h.Svc.ResumeTimer))
	api("POST /api/v1/timers/{timer_id}/stop", h.stopTimer)
	api("GET /api/v1/widgets/running-timer", h.runningTimerWidget)
	api("GET /api/v1/expenses", h.listExpenses)
	api("POST /api/v1/expenses", h.createExpense)
	api("POST /api/v1/expenses:bulk", h.bulkExpenses)
	api("GET /api/v1/expenses/{expense_id}", h.getExpense)
	api("PATCH /api/v1/expenses/{expense_id}", h.patchExpense)
	api("GET /api/v1/expenses/{expense_id}/history", h.history("expense", "expense_id"))
	api("PUT /api/v1/expenses/{expense_id}/custom-fields", h.putCustom(practice.RecordExpense, "expense_id"))
	api("GET /api/v1/invoices", h.listInvoices)
	api("POST /api/v1/invoice-drafts", h.draftInvoices)
	api("POST /api/v1/invoices:bulk", h.bulkInvoices)
	api("GET /api/v1/invoices/{invoice_id}", h.getInvoice)
	api("PATCH /api/v1/invoices/{invoice_id}", h.patchInvoice)
	api("GET /api/v1/invoices/{invoice_id}/history", h.history("invoice", "invoice_id"))
	api("PUT /api/v1/invoices/{invoice_id}/draft", h.editDraft)
	api("POST /api/v1/invoices/{invoice_id}/approve", h.approve)
	api("POST /api/v1/invoices/{invoice_id}/send", h.send)
	api("GET /api/v1/invoices/{invoice_id}/pdf", h.pdf)
	api("POST /api/v1/invoices/{invoice_id}/void", h.void)
	api("GET /api/v1/invoices/{invoice_id}/apply-trust", h.getApplyTrust)
	api("POST /api/v1/invoices/{invoice_id}/apply-trust", h.applyTrust)
	api("POST /api/v1/invoices/{invoice_id}/write-off", h.writeOff)
	api("POST /api/v1/invoices/{invoice_id}/replenishment-requests", h.replenish)
	api("GET /api/v1/payments", h.listPayments)
	api("POST /api/v1/payments", h.createPayment)
	api("POST /api/v1/payments:bulk", h.bulkPayments)
	api("POST /api/v1/payments/processor-initializations", h.initiateProcessor)
	api("GET /api/v1/payments/{payment_id}", h.getPayment)
	api("POST /api/v1/payments/{payment_id}/status", h.paymentStatus)
	api("POST /api/v1/payments/{payment_id}/reverse", h.reversePayment)
	api("GET /api/v1/payments/{payment_id}/refunds", h.listRefunds)
	api("POST /api/v1/payments/{payment_id}/refunds", h.createRefund)
	api("POST /api/v1/payments/{payment_id}/refunds/{refund_id}/status", h.refundStatus)
	api("POST /api/v1/payments/{payment_id}/check-refund", h.checkRefund)
	api("POST /api/v1/payments/check-lawpay", h.checkLawPay)
	api("GET /api/v1/billing/worklist", h.worklist)
	api("POST /api/v1/billing/flat-fees/{matter_id}/apply", h.applyFlatFee)
	for name, fn := range map[string]func(context.Context, domain.Principal, ReportFilter) (Report, error){
		"unbilled-time": h.Svc.UnbilledReport, "time-by-user": h.Svc.TimeByUserReport, "ar-aging": h.Svc.ARAgingReport,
		"payments-received": h.Svc.PaymentsReport, "write-offs": h.Svc.WriteOffsReport,
	} {
		fn, name := fn, name
		api("GET /api/v1/reports/"+name, func(w http.ResponseWriter, r *http.Request, p domain.Principal) {
			if name == "unbilled-time" && q(r, "format") != "csv" {
				h.unbilledJSON(w, r, p)
				return
			}
			h.report(w, r, p, fn)
		})
	}
	h.pageRoutes(mux)
	return mux
}

func (h *Handler) principal(r *http.Request) (domain.Principal, error) {
	if h.Principal == nil {
		return domain.Principal{}, domain.Unauthenticated("sign in required")
	}
	return h.Principal(r)
}

func writeErr(w http.ResponseWriter, err error) {
	var payment *PaymentError
	if errors.As(err, &payment) {
		body := map[string]any{"code": payment.Code, "message": payment.Message, "error": payment.Message}
		if payment.Details != nil {
			body["details"] = payment.Details
		}
		writeJSON(w, payment.HTTPStatus, body)
		return
	}
	var api *domain.APIError
	if errors.As(err, &api) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(api.HTTPStatus())
		_ = json.NewEncoder(w).Encode(api)
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(domain.APIError{Code: "internal", Message: "Billing couldn't finish that. Try again. If it keeps failing, use Report a problem at the bottom of the sidebar."})
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func respond(w http.ResponseWriter, code int, body any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	if code == http.StatusNoContent {
		w.WriteHeader(code)
		return
	}
	writeJSON(w, code, body)
}

// readBody reads at most 1 MiB and decodes it strictly into dst.
func readBody(r *http.Request, dst any) ([]byte, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err != nil {
		return nil, domain.Invalid("body", "too large or unreadable")
	}
	if dst == nil {
		return raw, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return nil, domain.Invalid("body", "invalid JSON: "+err.Error())
	}
	return raw, nil
}

type idemRecord struct {
	Fingerprint string          `json:"fingerprint"`
	Status      int             `json:"status"`
	Body        json.RawMessage `json:"body"`
	// Checkout is the processor initialization an autopay submission made, when its answer
	// carried a payment module's authorization_url. Body then holds the answer without the
	// address, and a replay opens the module's page again for that same initialization.
	Checkout domain.ID `json:"checkout,omitempty"`
}

// idemClaim is the Idempotency-Key of the request a write runs for, carried in its
// context so a service can bind the key inside its own transaction (claimIdempotency).
type idemClaim struct {
	ID          string
	Fingerprint string
}

type idemClaimKey struct{}

// errIdemClaimed is a write whose Idempotency-Key another request already bound; nothing
// it did committed, and the handler answers with that request's result instead.
var errIdemClaimed = errors.New("billing: the Idempotency-Key is bound to another request")

// claimIdempotency binds the request's Idempotency-Key, if it has one, to processor
// initialization row inside t, before any checkout for it opens. The key's row is inserted
// only when no row holds it (billing_records' primary key), so of two first submissions
// with one key only one commits an initialization and its grant; the other's transaction
// rolls back with errIdemClaimed. The stored answer never holds a module page's address.
func (t *txn) claimIdempotency(row ProcessorInit) error {
	claim, _ := t.ctx.Value(idemClaimKey{}).(*idemClaim)
	if claim == nil {
		return nil
	}
	body, err := json.Marshal(ProcessorInitView(row))
	if err != nil {
		return err
	}
	rec := idemRecord{Fingerprint: claim.Fingerprint, Status: http.StatusCreated, Body: body}
	if row.Checkout != nil {
		rec.Checkout = row.ID
	}
	return t.bindKey(claim.ID, rec)
}

// bindKey stores rec under the idempotency key id, inserting the key's row only when no
// other request holds it. errIdemClaimed means another request does.
func (t *txn) bindKey(id string, rec idemRecord) error {
	if pg, ok := t.s.d.Store.(*Postgres); ok {
		// Waits on another transaction inserting the same key, then inserts nothing if it
		// committed.
		res, err := audit.Conn(t.ctx, pg.pool).ExecContext(t.ctx, `INSERT INTO billing_records (kind, id, body) VALUES ($1, $2, '{}') ON CONFLICT (kind, id) DO NOTHING`, kindIdem, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == int64(planZero) {
			return errIdemClaimed
		}
	} else {
		var held idemRecord
		if err := t.s.d.Store.Get(t.ctx, kindIdem, id, &held); err == nil {
			return errIdemClaimed
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return t.s.d.Store.Put(t.ctx, kindIdem, id, rec)
}

// beginApplyTrustClaim binds the request's Idempotency-Key at the start of the apply-trust
// transaction, so a concurrent first request with the same key writes nothing.
func (t *txn) beginApplyTrustClaim() error {
	claim, _ := t.ctx.Value(idemClaimKey{}).(*idemClaim)
	if claim == nil {
		return nil
	}
	return t.bindKey(claim.ID, idemRecord{Fingerprint: claim.Fingerprint, Status: http.StatusOK, Body: json.RawMessage("null")})
}

// finishApplyTrustClaim stores the apply-trust result on the key this transaction already bound.
// With no claim the serialized view is unused, so labels are not loaded here.
func (t *txn) finishApplyTrustClaim(res ApplyTrustResult) error {
	claim, _ := t.ctx.Value(idemClaimKey{}).(*idemClaim)
	if claim == nil {
		return nil
	}
	enc, err := json.Marshal(t.s.applyTrustView(t.ctx, res))
	if err != nil {
		return err
	}
	return t.s.d.Store.Put(t.ctx, kindIdem, claim.ID, idemRecord{Fingerprint: claim.Fingerprint, Status: http.StatusOK, Body: enc})
}

// write decodes the body into dst and runs fn once per Idempotency-Key: a replay with the same
// body returns the stored result; another body with that key is a conflict and writes nothing.
func (h *Handler) write(w http.ResponseWriter, r *http.Request, p domain.Principal, dst any, fn func() (int, any, error)) {
	h.writeClaimed(w, r, p, dst, func(context.Context) (int, any, error) { return fn() })
}

// writeClaimed is write with the request's context for fn, which carries the key's claim.
// A service that binds the key in its own transaction (claimIdempotency) makes concurrent
// first requests with one key safe; with it, a request that finds the key bound answers
// with the first request's result, or a conflict while that request is still opening its
// checkout. ponytail: ceiling: a write whose service doesn't claim the key stores its
// result after the business commit, so two concurrent first requests with one key can both
// run. Upgrade path: call claimIdempotency in that write's transaction, as
// InitiateProcessorPayment does. Trigger: a module or importer that retries in parallel.
func (h *Handler) writeClaimed(w http.ResponseWriter, r *http.Request, p domain.Principal, dst any, fn func(ctx context.Context) (int, any, error)) {
	raw, err := readBody(r, dst)
	if err != nil {
		writeErr(w, err)
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		code, body, err := fn(r.Context())
		respond(w, code, body, err)
		return
	}
	id, legacyID, fp, legacyFP := applyTrustAPILookup(p, r, key, raw)
	trustRequest, _ := dst.(*invoiceTrustBody)
	var rec idemRecord
	if held, found, err := h.Svc.idemRecord(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	} else if found {
		rec = held
		h.replay(w, r, p, rec, trustRequest, fp, legacyFP)
		return
	}
	if held, found, err := h.Svc.idemRecord(r.Context(), legacyID); err != nil {
		writeErr(w, err)
		return
	} else if found {
		rec = held
		h.replay(w, r, p, rec, trustRequest, fp, legacyFP)
		return
	}
	if applyTrustAPI(r) {
		if _, found, err := h.Svc.otherApplyTrustAPILegacy(r.Context(), p, key, applyTrustInvoiceID(r)); err != nil {
			writeErr(w, err)
			return
		} else if found {
			writeJSON(w, http.StatusConflict, domain.APIError{Code: "idempotency_conflict", Message: "this Idempotency-Key was used with a different body"})
			return
		}
	}
	code, body, err := fn(context.WithValue(r.Context(), idemClaimKey{}, &idemClaim{ID: id, Fingerprint: fp}))
	if errors.Is(err, errIdemClaimed) {
		held, found, getErr := h.Svc.idemRecord(r.Context(), id)
		if getErr != nil {
			writeErr(w, getErr)
			return
		}
		if !found {
			held, found, getErr = h.Svc.idemRecord(r.Context(), legacyID)
			if getErr != nil {
				writeErr(w, getErr)
				return
			}
		}
		if !found && applyTrustAPI(r) {
			held, found, getErr = h.Svc.otherApplyTrustAPILegacy(r.Context(), p, key, applyTrustInvoiceID(r))
			if getErr != nil {
				writeErr(w, getErr)
				return
			}
			if found {
				writeJSON(w, http.StatusConflict, domain.APIError{Code: "idempotency_conflict", Message: "this Idempotency-Key was used with a different body"})
				return
			}
		}
		if !found {
			writeErr(w, err)
			return
		}
		h.replay(w, r, p, held, trustRequest, fp, legacyFP)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if code == http.StatusNoContent {
		_ = h.Svc.d.Store.Put(context.WithoutCancel(r.Context()), kindIdem, id, idemRecord{Fingerprint: fp, Status: code, Body: json.RawMessage("null")})
		w.WriteHeader(code)
		return
	}
	enc, err := json.Marshal(body)
	if err != nil {
		writeErr(w, err)
		return
	}
	// A preview must never persist even an idempotency response row. An answer carrying a
	// payment module's authorization_url (payment.plans.v1) keeps the key bound to its
	// processor initialization, without the address, which is never stored; a replay opens
	// the module's page again for that initialization. Any other such answer isn't kept.
	preview, _ := body.(map[string]any)
	_, moduleURL := preview["authorization_url"]
	switch {
	case preview["preview"] == true || code >= http.StatusBadRequest:
	case moduleURL:
		if init, ok := preview["id"].(domain.ID); ok && r.URL.Path == "/api/v1/payments/processor-initializations" {
			kept := map[string]any{}
			for k, v := range preview {
				if k != "authorization_url" {
					kept[k] = v
				}
			}
			if stored, err := json.Marshal(kept); err == nil {
				_ = h.Svc.d.Store.Put(context.WithoutCancel(r.Context()), kindIdem, id, idemRecord{Fingerprint: fp, Status: code, Body: stored, Checkout: init})
			}
		}
	default:
		_ = h.Svc.d.Store.Put(context.WithoutCancel(r.Context()), kindIdem, id, idemRecord{Fingerprint: fp, Status: code, Body: enc})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(enc, '\n'))
}

// replay answers a request whose Idempotency-Key is already bound to rec: a conflict for
// another body, the stored result for the same one, or, for an autopay checkout, the
// module's page opened again for the same initialization after the caller is checked again.
func (h *Handler) replay(w http.ResponseWriter, r *http.Request, p domain.Principal, rec idemRecord, trustRequest *invoiceTrustBody, fp, legacyFP string) {
	if !fingerprintMatches(rec.Fingerprint, fp, legacyFP) {
		writeJSON(w, http.StatusConflict, domain.APIError{Code: "idempotency_conflict", Message: "this Idempotency-Key was used with a different body"})
		return
	}
	if applyTrustAPI(r) {
		if stored := storedApplyTrustInvoiceID(rec.Body); stored != "" && stored != applyTrustInvoiceID(r) {
			writeJSON(w, http.StatusConflict, domain.APIError{Code: "idempotency_conflict", Message: "this Idempotency-Key was used with a different body"})
			return
		}
	}
	w.Header().Set("Idempotent-Replay", "true")
	if !rec.Checkout.IsZero() {
		row, err := h.Svc.ReopenAutopayCheckout(r.Context(), p, rec.Checkout)
		if err != nil {
			writeErr(w, err)
			return
		}
		view := ProcessorInitView(row)
		view["authorization_url"] = row.AuthorizationURL
		writeJSON(w, rec.Status, view)
		return
	}
	if rec.Status == http.StatusNoContent {
		w.WriteHeader(rec.Status)
		return
	}
	body := rec.Body
	if applyTrustAPI(r) && trustRequest != nil {
		amount, err := trustRequest.amount()
		if err != nil {
			writeErr(w, err)
			return
		}
		hydrated, err := h.hydrateApplyTrustReplay(r.Context(), rec.Body, amount)
		if err != nil {
			writeErr(w, err)
			return
		}
		body = hydrated
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rec.Status)
	_, _ = w.Write(body)
}

// pageOf slices items by the opaque cursor and limit. The cap is api.max_page_size.
func (h *Handler) pageOf(r *http.Request, n int) (from, to int, next *string, limit int, err error) {
	ctx := r.Context()
	maxSize := h.Svc.settingInt(ctx, "api.max_page_size")
	limit = h.Svc.settingInt(ctx, "api.page_size")
	if limit > maxSize {
		limit = maxSize
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		l, convErr := strconv.Atoi(v)
		if convErr != nil || !positive(int64(l)) {
			return 0, 0, nil, 0, domain.Invalid("limit", "must be a positive integer")
		}
		if l > maxSize {
			return 0, 0, nil, 0, domain.Invalid("limit", "is above api.max_page_size")
		}
		limit = l
	}
	if c := r.URL.Query().Get("cursor"); c != "" {
		raw, decErr := base64.RawURLEncoding.DecodeString(c)
		off, convErr := strconv.Atoi(strings.TrimPrefix(string(raw), "o:"))
		if decErr != nil || convErr != nil || negative(int64(off)) || !strings.HasPrefix(string(raw), "o:") {
			return 0, 0, nil, 0, domain.Invalid("cursor", "is not a cursor from this list")
		}
		from = off
	}
	if from > n {
		from = n
	}
	to = from + limit
	if to < n {
		c := base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(to)))
		next = &c
	} else {
		to = n
	}
	return from, to, next, limit, nil
}

// list writes a page of JSON items, or every row as CSV when format=csv.
func (h *Handler) list(w http.ResponseWriter, r *http.Request, name string, items []any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	if items == nil {
		items = []any{}
	}
	if r.URL.Query().Get("format") == "csv" {
		writeCSV(w, name, items)
		return
	}
	from, to, next, limit, err := h.pageOf(r, len(items))
	if err != nil {
		writeErr(w, err)
		return
	}
	pageItems := items[from:to]
	if pageItems == nil {
		pageItems = []any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": pageItems, "page": map[string]any{"limit": limit, "next_cursor": next}})
}

func writeCSV(w http.ResponseWriter, name string, items []any) {
	rep := Report{Report: name, Rows: []map[string]any{}}
	for _, it := range items {
		b, _ := json.Marshal(it)
		var m map[string]any
		// UseNumber keeps each number's exact JSON text, so large cents stay exact in CSV.
		// The json.Number stays typed so cell() writes it as a number: only real strings
		// get formula neutralisation, and -1000 cents is not turned into the text '-1000.
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		_ = dec.Decode(&m)
		for k, v := range m {
			switch x := v.(type) {
			case []any, map[string]any:
				enc, _ := json.Marshal(x)
				m[k] = string(enc)
			}
		}
		if rep.Columns == nil {
			for k := range m {
				rep.Columns = append(rep.Columns, k)
			}
			sort.Strings(rep.Columns)
		}
		rep.Rows = append(rep.Rows, m)
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.csv"`)
	_ = rep.WriteCSV(w)
}

func q(r *http.Request, k string) string { return r.URL.Query().Get(k) }

func qBool(r *http.Request, k string) (*bool, error) {
	v := q(r, k)
	if v == "" {
		return nil, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return nil, domain.Invalid(k, "must be true or false")
	}
	return &b, nil
}

func anys[T any, V any](rows []T, view func(T) V) []any {
	out := make([]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, view(r))
	}
	return out
}

// Fee items and types.

type feeItemBody struct {
	Name               *string       `json:"name"`
	Description        *string       `json:"description"`
	DefaultAmountCents *domain.Cents `json:"default_amount_cents"`
	// null clears the practice area; leaving it out keeps it.
	PracticeAreaID nullable[domain.ID] `json:"practice_area_id"`
	Active         *bool               `json:"active"`
}

func (b feeItemBody) input() FeeItemInput {
	area := b.PracticeAreaID.v
	if b.PracticeAreaID.set && area == nil {
		area = new(domain.ID)
	}
	return FeeItemInput{b.Name, b.Description, b.DefaultAmountCents, area, b.Active}
}

func (h *Handler) listFeeItems(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	active, err := qBool(r, "active")
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Svc.FeeItems(r.Context(), p, active)
	h.list(w, r, "fee-items", anys(rows, feeItemView), err)
}

func (h *Handler) createFeeItem(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body feeItemBody
	h.write(w, r, p, &body, func() (int, any, error) {
		row, err := h.Svc.CreateFeeItem(r.Context(), p, body.input())
		return http.StatusCreated, feeItemView(row), err
	})
}

func (h *Handler) getFeeItem(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.FeeItem(r.Context(), p, domain.ID(r.PathValue("fee_item_id")))
	respond(w, http.StatusOK, feeItemView(row), err)
}

func (h *Handler) patchFeeItem(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body feeItemBody
	h.write(w, r, p, &body, func() (int, any, error) {
		row, err := h.Svc.UpdateFeeItem(r.Context(), p, domain.ID(r.PathValue("fee_item_id")), body.input())
		return http.StatusOK, feeItemView(row), err
	})
}

type typeBody struct {
	Name   *string `json:"name"`
	Active *bool   `json:"active"`
}

// expenseTypeBody adds an expense type's own markup percent. null clears it, so the type
// uses the firm default; leaving it out keeps it.
type expenseTypeBody struct {
	typeBody
	MarkupPercent optInt `json:"markup_percent"`
}

// optInt tells a JSON field that is left out from one sent as null.
type optInt struct {
	Set   bool
	Value *int
}

func (o *optInt) UnmarshalJSON(b []byte) error {
	o.Set = true
	return json.Unmarshal(b, &o.Value)
}

func (b expenseTypeBody) input() TypeInput {
	return TypeInput{b.Name, b.Active, b.MarkupPercent.Set, b.MarkupPercent.Value}
}

// typeDst is where a type body decodes. An activity type body has no markup_percent, so one
// sent there is refused as an unknown field.
func typeDst(expense bool, body *expenseTypeBody) any {
	if expense {
		return body
	}
	return &body.typeBody
}

func (h *Handler) listTypes(w http.ResponseWriter, r *http.Request, p domain.Principal, expense bool) {
	active, err := qBool(r, "active")
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Svc.Types(r.Context(), p, expense, active)
	h.list(w, r, "types", anys(rows, typeViewOf(expense)), err)
}

func (h *Handler) createType(w http.ResponseWriter, r *http.Request, p domain.Principal, expense bool) {
	var body expenseTypeBody
	h.write(w, r, p, typeDst(expense, &body), func() (int, any, error) {
		row, err := h.Svc.CreateType(r.Context(), p, expense, body.input())
		return http.StatusCreated, typeViewOf(expense)(row), err
	})
}

func (h *Handler) patchType(w http.ResponseWriter, r *http.Request, p domain.Principal, expense bool, param string) {
	var body expenseTypeBody
	h.write(w, r, p, typeDst(expense, &body), func() (int, any, error) {
		row, err := h.Svc.UpdateType(r.Context(), p, expense, domain.ID(r.PathValue(param)), body.input())
		return http.StatusOK, typeViewOf(expense)(row), err
	})
}

// Time entries.

type timeBody struct {
	MatterID       *domain.ID       `json:"matter_id"`
	UserID         *domain.ID       `json:"user_id"`
	WorkedOn       *string          `json:"worked_on"`
	Increments     *int             `json:"increments"`
	Description    *string          `json:"description"`
	ActivityTypeID *domain.ID       `json:"activity_type_id"`
	Billable       *bool            `json:"billable"`
	RateCents      *domain.Cents    `json:"rate_cents"`
	Source         *string          `json:"source"`
	CustomFields   []map[string]any `json:"custom_fields"`
}

// errCustomPending is returned while custom fields on time entries and expenses are not wired.
var errCustomPending = domain.Invalid("custom_fields", "custom fields on time entries and expenses are not available yet")

func (b timeBody) input() (TimeInput, error) {
	if len(b.CustomFields) > 0 {
		return TimeInput{}, errCustomPending
	}
	return TimeInput{b.MatterID, b.UserID, b.WorkedOn, b.Increments, b.Description, b.ActivityTypeID, b.Billable, b.RateCents, b.Source}, nil
}

func (h *Handler) listTime(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	billable, err := qBool(r, "billable")
	if err != nil {
		writeErr(w, err)
		return
	}
	f := TimeFilter{MatterID: domain.ID(q(r, "matter_id")), UserID: domain.ID(q(r, "user_id")),
		FromDate: q(r, "from_date"), ToDate: q(r, "to_date"), Billable: billable, InvoiceID: domain.ID(q(r, "invoice_id"))}
	if q(r, "format") != "csv" {
		// A JSON page needs the rows up to its end and one more to know a next page exists.
		from, _, _, limit, err := h.pageOf(r, math.MaxInt)
		if err != nil {
			writeErr(w, err)
			return
		}
		f.Max = from + limit + 1
	}
	rows, err := h.Svc.TimeEntries(r.Context(), p, f)
	h.list(w, r, "time-entries", anys(rows, h.timeView), err)
}

func (h *Handler) createTime(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body timeBody
	h.write(w, r, p, &body, func() (int, any, error) {
		in, err := body.input()
		if err != nil {
			return 0, nil, err
		}
		row, err := h.Svc.CreateTime(r.Context(), p, in)
		return http.StatusCreated, h.timeView(row), err
	})
}

func (h *Handler) bulkTime(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Items []timeBody `json:"items"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		items := make([]TimeInput, 0, len(body.Items))
		for _, b := range body.Items {
			in, err := b.input()
			if err != nil {
				return 0, nil, err
			}
			items = append(items, in)
		}
		rows, err := h.Svc.BulkTime(r.Context(), p, items)
		return http.StatusCreated, map[string]any{"data": anys(rows, h.timeView)}, err
	})
}

func (h *Handler) getTime(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.TimeEntry(r.Context(), p, domain.ID(r.PathValue("time_entry_id")))
	respond(w, http.StatusOK, h.timeView(row), err)
}

func (h *Handler) patchTime(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body timeBody
	h.write(w, r, p, &body, func() (int, any, error) {
		in, err := body.input()
		if err != nil {
			return 0, nil, err
		}
		row, err := h.Svc.UpdateTime(r.Context(), p, domain.ID(r.PathValue("time_entry_id")), in)
		return http.StatusOK, h.timeView(row), err
	})
}

func (h *Handler) deleteTime(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	h.write(w, r, p, nil, func() (int, any, error) {
		return http.StatusNoContent, nil, h.Svc.DeleteTime(r.Context(), p, domain.ID(r.PathValue("time_entry_id")))
	})
}

func (h *Handler) history(entity, param string) func(http.ResponseWriter, *http.Request, domain.Principal) {
	return func(w http.ResponseWriter, r *http.Request, p domain.Principal) {
		rows, err := h.Svc.History(r.Context(), p, entity, domain.ID(r.PathValue(param)))
		h.list(w, r, entity+"-history", anys(rows, auditView), err)
	}
}

// Timers.

func (h *Handler) listTimers(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.Timers(r.Context(), p)
	h.list(w, r, "timers", anys(rows, timerView), err)
}

func (h *Handler) startTimer(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		MatterID    domain.ID `json:"matter_id"`
		Description string    `json:"description"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		row, created, err := h.Svc.StartTimerWith(r.Context(), p, body.MatterID, body.Description)
		code := http.StatusCreated
		if !created {
			code = http.StatusOK
		}
		return code, timerView(row), err
	})
}

func (h *Handler) getTimer(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.Timer(r.Context(), p, domain.ID(r.PathValue("timer_id")))
	if err == nil && row.StoppedAt != nil {
		err = domain.NotFound("timer")
	}
	respond(w, http.StatusOK, timerView(row), err)
}

func (h *Handler) moveTimer(fn func(context.Context, domain.Principal, domain.ID) (Timer, error)) func(http.ResponseWriter, *http.Request, domain.Principal) {
	return func(w http.ResponseWriter, r *http.Request, p domain.Principal) {
		h.write(w, r, p, nil, func() (int, any, error) {
			row, err := fn(r.Context(), p, domain.ID(r.PathValue("timer_id")))
			return http.StatusOK, timerView(row), err
		})
	}
}

func (h *Handler) patchTimer(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		MatterID       json.RawMessage `json:"matter_id"`
		Description    *string         `json:"description"`
		ActivityTypeID *domain.ID      `json:"activity_type_id"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		// matter_id null clears the timer's matter; omitted leaves it as it is.
		var matter *domain.ID
		if len(body.MatterID) > 0 {
			var id domain.ID
			if string(body.MatterID) != "null" {
				if err := json.Unmarshal(body.MatterID, &id); err != nil || id.IsZero() {
					return 0, nil, domain.Invalid("matter_id", "must be a matter id or null")
				}
			}
			matter = &id
		}
		row, err := h.Svc.UpdateTimer(r.Context(), p, domain.ID(r.PathValue("timer_id")), TimerInput{matter, body.Description, body.ActivityTypeID})
		return http.StatusOK, timerView(row), err
	})
}

func (h *Handler) discardTimer(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	h.write(w, r, p, nil, func() (int, any, error) {
		return http.StatusNoContent, nil, h.Svc.DiscardTimer(r.Context(), p, domain.ID(r.PathValue("timer_id")))
	})
}

// saveTimer stops the timer and saves its time entry in one step.
func (h *Handler) saveTimer(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		MatterID       *domain.ID `json:"matter_id"`
		UserID         *domain.ID `json:"user_id"`
		WorkedOn       *string    `json:"worked_on"`
		Increments     *int       `json:"increments"`
		Description    *string    `json:"description"`
		ActivityTypeID *domain.ID `json:"activity_type_id"`
		Billable       *bool      `json:"billable"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		in := TimeInput{MatterID: body.MatterID, UserID: body.UserID, WorkedOn: body.WorkedOn, Increments: body.Increments,
			Description: body.Description, ActivityTypeID: body.ActivityTypeID, Billable: body.Billable}
		tm, entry, err := h.Svc.SaveTimer(r.Context(), p, domain.ID(r.PathValue("timer_id")), in)
		if err != nil {
			return 0, nil, err
		}
		stopped := stoppedJSON{tm.ID, tm.MatterID, tm.UserID, ts(tm.StartedAt), ts(*tm.StoppedAt), tm.AccumulatedSeconds, "stopped", tm.TimeEntryID}
		return http.StatusOK, map[string]any{"timer": stopped, "time_entry": h.timeView(entry)}, nil
	})
}

func (h *Handler) stopTimer(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	h.write(w, r, p, nil, func() (int, any, error) {
		tm, entry, err := h.Svc.StopTimer(r.Context(), p, domain.ID(r.PathValue("timer_id")))
		if err != nil {
			return 0, nil, err
		}
		stopped := stoppedJSON{tm.ID, tm.MatterID, tm.UserID, ts(tm.StartedAt), ts(*tm.StoppedAt), tm.AccumulatedSeconds, "stopped", tm.TimeEntryID}
		return http.StatusOK, map[string]any{"timer": stopped, "time_entry": h.timeView(entry)}, nil
	})
}

func (h *Handler) runningTimerWidget(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.Timers(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	matter := domain.ID(q(r, "matter_id"))
	if err := h.Svc.checkBillingMatterFilter(r.Context(), p, matter); err != nil {
		writeErr(w, err)
		return
	}
	out := []any{}
	for _, t := range rows {
		if !matter.IsZero() && t.MatterID != matter {
			continue
		}
		title, target := "Timer", "/billing/time?matter_id="+string(t.MatterID)
		if t.MatterID.IsZero() {
			// As in the Timers popout: a timer may start before its matter is picked.
			title, target = "No matter yet", "/billing/timers"
		} else if m, err := h.Svc.d.Practice.Matter(r.Context(), t.MatterID); err == nil {
			title = m.Number + " " + m.Name
		}
		out = append(out, map[string]any{"id": t.ID, "title": title,
			"subtitle":    t.Status() + ", " + fmt.Sprint(t.AccumulatedSeconds/60) + " min counted",
			"target_path": target})
	}
	query := map[string]any{}
	if !matter.IsZero() {
		query["matter_id"] = matter
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": "running-timer", "title": "Running timer",
		"target": map[string]any{"path": "/billing/time", "query": query}, "page_path": "/billing/time", "rows": out})
}

// Expenses.

type expenseBody struct {
	MatterID      *domain.ID       `json:"matter_id"`
	IncurredOn    *string          `json:"incurred_on"`
	Description   *string          `json:"description"`
	AmountCents   *domain.Cents    `json:"amount_cents"`
	ExpenseTypeID *domain.ID       `json:"expense_type_id"`
	Billable      *bool            `json:"billable"`
	MarkupPercent *int             `json:"markup_percent"`
	ReceiptFileID *domain.ID       `json:"receipt_file_id"`
	Source        *string          `json:"source"`
	CustomFields  []map[string]any `json:"custom_fields"`
}

func (b expenseBody) input() (ExpenseInput, error) {
	if len(b.CustomFields) > 0 {
		return ExpenseInput{}, errCustomPending
	}
	return ExpenseInput{b.MatterID, b.IncurredOn, b.Description, b.AmountCents, b.ExpenseTypeID, b.Billable, b.MarkupPercent, b.ReceiptFileID, b.Source}, nil
}

func (h *Handler) listExpenses(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	billable, err := qBool(r, "billable")
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Svc.Expenses(r.Context(), p, ExpenseFilter{MatterID: domain.ID(q(r, "matter_id")), FromDate: q(r, "from_date"),
		ToDate: q(r, "to_date"), Billable: billable, InvoiceID: domain.ID(q(r, "invoice_id"))})
	h.list(w, r, "expenses", anys(rows, h.expenseView), err)
}

func (h *Handler) createExpense(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body expenseBody
	h.write(w, r, p, &body, func() (int, any, error) {
		in, err := body.input()
		if err != nil {
			return 0, nil, err
		}
		row, err := h.Svc.CreateExpense(r.Context(), p, in)
		return http.StatusCreated, h.expenseView(row), err
	})
}

func (h *Handler) bulkExpenses(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Items []expenseBody `json:"items"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		items := make([]ExpenseInput, 0, len(body.Items))
		for _, b := range body.Items {
			in, err := b.input()
			if err != nil {
				return 0, nil, err
			}
			items = append(items, in)
		}
		rows, err := h.Svc.BulkExpenses(r.Context(), p, items)
		return http.StatusCreated, map[string]any{"data": anys(rows, h.expenseView)}, err
	})
}

func (h *Handler) getExpense(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.Expense(r.Context(), p, domain.ID(r.PathValue("expense_id")))
	respond(w, http.StatusOK, h.expenseView(row), err)
}

func (h *Handler) patchExpense(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body expenseBody
	h.write(w, r, p, &body, func() (int, any, error) {
		in, err := body.input()
		if err != nil {
			return 0, nil, err
		}
		row, err := h.Svc.UpdateExpense(r.Context(), p, domain.ID(r.PathValue("expense_id")), in)
		return http.StatusOK, h.expenseView(row), err
	})
}

// Invoices.

func (h *Handler) listInvoices(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	f := InvoiceFilter{MatterID: domain.ID(q(r, "matter_id")), Status: q(r, "status"), FromDate: q(r, "from_date"), ToDate: q(r, "to_date")}
	if q(r, "format") != "csv" {
		from, _, _, limit, err := h.pageOf(r, math.MaxInt)
		if err != nil {
			writeErr(w, err)
			return
		}
		f.Max = from + limit + 1
	}
	rows, err := h.Svc.Invoices(r.Context(), p, f)
	client := ClientOnly(p)
	h.list(w, r, "invoices", anys(rows, func(i Invoice) any { return invoiceView(i, client) }), err)
}

func (h *Handler) getInvoice(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.Invoice(r.Context(), p, domain.ID(r.PathValue("invoice_id")))
	if moduleServiceCall(p) && !p.HasRole(domain.RoleAccountant) {
		respond(w, http.StatusOK, invoiceNotice(row), err)
		return
	}
	respond(w, http.StatusOK, invoiceView(row, ClientOnly(p)), err)
}

func (h *Handler) draftInvoices(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		MatterID  domain.ID   `json:"matter_id"`
		MatterIDs []domain.ID `json:"matter_ids"`
		FromDate  string      `json:"from_date"`
		ToDate    string      `json:"to_date"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		rows, err := h.Svc.DraftInvoices(r.Context(), p, DraftRequest(body))
		return http.StatusCreated, map[string]any{"data": anys(rows, func(i Invoice) any { return invoiceView(i, false) })}, err
	})
}

func (h *Handler) patchInvoice(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Number        *string `json:"number"`
		ClientMessage *string `json:"client_message"`
		InternalNotes *string `json:"internal_notes"`
		DisputeStatus *string `json:"dispute_status"`
		DisputeNotes  *string `json:"dispute_notes"`
		IssuedOn      *string `json:"issued_on"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		row, err := h.Svc.UpdateInvoice(r.Context(), p, domain.ID(r.PathValue("invoice_id")), InvoicePatch(body))
		return http.StatusOK, invoiceView(row, false), err
	})
}

func (h *Handler) editDraft(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Lines []struct {
			Kind        string        `json:"kind"`
			SourceID    *domain.ID    `json:"source_id"`
			Description string        `json:"description"`
			AmountCents *domain.Cents `json:"amount_cents"`
			FeeItemID   *domain.ID    `json:"fee_item_id"`
		} `json:"lines"`
		AdjustmentCents  *domain.Cents `json:"adjustment_cents"`
		AdjustmentReason *string       `json:"adjustment_reason"`
		ClientMessage    *string       `json:"client_message"`
		IssuedOn         *string       `json:"issued_on"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		if body.Lines == nil {
			return 0, nil, domain.Invalid("lines", "is required")
		}
		in := DraftEdit{AdjustmentCents: body.AdjustmentCents, AdjustmentReason: body.AdjustmentReason, ClientMessage: body.ClientMessage, IssuedOn: body.IssuedOn}
		for _, l := range body.Lines {
			li := LineInput{Kind: l.Kind, Description: l.Description, AmountCents: l.AmountCents}
			if l.SourceID != nil {
				li.SourceID = *l.SourceID
			}
			if l.FeeItemID != nil {
				li.FeeItemID = *l.FeeItemID
			}
			in.Lines = append(in.Lines, li)
		}
		row, err := h.Svc.EditDraft(r.Context(), p, domain.ID(r.PathValue("invoice_id")), in)
		return http.StatusOK, invoiceView(row, false), err
	})
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	h.write(w, r, p, nil, func() (int, any, error) {
		row, err := h.Svc.ApproveInvoice(r.Context(), p, domain.ID(r.PathValue("invoice_id")))
		return http.StatusOK, invoiceView(row, false), err
	})
}

func (h *Handler) send(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Deliver string `json:"deliver"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		row, err := h.Svc.SendInvoice(r.Context(), p, domain.ID(r.PathValue("invoice_id")), body.Deliver)
		return http.StatusOK, invoiceView(row, false), err
	})
}

func (h *Handler) pdf(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	inv, err := h.Svc.Invoice(r.Context(), p, domain.ID(r.PathValue("invoice_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	var pdf []byte
	// CORE-37: document of record replaces a rendered invoice for opening imports.
	// Explicit PDF negotiation (including MCP) streams bytes. Browser/default requests
	// redirect to the pinned version, checked through the same file access rules.
	// confirm_quarantine works like confirm on a file version download: any caller who
	// can read the file may confirm, and confirming opens no file the caller can't read.
	confirm := quarantineConfirmed(r)
	if inv.Imported && !inv.DocumentOfRecordFileID.IsZero() {
		if r.Header.Get("Accept") != "application/pdf" {
			path, pathErr := h.Svc.DocumentOfRecordURL(r.Context(), p, inv)
			if pathErr != nil {
				writeErr(w, pathErr)
				return
			}
			if confirm {
				path += "?confirm=true"
			}
			http.Redirect(w, r, path, http.StatusSeeOther)
			return
		}
		pdf, inv, err = h.Svc.DocumentOfRecordPDF(r.Context(), p, inv.ID, confirm)
	} else {
		pdf, inv, err = h.Svc.InvoicePDF(r.Context(), p, inv.ID)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="invoice-`+strings.Map(safeName, inv.Number)+`.pdf"`)
	_, _ = w.Write(pdf)
}

// quarantineConfirmed reads getInvoicePdf's confirm_quarantine query the way the files
// download reads confirm: only the exact value true confirms.
func quarantineConfirmed(r *http.Request) bool {
	return r.URL.Query().Get("confirm_quarantine") == "true"
}

func safeName(r rune) rune {
	if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
		return r
	}
	return '_'
}

type reasonBody struct {
	Reason string `json:"reason"`
}

func (h *Handler) void(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body reasonBody
	h.write(w, r, p, &body, func() (int, any, error) {
		row, err := h.Svc.VoidInvoice(r.Context(), p, domain.ID(r.PathValue("invoice_id")), body.Reason)
		return http.StatusOK, invoiceView(row, false), err
	})
}

type trustBody struct {
	ClientID       domain.ID     `json:"client_id"`
	TrustAccountID domain.ID     `json:"trust_account_id"`
	AmountCents    *domain.Cents `json:"amount_cents"`
}

type invoiceTrustBody struct {
	trustBody
	EffectiveOn string `json:"effective_on"`
	PaidAt      string `json:"paid_at"`
}

func (b trustBody) amount() (domain.Cents, error) {
	if b.AmountCents == nil {
		return 0, domain.Invalid("amount_cents", "an explicit amount is required")
	}
	return *b.AmountCents, nil
}

func (h *Handler) getApplyTrust(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	inv, err := h.Svc.invoice(r.Context(), domain.ID(r.PathValue("invoice_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Svc.readInvoice(r.Context(), p, inv); err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Svc.allowApplyTrustOptions(r.Context(), p, inv); err != nil {
		writeErr(w, err)
		return
	}
	col, err := h.Svc.CollectionsFor(r.Context(), p, inv)
	if err != nil {
		writeErr(w, err)
		return
	}
	out := invoiceApplyTrustJSON{InvoiceID: inv.ID, NeedChoice: col.NeedChoice(), SuggestedCents: int64(col.Suggested), Options: []applyTrustOptionJSON{}}
	for _, src := range col.Funded {
		out.Options = append(out.Options, applyTrustOptionJSON{
			TrustAccountID: src.AccountID, Label: src.AccountLabel, MatterID: inv.MatterID, MatterLabel: src.MatterLabel,
			AvailableCents: int64(src.BalanceCents), ClientID: src.ClientID, ClientName: src.ClientName,
		})
	}
	respond(w, http.StatusOK, out, nil)
}

func (h *Handler) applyTrust(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body invoiceTrustBody
	h.writeClaimed(w, r, p, &body, func(ctx context.Context) (int, any, error) {
		amount, err := body.amount()
		if err != nil {
			return 0, nil, err
		}
		res, err := h.Svc.ApplyTrustResultOn(ctx, p, domain.ID(r.PathValue("invoice_id")), body.ClientID, body.TrustAccountID, amount, body.EffectiveOn, body.PaidAt)
		return http.StatusOK, h.Svc.applyTrustView(ctx, res), err
	})
}

func (h *Handler) writeOff(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		AmountCents *domain.Cents `json:"amount_cents"`
		Reason      string        `json:"reason"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		if body.AmountCents == nil {
			return 0, nil, domain.Invalid("amount_cents", "is required")
		}
		row, err := h.Svc.WriteOff(r.Context(), p, domain.ID(r.PathValue("invoice_id")), *body.AmountCents, body.Reason)
		return http.StatusOK, invoiceView(row, false), err
	})
}

func (h *Handler) replenish(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		MatterID  domain.ID     `json:"matter_id"`
		ClientID  domain.ID     `json:"client_id"`
		Amount    *domain.Cents `json:"amount_requested_cents"`
		InvoiceID *domain.ID    `json:"invoice_id"`
		Message   string        `json:"message"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		id := domain.ID(r.PathValue("invoice_id"))
		if body.Amount == nil {
			return 0, nil, domain.Invalid("amount_requested_cents", "an explicit amount is required")
		}
		if body.InvoiceID != nil && *body.InvoiceID != id {
			return 0, nil, domain.Invalid("invoice_id", "must match the path")
		}
		inv, err := h.Svc.Invoice(r.Context(), p, id)
		if err != nil {
			return 0, nil, err
		}
		if body.MatterID != inv.MatterID {
			return 0, nil, domain.Invalid("matter_id", "must be the invoice's matter")
		}
		out, err := h.Svc.RequestReplenishment(r.Context(), p, id, body.ClientID, *body.Amount, body.Message)
		return http.StatusCreated, out, err
	})
}

// Payments.

type rawField struct {
	set bool
	raw json.RawMessage
}

func (f *rawField) UnmarshalJSON(b []byte) error {
	f.set = true
	f.raw = append(f.raw[:0], b...)
	return nil
}

type paymentBody struct {
	FeeType                string        `json:"fee_type"`
	IsProBono              bool          `json:"is_pro_bono"`
	ContactID              domain.ID     `json:"contact_id"`
	MatterID               domain.ID     `json:"matter_id"`
	AmountCents            *domain.Cents `json:"amount_cents"`
	Destination            string        `json:"destination"`
	TrustAccountID         *domain.ID    `json:"trust_account_id"`
	Method                 string        `json:"method"`
	ReferenceNumber        string        `json:"reference_number"`
	Status                 string        `json:"status"`
	InvoiceID              *domain.ID    `json:"invoice_id"`
	Source                 string        `json:"source"`
	ReceivedOn             rawField      `json:"received_on"`
	Imported               bool          `json:"imported"`
	DefaultReceivedOn      bool          `json:"default_received_on"`
	ReplenishmentRequestID *domain.ID    `json:"replenishment_request_id"`
}

func (b paymentBody) input() (PaymentInput, error) {
	if b.AmountCents == nil {
		return PaymentInput{}, domain.Invalid("amount_cents", "is required")
	}
	in := PaymentInput{FeeType: b.FeeType, IsProBono: b.IsProBono, ContactID: b.ContactID, MatterID: b.MatterID, AmountCents: *b.AmountCents, Destination: b.Destination,
		Method: b.Method, ReferenceNumber: b.ReferenceNumber, Status: b.Status, Source: b.Source, Imported: b.Imported, DefaultReceivedOn: b.DefaultReceivedOn}
	if b.TrustAccountID != nil {
		in.TrustAccountID = *b.TrustAccountID
	}
	if b.InvoiceID != nil {
		in.InvoiceID = *b.InvoiceID
	}
	if b.ReceivedOn.set {
		in.ReceivedOnSet = true
		var s *string
		if err := json.Unmarshal(b.ReceivedOn.raw, &s); err != nil {
			return PaymentInput{}, domain.Invalid("received_on", "use YYYY-MM-DD")
		}
		if s != nil {
			in.ReceivedOn = *s
		}
	}
	if b.ReplenishmentRequestID != nil {
		in.ReplenishmentRequestID = *b.ReplenishmentRequestID
	}
	return in, nil
}

func (h *Handler) listPayments(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.Payments(r.Context(), p, PaymentFilter{MatterID: domain.ID(q(r, "matter_id")), InvoiceID: domain.ID(q(r, "invoice_id")),
		FromDate: q(r, "from_date"), ToDate: q(r, "to_date"), Status: q(r, "status")})
	if err != nil {
		h.list(w, r, "payments", nil, err)
		return
	}
	h.list(w, r, "payments", anys(h.Svc.labeledPaymentViews(r.Context(), rows), func(row paymentJSON) any { return row }), nil)
}

// moduleServiceCall is a module's own token with no viewer (CORE-01). Processor and
// refund writes need a task authorization; a bare service call is refused.
func moduleServiceCall(p domain.Principal) bool {
	return p.ModuleID != "" && p.UserID.IsZero() &&
		(p.Source == domain.SourceModule || p.Source == domain.SourceService)
}

func (h *Handler) createPayment(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body paymentBody
	h.write(w, r, p, &body, func() (int, any, error) {
		in, err := body.input()
		if err != nil {
			return 0, nil, err
		}
		var row Payment
		if grant := r.Header.Get(ProcessorHeader); grant != "" {
			if err := h.processorScopes(r, p, grant, in.Status != PayPending && in.Status != PayFailed); err != nil {
				return 0, nil, err
			}
			row, err = h.Svc.CreateProcessorPayment(r.Context(), p, grant, in)
		} else if moduleServiceCall(p) {
			return 0, nil, domain.Forbidden("a processor authorization is required")
		} else {
			row, err = h.Svc.CreatePayment(r.Context(), p, in)
		}
		return http.StatusCreated, h.Svc.labeledPaymentView(r.Context(), row), err
	})
}

func (h *Handler) bulkPayments(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Items []paymentBody `json:"items"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		items := make([]PaymentInput, 0, len(body.Items))
		for i, b := range body.Items {
			in, err := b.input()
			if err != nil {
				return 0, nil, paymentItemErr(true, i, err)
			}
			items = append(items, in)
		}
		rows, err := h.Svc.BulkPayments(r.Context(), p, items)
		return http.StatusCreated, map[string]any{"data": anys(h.Svc.labeledPaymentViews(r.Context(), rows), func(row paymentJSON) any { return row })}, err
	})
}

func (h *Handler) getPayment(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.Payment(r.Context(), p, domain.ID(r.PathValue("payment_id")))
	respond(w, http.StatusOK, h.Svc.labeledPaymentView(r.Context(), row), err)
}

func (h *Handler) paymentStatus(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	// A processor grant names its one payment and is checked by UpdateProcessorPaymentStatus,
	// which also refuses a LawPay payment; the module token alone may not read the payment.
	if r.Header.Get(ProcessorHeader) == "" {
		pay, err := h.Svc.Payment(r.Context(), p, domain.ID(r.PathValue("payment_id")))
		if err != nil {
			writeErr(w, err)
			return
		}
		if pay.Source == BuiltinLawPay {
			writeErr(w, domain.Forbidden("LawPay payment status is maintained by its payment flow and webhook"))
			return
		}
	}
	var body struct {
		Status string `json:"status"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		id := domain.ID(r.PathValue("payment_id"))
		if grant := r.Header.Get(ProcessorHeader); grant != "" {
			if err := h.processorScopes(r, p, grant, body.Status == PayCompleted); err != nil {
				return 0, nil, err
			}
			row, err := h.Svc.UpdateProcessorPaymentStatus(r.Context(), p, grant, id, body.Status)
			return http.StatusOK, h.Svc.labeledPaymentView(r.Context(), row), err
		}
		if moduleServiceCall(p) {
			return 0, nil, domain.Forbidden("a processor authorization is required")
		}
		row, err := h.Svc.UpdatePaymentStatus(r.Context(), p, id, body.Status)
		return http.StatusOK, h.Svc.labeledPaymentView(r.Context(), row), err
	})
}

func (h *Handler) reversePayment(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Reason      string `json:"reason"`
		EffectiveOn string `json:"effective_on"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		payID := domain.ID(r.PathValue("payment_id"))
		pay, err := h.Svc.Payment(r.Context(), p, payID)
		if err != nil {
			return 0, nil, err
		}
		// Reversing a trust-linked payment takes money back out of trust, so a
		// token needs trust:withdraw as well, before anything changes.
		// The published contract answers scope_denied here, so the token check's
		// own error goes back unchanged.
		if (!pay.TrustEntryID.IsZero() || pay.Destination == DestTrust) && h.Scopes != nil {
			if err := h.Scopes(r, "trust:withdraw"); err != nil {
				return 0, nil, err
			}
		}
		row, err := h.Svc.ReversePaymentOn(r.Context(), p, payID, body.Reason, body.EffectiveOn)
		return http.StatusOK, h.Svc.labeledPaymentView(r.Context(), row), err
	})
}

func (h *Handler) listRefunds(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListPaymentRefunds(r.Context(), p, domain.ID(r.PathValue("payment_id")))
	h.list(w, r, "payment_refunds", anys(rows, RefundView), err)
}

func (h *Handler) createRefund(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		AmountCents     *domain.Cents `json:"amount_cents"`
		Reason          string        `json:"reason"`
		ReferenceNumber string        `json:"reference_number"`
		Status          string        `json:"status"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		if body.AmountCents == nil {
			return 0, nil, domain.Invalid("amount_cents", "is required")
		}
		payID := domain.ID(r.PathValue("payment_id"))
		pay, err := h.Svc.Payment(r.Context(), p, payID)
		if err != nil {
			return 0, nil, err
		}
		if pay.Destination == DestTrust {
			if err := h.scopes(r, "trust:withdraw"); err != nil {
				return 0, nil, err
			}
		}
		row, err := h.Svc.CreatePaymentRefund(r.Context(), p, payID, RefundInput{
			AmountCents: *body.AmountCents, Reason: body.Reason, ReferenceNumber: body.ReferenceNumber, Status: body.Status,
		})
		return http.StatusCreated, RefundView(row), err
	})
}

// checkRefund brings in a refund made in LawPay (CheckLawPayRefund).
func (h *Handler) checkRefund(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	h.write(w, r, p, nil, func() (int, any, error) {
		row, err := h.Svc.CheckLawPayRefund(r.Context(), p, domain.ID(r.PathValue("payment_id")))
		return http.StatusOK, h.Svc.labeledPaymentView(r.Context(), row), err
	})
}

func (h *Handler) checkLawPay(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	out, err := h.Svc.CheckLawPay(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) refundStatus(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Status          string `json:"status"`
		ReferenceNumber string `json:"reference_number"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		payID := domain.ID(r.PathValue("payment_id"))
		refundID := domain.ID(r.PathValue("refund_id"))
		grant := r.Header.Get(RefundHeader)
		if grant == "" {
			pay, err := h.Svc.Payment(r.Context(), p, payID)
			if err != nil {
				return 0, nil, err
			}
			if pay.Destination == DestTrust && body.Status == RefundCompleted {
				if err := h.scopes(r, "trust:withdraw"); err != nil {
					return 0, nil, err
				}
			}
		}
		row, err := h.Svc.SetPaymentRefundStatus(r.Context(), p, payID, refundID,
			RefundStatusInput{Status: body.Status, ReferenceNumber: body.ReferenceNumber}, grant)
		return http.StatusOK, RefundView(row), err
	})
}

// Worklist and reports.

func (h *Handler) worklist(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	wl, err := h.Svc.Worklist(r.Context(), p)
	respond(w, http.StatusOK, worklistView(wl), err)
}

func (h *Handler) applyFlatFee(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body trustBody
	h.write(w, r, p, &body, func() (int, any, error) {
		amount, err := body.amount()
		if err != nil {
			return 0, nil, err
		}
		posted, _, err := h.Svc.ApplyFlatFee(r.Context(), p, domain.ID(r.PathValue("matter_id")), body.ClientID, body.TrustAccountID, amount)
		return http.StatusOK, posted.Result, err
	})
}

func (h *Handler) report(w http.ResponseWriter, r *http.Request, p domain.Principal, fn func(context.Context, domain.Principal, ReportFilter) (Report, error)) {
	rep, err := fn(r.Context(), p, reportFilterOf(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if q(r, "format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+rep.Report+`.csv"`)
		_ = rep.WriteCSV(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = rep.WriteJSON(w)
}

// unbilledJSON streams the unbilled report's JSON (Service.UnbilledJSON); the bytes are
// UnbilledReport's. An error before the first byte is an error response; one after it
// aborts the response, so a client never takes a cut-off body for a whole report.
func (h *Handler) unbilledJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	started, err := h.Svc.UnbilledJSON(r.Context(), p, reportFilterOf(r), func() io.Writer {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		return w
	})
	if err != nil {
		if started {
			panic(http.ErrAbortHandler)
		}
		writeErr(w, err)
	}
}

func reportFilterOf(r *http.Request) ReportFilter {
	return ReportFilter{MatterID: domain.ID(q(r, "matter_id")), UserID: domain.ID(q(r, "user_id")),
		FromDate: q(r, "from_date"), ToDate: q(r, "to_date"), AsOf: q(r, "as_of")}
}

// Fee agreements.

type feeAgreementBody struct {
	MatterID     *domain.ID             `json:"matter_id"`
	FeeType      *string                `json:"fee_type"`
	AmountCents  nullable[domain.Cents] `json:"amount_cents"`
	Services     *string                `json:"services_description"`
	Status       *string                `json:"status"`
	SignedOn     nullable[string]       `json:"signed_on"`
	VoidReason   *string                `json:"void_reason"`
	SignedFileID nullable[domain.ID]    `json:"signed_file_id"`
}

// nullable tells a JSON null (set to nothing) from an absent field (leave as is).
type nullable[T any] struct {
	set bool
	v   *T
}

func (n *nullable[T]) UnmarshalJSON(b []byte) error {
	n.set = true
	if string(b) == "null" {
		n.v = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.v = &v
	return nil
}

func (n nullable[T]) ptr() **T {
	if !n.set {
		return nil
	}
	return &n.v
}

func (b feeAgreementBody) input() FeeAgreementInput {
	return FeeAgreementInput{MatterID: b.MatterID, FeeType: b.FeeType, AmountCents: b.AmountCents.ptr(), Services: b.Services,
		Status: b.Status, SignedOn: b.SignedOn.ptr(), VoidReason: b.VoidReason, SignedFileID: b.SignedFileID.ptr()}
}

func (h *Handler) listFeeAgreements(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	q := r.URL.Query()
	rows, err := h.Svc.FeeAgreements(r.Context(), p, domain.ID(q.Get("matter_id")), q.Get("status"))
	h.list(w, r, "fee-agreements", anys(rows, feeAgreementView), err)
}

func (h *Handler) createFeeAgreement(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body feeAgreementBody
	h.write(w, r, p, &body, func() (int, any, error) {
		rows, err := h.Svc.CreateFeeAgreements(r.Context(), p, []FeeAgreementInput{body.input()}, false)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, feeAgreementView(rows[0]), nil
	})
}

func (h *Handler) bulkFeeAgreements(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Items []feeAgreementBody `json:"items"`
	}
	h.write(w, r, p, &body, func() (int, any, error) {
		in := make([]FeeAgreementInput, 0, len(body.Items))
		for _, b := range body.Items {
			in = append(in, b.input())
		}
		rows, err := h.Svc.CreateFeeAgreements(r.Context(), p, in, true)
		return http.StatusCreated, map[string]any{"data": anys(rows, feeAgreementView)}, err
	})
}

func (h *Handler) getFeeAgreement(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.FeeAgreement(r.Context(), p, domain.ID(r.PathValue("fee_agreement_id")))
	respond(w, http.StatusOK, feeAgreementView(row), err)
}

func (h *Handler) patchFeeAgreement(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body feeAgreementBody
	h.write(w, r, p, &body, func() (int, any, error) {
		row, err := h.Svc.UpdateFeeAgreement(r.Context(), p, domain.ID(r.PathValue("fee_agreement_id")), body.input())
		return http.StatusOK, feeAgreementView(row), err
	})
}

func (h *Handler) feeAgreementHistory(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.FeeAgreementHistory(r.Context(), p, domain.ID(r.PathValue("fee_agreement_id")))
	h.list(w, r, "fee-agreement-history", anys(rows, auditView), err)
}
