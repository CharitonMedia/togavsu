package calsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// maxBody bounds a request body at 1 MiB, the same guard the core handlers use. A
// Google service account key is a few kilobytes.
const maxBody = 1 << 20

// Idem runs one write once per caller, operation and Idempotency-Key, in one
// transaction (the core's idempotentTx). Nil runs fn as it is.
type Idem func(ctx context.Context, p domain.Principal, op, key string, body []byte, fn func(ctx context.Context) (int, any, error)) (int, any, error)

// Handler serves the calendar sync API (batch 3 PRD 6.7), its pages and the push
// notice endpoint. Every action goes through the Engine, which applies roles and walls.
type Handler struct {
	Sync      *Engine
	Principal func(*http.Request) (domain.Principal, error)
	Idem      Idem
	// Matters lists matter choices for the link form; nil takes a typed matter id.
	Matters calendar.Matters
	// Users lists active users for the admin's user calendar table.
	People func(ctx context.Context) ([]domain.User, error)
}

// NewHandler returns the handler.
func NewHandler(sync *Engine, principal func(*http.Request) (domain.Principal, error)) *Handler {
	return &Handler{Sync: sync, Principal: principal}
}

// Routes returns the calendar sync mux. The core mounts it beside the calendar.
func (h *Handler) Routes() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/v1/calendar/accounts", h.listAccounts)
	m.HandleFunc("POST /api/v1/calendar/accounts", h.saveAccount)
	m.HandleFunc("DELETE /api/v1/calendar/accounts/{account_id}", h.deleteAccount)
	m.HandleFunc("GET /api/v1/calendar/links", h.listLinks)
	m.HandleFunc("POST /api/v1/calendar/links", h.saveLink)
	m.HandleFunc("DELETE /api/v1/calendar/links/{link_id}", h.deleteLink)
	m.HandleFunc("POST /api/v1/calendar/links/{link_id}/sync", h.syncLink)
	m.HandleFunc("POST /api/v1/calendar/links/{link_id}/test", h.testLink)
	m.HandleFunc("POST /api/v1/calendar/events/{calendar_event_id}/link-matter", h.linkMatter)
	m.HandleFunc("GET /api/v1/calendar/deleted-events", h.listDeleted)
	m.HandleFunc("POST /api/v1/calendar/deleted-events/{calendar_event_id}/restore", h.restoreDeleted)
	m.HandleFunc("POST /calendar-sync/push/{link_id}", h.push)
	h.pageRoutes(m)
	return m
}

func (h *Handler) principal(r *http.Request) (domain.Principal, error) {
	if h.Principal == nil {
		return domain.Principal{}, domain.Unauthenticated("sign in")
	}
	p, err := h.Principal(r)
	if err != nil {
		return domain.Principal{}, err
	}
	if p.Source == domain.SourceSystem {
		return domain.Principal{}, domain.Unauthenticated("sign in")
	}
	return p, nil
}

// writeCaller authenticates a JSON write. A browser session (any Cookie header) must
// echo the CSRF cookie in X-CSRF-Token; a bearer call without cookies need not.
func (h *Handler) writeCaller(r *http.Request) (domain.Principal, error) {
	p, err := h.principal(r)
	if err != nil {
		return p, err
	}
	if r.Header.Get("Cookie") != "" {
		c, err := r.Cookie(practice.CSRFCookie)
		if err != nil || c.Value == "" || r.Header.Get("X-CSRF-Token") != c.Value {
			return domain.Principal{}, domain.Forbidden("the security token is missing or out of date; reload the page and try again. A call that sends cookies must also send the X-CSRF-Token header")
		}
	}
	return p, nil
}

func readBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		return nil, domain.Invalid("body", "request body is too large or unreadable")
	}
	return body, nil
}

func decodeStrict(body []byte, dst any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return domain.Invalid("body", "request body must be a JSON object with known fields: "+err.Error())
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func writeErr(w http.ResponseWriter, err error) {
	var api *domain.APIError
	if errors.As(err, &api) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(api.HTTPStatus())
		_ = json.NewEncoder(w).Encode(api)
		return
	}
	writeJSON(w, http.StatusInternalServerError, domain.APIError{Code: "internal", Message: "Calendar sync couldn't finish that. Try again. If it keeps failing, use Report a problem at the bottom of the sidebar."})
}

