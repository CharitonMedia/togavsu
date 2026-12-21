package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// customRecordScopes is the write scope a token needs for each item of
// custom-field-values:bulk (record_type_scopes); a token needs only the scopes of the
// record types its batch names.
var customRecordScopes = map[string]string{
	practice.RecordMatter: "matters:write", practice.RecordContact: "contacts:write",
	practice.RecordTimeEntry: "time:write", practice.RecordExpense: "expenses:write",
}

type customBulkItem struct {
	RecordType string           `json:"record_type"`
	RecordID   domain.ID        `json:"record_id"`
	Values     []map[string]any `json:"values"`
}

// bulkCustomFields is POST /api/v1/custom-field-values:bulk. Every item is authorized,
// validated and routed to its domain before anything is written: matter and contact items
// stay on the core; time_entry and expense items follow the time domain, so while a module
// replaces time they go to the module's putTimeEntryCustomFields and
// putExpenseCustomFields and the core writes none of them. One inaccessible record is
// not_found and one invalid item rejects the batch; either way nothing is written. The
// core's items then commit in one practice unit.
// With time replaced, every forwarded record is first resolved on the module (a read, no
// write), so an unavailable replacement or a missing record rejects the batch before
// anything is written, core items included.
// ponytail: ceiling: the module contract has no batch or prepare call for custom fields, so
// forwarded items are written one PUT at a time and the core's items commit after them. A
// module that refuses a later item's values after accepting earlier ones, or a core commit
// failure (only a database fault; every core item was already validated), leaves the values
// already written on the module in place. Upgrade path: a two-phase prepare (or a batch
// custom-fields call) on the module contract. Trigger: a replacement module with its own
// custom fields.
func (a *App) bulkCustomFields(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		Items []customBulkItem `json:"items"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeErr(w, domain.Invalid("items", "request body must be {\"items\": [...]}"))
		return
	}
	if len(body.Items) == 0 {
		writeErr(w, domain.Invalid("items", "items needs at least one record"))
		return
	}
	if raw, err := a.Settings.Get(r.Context(), "api.bulk_batch_max"); err == nil {
		if max, err := strconv.Atoi(raw); err == nil && len(body.Items) > max {
			writeErr(w, domain.Invalid("items", "batch is larger than api.bulk_batch_max ("+raw+")"))
			return
		}
	}
	replaced := ""
	if a.ext != nil {
		if replaced, err = a.ext.Modules.Replacement(r.Context(), modules.DomainTime); err != nil {
			writeErr(w, err)
			return
		}
	}
	out, err := a.Practice.Idempotent(r.Context(), p, r.Header.Get("Idempotency-Key"), "bulk_custom_field_values", body, func() (any, error) {
		return a.writeCustomBatch(r, p, body.Items, replaced)
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(out)
}

func rejected(i int, err error) error {
	var api *domain.APIError
	if !errors.As(err, &api) || api.Code == domain.CodeNotFound || api.Code == domain.CodeForbidden || api.Code == domain.CodeUnauthenticated {
		return err
	}
	return &domain.APIError{Code: domain.CodeBatchRejected, Field: fmt.Sprintf("items[%d]", i), Message: "batch rejected: " + api.Message}
}

func (a *App) writeCustomBatch(r *http.Request, p domain.Principal, items []customBulkItem, replaced string) (any, error) {
	ctx := r.Context()
	var core []practice.CustomWrite
	var forward []int
	for i, it := range items {
		scope, ok := customRecordScopes[it.RecordType]
		if !ok {
			return nil, rejected(i, domain.Invalid("record_type", "matter, contact, time_entry, or expense"))
		}
		if _, err := domain.ParseID(string(it.RecordID)); err != nil {
			return nil, rejected(i, domain.Invalid("record_id", "record_id is a UUID"))
		}
		if it.Values == nil {
			return nil, rejected(i, domain.Invalid("values", "values is required"))
		}
		if err := a.scopes(r, scope); err != nil {
			return nil, shared(err)
		}
		values, err := practice.CustomInputs(it.Values)
		if err != nil {
			return nil, rejected(i, err)
		}
		var t practice.CustomTarget
		switch it.RecordType {
		case practice.RecordTimeEntry, practice.RecordExpense:
			if replaced != "" {
				forward = append(forward, i)
				continue
			}
			t, err = a.Billing.CustomTarget(ctx, p, it.RecordType, it.RecordID)
			if err == nil {
				t.Action = ""
			}
		default:
			t, err = a.Practice.CustomTargetFor(ctx, p, it.RecordType, it.RecordID)
		}
		if err != nil {
			return nil, rejected(i, err)
		}
		if err := a.Practice.CheckCustom(ctx, p, t, values); err != nil {
			return nil, rejected(i, err)
		}
		core = append(core, practice.CustomWrite{Target: t, Values: values})
	}
	forwardRequest := r
	if len(forward) != 0 {
		forwardCtx, cancel := customBatchForwardingContext(ctx)
		defer cancel()
		forwardRequest = r.WithContext(forwardCtx)
	}
	// Resolve every forwarded record on the module before the first module write, so an
	// unavailable replacement or a missing record rejects the batch with nothing written.
	for _, i := range forward {
		if err := a.resolveForwarded(forwardRequest, replaced, items[i]); err != nil {
			return nil, rejected(i, err)
		}
	}
	var before func(context.Context) error
	if len(forward) != 0 {
		before = func(context.Context) error {
			for _, i := range forward {
				if err := a.forwardCustom(forwardRequest, replaced, items[i]); err != nil {
					return rejected(i, err)
				}
			}
			return nil
		}
	}
	if err := a.Practice.SetRecordsCustomWithForwarding(ctx, p, core, before); err != nil {
		return nil, err
	}
	return map[string]any{"updated": len(items)}, nil
}

// Bound the time local validation inputs can be reserved for a stalled
// replacement. The bot tool-call limit applies separately to MCP calls.
func customBatchForwardingContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, time.Minute)
}

// forwardPath is the time domain's path for a forwarded item's record.
func forwardPath(it customBulkItem) string {
	path := "/api/v1/time-entries/"
	if it.RecordType == practice.RecordExpense {
		path = "/api/v1/expenses/"
	}
	return path + url.PathEscape(string(it.RecordID))
}

// callCustomReplacement goes through the core's gates with the caller's
// credentials and requires the replacement selected for this batch.
func (a *App) callCustomReplacement(r *http.Request, module, method, path string, body []byte) (*httptest.ResponseRecorder, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	ctx := modules.WithExpectedReplacement(r.Context(), module)
	// ReverseProxy aborts incomplete copies only with a server context.
	if ctx.Value(http.ServerContextKey) == nil {
		ctx = context.WithValue(ctx, http.ServerContextKey, &http.Server{})
	}
	req, err := http.NewRequestWithContext(ctx, method, path, rd)
	if err != nil {
		return nil, err
	}
	for _, h := range []string{"Authorization", "Cookie", "X-CSRF-Token"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := &moduleRecorder{ResponseRecorder: httptest.NewRecorder()}
	a.serveModule(rec, req)
	if rec.aborted || rec.over {
		return nil, domain.Invalid("record_id", "Module "+module+" did not return a complete response.")
	}
	return rec.ResponseRecorder, nil
}

// resolveForwarded reads a forwarded item's record from the module that replaces time
// (getTimeEntry or getExpense) and writes nothing. A missing record is not_found; a
// module that cannot answer rejects the batch.
func (a *App) resolveForwarded(r *http.Request, module string, it customBulkItem) error {
	rec, err := a.callCustomReplacement(r, module, http.MethodGet, forwardPath(it), nil)
	if err != nil {
		return err
	}
	if rec.Code == http.StatusNotFound {
		return domain.NotFound(it.RecordType)
	}
	if rec.Code >= http.StatusMultipleChoices {
		return domain.Invalid("record_id", "module "+module+", which replaces time, could not resolve the record: "+strings.TrimSpace(rec.Body.String()))
	}
	return nil
}

// forwardCustom sends one time_entry or expense item to the module that replaces time.
func (a *App) forwardCustom(r *http.Request, module string, it customBulkItem) error {
	raw, err := json.Marshal(map[string]any{"values": it.Values})
	if err != nil {
		return err
	}
	rec, err := a.callCustomReplacement(r, module, http.MethodPut, forwardPath(it)+"/custom-fields", raw)
	if err != nil {
		return err
	}
	if rec.Code == http.StatusNotFound {
		return domain.NotFound(it.RecordType)
	}
	if rec.Code >= http.StatusMultipleChoices {
		return domain.Invalid("record_id", "module "+module+", which replaces time, refused the values: "+strings.TrimSpace(rec.Body.String()))
	}
	return nil
}