// write runs one JSON write: caller, body, the Idempotency-Key transaction, answer.
func (h *Handler) write(w http.ResponseWriter, r *http.Request, op string, run func(ctx context.Context, p domain.Principal, body []byte) (int, any, error)) {
	p, err := h.writeCaller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	body, err := readBody(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	fn := func(ctx context.Context) (int, any, error) { return run(ctx, p, body) }
	var status int
	var out any
	if h.Idem != nil {
		status, out, err = h.Idem(r.Context(), p, op, r.Header.Get("Idempotency-Key"), body, fn)
	} else {
		status, out, err = fn(r.Context())
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	writeJSON(w, status, out)
}

// --- wire shapes ---

func rfc(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

func nullID(id domain.ID) any {
	if id.IsZero() {
		return nil
	}
	return string(id)
}

// AccountJSON is the CalendarAccount body. It never carries the credential, only
// whether one is stored.
func (h *Handler) accountJSON(ctx context.Context, a Account) map[string]any {
	set := false
	if v, err := h.Sync.d.Settings.Get(ctx, a.SecretRef); err == nil {
		set = v != ""
	}
	return map[string]any{
		"id": a.ID, "provider": a.Provider, "label": a.Label, "status": a.Status, "last_error": a.LastError,
		"service_account_email": a.Settings.ServiceAccountEmail, "tenant_id": a.Settings.TenantID, "client_id": a.Settings.ClientID,
		"delegated_admin": a.DelegatedAdmin, "secret_set": set, "created_at": rfc(a.CreatedAt),
	}
}

// linkJSON is the CalendarLink body. failed_changes counts the changes the calendar
// kept refusing until they were marked failed; Sync now tries them again.
func (h *Handler) linkJSON(ctx context.Context, l Link) (map[string]any, error) {
	failed, err := h.Sync.failedCopies(ctx, l.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id": l.ID, "account_id": l.AccountID, "owner_user_id": nullID(l.OwnerUserID), "calendar_id": l.ExternalCalendarID,
		"last_sync_at": rfc(l.LastSyncAt), "last_error": l.LastError, "push_active": l.WatchID != "", "push_expires_at": rfc(l.WatchExpires),
		"failed_changes": len(failed), "created_at": rfc(l.CreatedAt),
	}, nil
}

func deletedJSON(p domain.Principal, d Deleted) map[string]any {
	e := d.Event
	title := e.Title
	if e.BusyOnly && e.ExternalOwner != p.UserID {
		title = calendar.BusyTitle
	}
	return map[string]any{
		"calendar_event_id": e.ID, "title": title, "kind": e.Kind, "matter_id": nullID(e.MatterID),
		"starts_at": rfc(e.Start()), "ends_at": rfc(e.End()), "all_day": e.AllDay, "summary": d.Summary, "deleted_at": rfc(d.DeletedAt),
	}
}

// --- handlers ---

func (h *Handler) listAccounts(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Sync.Accounts(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		data = append(data, h.accountJSON(r.Context(), a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

type accountBody struct {
	Provider       string `json:"provider"`
	Label          string `json:"label"`
	Secret         string `json:"secret"`
	DelegatedAdmin string `json:"delegated_admin"`
	TenantID       string `json:"tenant_id"`
	ClientID       string `json:"client_id"`
}

func (h *Handler) saveAccount(w http.ResponseWriter, r *http.Request) {
	h.write(w, r, "saveCalendarAccount", func(ctx context.Context, p domain.Principal, body []byte) (int, any, error) {
		var b accountBody
		if err := decodeStrict(body, &b); err != nil {
			return 0, nil, err
		}
		a, err := h.Sync.SaveAccount(ctx, p, AccountInput(b))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, h.accountJSON(ctx, a), nil
	})
}

func (h *Handler) deleteAccount(w http.ResponseWriter, r *http.Request) {
	h.write(w, r, "deleteCalendarAccount", func(ctx context.Context, p domain.Principal, _ []byte) (int, any, error) {
		return http.StatusNoContent, nil, h.Sync.DeleteAccount(ctx, p, domain.ID(r.PathValue("account_id")))
	})
}

func (h *Handler) listLinks(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Sync.Links(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]any, 0, len(rows))
	for _, l := range rows {
		row, err := h.linkJSON(r.Context(), l)
		if err != nil {
			writeErr(w, err)
			return
		}
		data = append(data, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

type linkBody struct {
	AccountID   string  `json:"account_id"`
	OwnerUserID *string `json:"owner_user_id"`
	CalendarID  string  `json:"calendar_id"`
}

func (h *Handler) saveLink(w http.ResponseWriter, r *http.Request) {
	h.write(w, r, "saveCalendarLink", func(ctx context.Context, p domain.Principal, body []byte) (int, any, error) {
		var b linkBody
		if err := decodeStrict(body, &b); err != nil {
			return 0, nil, err
		}
		in := LinkInput{AccountID: domain.ID(b.AccountID), CalendarID: b.CalendarID}
		if b.OwnerUserID != nil {
			in.OwnerUserID = domain.ID(*b.OwnerUserID)
		}
		l, err := h.Sync.SaveLink(ctx, p, in)
		if err != nil {
			return 0, nil, err
		}
		row, err := h.linkJSON(ctx, l)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, row, nil
	})
}

func (h *Handler) deleteLink(w http.ResponseWriter, r *http.Request) {
	h.write(w, r, "deleteCalendarLink", func(ctx context.Context, p domain.Principal, _ []byte) (int, any, error) {
		return http.StatusNoContent, nil, h.Sync.DeleteLink(ctx, p, domain.ID(r.PathValue("link_id")))
	})
}

func (h *Handler) syncLink(w http.ResponseWriter, r *http.Request) {
	h.write(w, r, "syncCalendarLink", func(ctx context.Context, p domain.Principal, body []byte) (int, any, error) {
		if err := decodeStrict(body, &struct{}{}); err != nil {
			return 0, nil, err
		}
		res, err := h.Sync.SyncNow(ctx, p, domain.ID(r.PathValue("link_id")))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, res, nil
	})
}

func (h *Handler) testLink(w http.ResponseWriter, r *http.Request) {
	h.write(w, r, "testCalendarLink", func(ctx context.Context, p domain.Principal, body []byte) (int, any, error) {
		if err := decodeStrict(body, &struct{}{}); err != nil {
			return 0, nil, err
		}
		res, err := h.Sync.TestLink(ctx, p, domain.ID(r.PathValue("link_id")))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, res, nil
	})
}

type linkMatterBody struct {
	MatterID string `json:"matter_id"`
	Kind     string `json:"kind"`
}

func (h *Handler) linkMatter(w http.ResponseWriter, r *http.Request) {
	h.write(w, r, "linkExternalEvent", func(ctx context.Context, p domain.Principal, body []byte) (int, any, error) {
		var b linkMatterBody
		if err := decodeStrict(body, &b); err != nil {
			return 0, nil, err
		}
		e, err := h.Sync.LinkEvent(ctx, p, domain.ID(r.PathValue("calendar_event_id")), domain.ID(b.MatterID), b.Kind)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, calendar.EventJSON(e), nil
	})
}

func (h *Handler) listDeleted(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Sync.DeletedEvents(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]any, 0, len(rows))
	for _, d := range rows {
		data = append(data, deletedJSON(p, d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

func (h *Handler) restoreDeleted(w http.ResponseWriter, r *http.Request) {
	h.write(w, r, "restoreCalendarEvent", func(ctx context.Context, p domain.Principal, body []byte) (int, any, error) {
		if err := decodeStrict(body, &struct{}{}); err != nil {
			return 0, nil, err
		}
		e, err := h.Sync.RestoreDeleted(ctx, p, domain.ID(r.PathValue("calendar_event_id")))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, calendar.EventJSON(e), nil
	})
}

// push takes a provider's change notice for one link. A Graph subscription handshake
// gets its validation text back; a notice whose token matches pulls that calendar. The
// answer says nothing about why a notice was refused.
func (h *Handler) push(w http.ResponseWriter, r *http.Request) {
	link := domain.ID(r.PathValue("link_id"))
	reader, err := h.Sync.ReadPush(r.Context(), link)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	token, validation, err := reader.ReadPush(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if validation != "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, validation)
		return
	}
	if err := h.Sync.Pushed(r.Context(), link, token); err != nil {
		if isMissing(err) {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
