package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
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
	if !staffRole(p) {
		writeErr(w, domain.Forbidden("Only an admin, attorney or staff member can edit custom field values."))
		return
	}
	var body struct {
		Items []customBulkItem `json:"items"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20))
	dec.DisallowUnknownFields()
	dec.UseNumber()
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
	// Replays use the same per-item authorization as a fresh batch.
	needsTime := false
	for i, item := range body.Items {
		needsTime = needsTime || item.RecordType == practice.RecordTimeEntry || item.RecordType == practice.RecordExpense
		scope, ok := customRecordScopes[item.RecordType]
		if !ok {
			writeErr(w, rejected(i, domain.Invalid("record_type", "matter, contact, time_entry, or expense")))
			return
		}
		if err := a.scopes(r, scope); err != nil {
			writeErr(w, shared(err))
			return
		}
	}
	const op = "bulk_custom_field_values"
	key := r.Header.Get("Idempotency-Key")
	out, err := a.Practice.Idempotent(r.Context(), p, key, op, body, func(finish func(context.Context, any) error) (any, error) {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		receipt, found, err := a.idemStored(r.Context(), customModuleBatchActor(p), customModuleBatchOp, key, raw)
		if err != nil {
			return nil, err
		}
		if found {
			return customModuleBatchReplay(receipt)
		}
		replaced := ""
		if needsTime && a.ext != nil {
			replaced, err = a.ext.Modules.ReplacementForWrite(r.Context(), modules.DomainTime)
			if err != nil {
				return nil, err
			}
			if replaced != "" {
				if p.ModuleID != "" && p.ModuleID != replaced {
					return nil, domain.Forbidden("The delegated viewer context belongs to another module.")
				}
				return a.reserveCustomModuleBatch(r.Context(), p, key, raw, func(reserve func() error) (any, error) {
					return a.writeCustomBatch(r, p, body.Items, replaced, nil, reserve)
				})
			}
		}
		return a.writeCustomBatch(r, p, body.Items, replaced, finish, nil)
	})
	if errors.Is(err, errCustomModuleOutcome) {
		err = domain.Conflict(errCustomModuleOutcome.Error())
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(out)
}

const customModuleBatchOp = "bulk_custom_field_values_module"

// Practice batches are keyed by user, including when an API token is rotated.
func customModuleBatchActor(p domain.Principal) domain.Principal {
	if p.UserID.IsZero() {
		p.UserID = domain.SystemUserID
	}
	return domain.Principal{UserID: p.UserID}
}

var errCustomModuleOutcome = errors.New("A module may have saved values. Check the affected records before submitting another batch.")

var errCustomModuleReplay = errors.New("module batch receipt already exists")

func (a *App) reserveCustomModuleBatch(ctx context.Context, p domain.Principal, key string, body []byte, write func(func() error) (any, error)) (any, error) {
	if key == "" {
		return write(nil)
	}
	var receipt idemResult
	var reserved bool
	out, err := write(func() error {
		// Reserve only once preflight and local admission have succeeded.
		result, replay, err := a.idempotentTx(ctx, customModuleBatchActor(p), customModuleBatchOp, key, body, func(context.Context) (idemResult, error) {
			return idemResult{Status: http.StatusConflict, Body: nil}, nil
		})
		if err != nil {
			return err
		}
		if replay {
			receipt = result
			return errCustomModuleReplay
		}
		reserved = true
		return nil
	})
	if errors.Is(err, errCustomModuleReplay) {
		return customModuleBatchReplay(receipt)
	}
	if !reserved {
		return out, err
	}
	after := context.WithoutCancel(ctx)
	if err != nil {
		if !errors.Is(err, errCustomModuleOutcome) {
			if _, releaseErr := a.Pool.ExecContext(after, `DELETE FROM core_idempotency
				WHERE actor=$1 AND operation=$2 AND idem_key=$3 AND request_hash=$4 AND status=$5`,
				idempotencyActor(customModuleBatchActor(p)), customModuleBatchOp, key, idemHash(body), http.StatusConflict); releaseErr != nil {
				log.Printf("custom fields: could not release module batch receipt: %v", releaseErr)
			}
		}
		return nil, err
	}
	response, err := json.Marshal(out)
	if err != nil {
		return nil, errCustomModuleOutcome
	}
	if _, err := a.Pool.ExecContext(after, `UPDATE core_idempotency SET status=$1,response=$2,created_at=$3
		WHERE actor=$4 AND operation=$5 AND idem_key=$6 AND request_hash=$7 AND status=$8`,
		http.StatusCreated, string(response), domain.UnixMicroUTC(time.Now()), idempotencyActor(customModuleBatchActor(p)),
		customModuleBatchOp, key, idemHash(body), http.StatusConflict); err != nil {
		log.Printf("custom fields: could not store module batch result: %v", err)
	}
	return out, nil
}

func customModuleBatchReplay(receipt idemResult) (any, error) {
	if receipt.Status == http.StatusCreated {
		return receipt.Body, nil
	}
	return nil, errCustomModuleOutcome
}

func rejected(i int, err error) error {
	var api *domain.APIError
	if !errors.As(err, &api) || api.Code == domain.CodeNotFound || api.Code == domain.CodeForbidden || api.Code == domain.CodeUnauthenticated {
		return err
	}
	return &domain.APIError{Code: domain.CodeBatchRejected, Field: fmt.Sprintf("items[%d]", i), Message: "batch rejected: " + api.Message}
}

func (a *App) writeCustomBatch(r *http.Request, p domain.Principal, items []customBulkItem, replaced string, finish func(context.Context, any) error, reserve func() error) (any, error) {
	ctx := r.Context()
	var core []practice.CustomWrite
	var forward []int
	items = slices.Clone(items)
	type recordKey struct {
		kind string
		id   domain.ID
	}
	remoteFields := make(map[recordKey]*forwardedCustomFields)
	for i, it := range items {
		id, err := domain.ParseID(string(it.RecordID))
		if err != nil {
			return nil, rejected(i, domain.Invalid("record_id", "record_id is a UUID"))
		}
		if it.Values == nil {
			return nil, rejected(i, domain.Invalid("values", "values is required"))
		}
		values, err := practice.CustomInputs(it.Values)
		if err != nil {
			return nil, rejected(i, err)
		}
		var t practice.CustomTarget
		switch it.RecordType {
		case practice.RecordTimeEntry, practice.RecordExpense:
			if replaced != "" {
				items[i].RecordID = id
				key := recordKey{kind: it.RecordType, id: id}
				seen := remoteFields[key]
				if seen == nil {
					seen = &forwardedCustomFields{definitions: make(map[domain.ID]bool), keys: make(map[string]bool)}
					remoteFields[key] = seen
				}
				if err := seen.add(values); err != nil {
					return nil, rejected(i, err)
				}
				// Combine adjacent values only. A later item must not take
				// effect before a different record has accepted its write.
				if len(forward) != 0 && items[i-1].RecordType == it.RecordType && items[i-1].RecordID == id {
					previous := forward[len(forward)-1]
					items[previous].Values = slices.Concat(items[previous].Values, it.Values)
				} else {
					forward = append(forward, i)
				}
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
	// The replacement protocol can update one record atomically. It cannot
	// commit multiple record writes or join the core database transaction.
	var none int
	if len(forward) != 0 && (len(forward) != none+1 || len(core) != 0) {
		return nil, rejected(forward[0], domain.Invalid("items", "A replacement-module batch must update only one module record and contain no core records."))
	}
	// Resolve every forwarded record on the module before the first module write, so an
	// unavailable replacement or a missing record rejects the batch with nothing written.
	for _, i := range forward {
		if err := a.resolveForwarded(r, replaced, items[i]); err != nil {
			return nil, rejected(i, err)
		}
	}
	var before func(context.Context) error
	var moduleWrote bool
	if len(forward) != 0 {
		before = func(context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if reserve != nil {
				if err := reserve(); err != nil {
					return err
				}
			}
			sent := make(map[recordKey][]map[string]any)
			for _, i := range forward {
				item := items[i]
				key := recordKey{kind: item.RecordType, id: item.RecordID}
				expected := append(sent[key], item.Values...)
				itemKey := ""
				if key := r.Header.Get("Idempotency-Key"); key != "" {
					itemKey = idemHash([]byte("bulk_custom_field_values/" + idempotencyActor(customModuleBatchActor(p)) + "/" + strconv.Itoa(i) + "/" + key))
				}
				if err := a.forwardCustom(r, replaced, item, expected, itemKey, len(core) != 0); err != nil {
					return rejected(i, err)
				}
				sent[key] = expected
				moduleWrote = true
			}
			return nil
		}
	}
	response := map[string]any{"updated": len(items)}
	if before == nil && finish != nil {
		save := func(items []practice.CustomWrite) error {
			return a.Practice.SetRecordsCustomAndComplete(ctx, p, items, response, finish)
		}
		for _, item := range core {
			switch item.Target.RecordType {
			case practice.RecordTimeEntry, practice.RecordExpense:
				write := func() error {
					return a.Settings.WithTimeRouting(func() error {
						if a.ext != nil {
							module, err := a.ext.Modules.ReplacementForWrite(ctx, modules.DomainTime)
							if err != nil {
								return err
							}
							if module != "" {
								return domain.Conflict("The time replacement changed. Retry the request.")
							}
						}
						return a.Billing.WithCurrentCustomTargets(ctx, p, core, save)
					})
				}
				if a.ext == nil {
					return response, write()
				}
				return response, a.ext.Modules.WithReplacementLifecycle(write)
			}
		}
		return response, save(core)
	}
	if err := a.Practice.SetRecordsCustomWithForwarding(ctx, p, core, before); err != nil {
		if moduleWrote {
			return nil, errCustomModuleOutcome
		}
		return nil, err
	}
	return response, nil
}

type forwardedCustomFields struct {
	definitions map[domain.ID]bool
	keys        map[string]bool
}

// Check all forwarded values before the first PUT, including identities that
// are needed to match the module's confirmation to the submitted fields.
func (seen *forwardedCustomFields) add(values []practice.CustomInput) error {
	for _, field := range values {
		definition, err := domain.ParseID(string(field.DefinitionID))
		if err != nil || strings.TrimSpace(field.Key) == "" {
			return domain.Invalid("values", "Each module custom field needs a definition ID and key.")
		}
		if seen.definitions[definition] || seen.keys[field.Key] {
			return domain.Invalid("values", "A module custom field can be set once per record.")
		}
		seen.definitions[definition], seen.keys[field.Key] = true, true
	}
	return nil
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
func (a *App) callCustomReplacement(r *http.Request, module, method, path, key string, body []byte) (*httptest.ResponseRecorder, error) {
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
	for _, h := range []string{"Authorization", "Cookie", "X-CSRF-Token", modules.ContextHeader} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
		// Modules may not implement key replay. The proxy must not
		// automatically resend a PUT after a connection error.
		req.GetBody = nil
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
	rec, err := a.callCustomReplacement(r, module, http.MethodGet, forwardPath(it), "", nil)
	if err != nil {
		return err
	}
	if rec.Code == http.StatusNotFound {
		return domain.NotFound(it.RecordType)
	}
	if !matchCustomRecord(rec, it.RecordID, it.Values, false) {
		return domain.Invalid("record_id", "module "+module+", which replaces time, could not resolve the requested record")
	}
	return nil
}

func confirmedCustomRecord(rec *httptest.ResponseRecorder, id domain.ID, submitted []map[string]any) bool {
	return matchCustomRecord(rec, id, submitted, true)
}

func matchCustomRecord(rec *httptest.ResponseRecorder, id domain.ID, submitted []map[string]any, confirmValues bool) bool {
	if rec.Code != http.StatusOK {
		return false
	}
	var record struct {
		ID           domain.ID        `json:"id"`
		CustomFields []map[string]any `json:"custom_fields"`
	}
	decoder := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	decoder.UseNumber()
	if decoder.Decode(&record) != nil || decoder.Decode(new(any)) != io.EOF || record.CustomFields == nil {
		return false
	}
	if record.ID != id {
		returned, err := domain.ParseID(string(record.ID))
		if err != nil || returned != id {
			return false
		}
	}
	fieldsByID := make(map[domain.ID]map[string]any, len(record.CustomFields))
	fieldsByKey := make(map[string]map[string]any, len(record.CustomFields))
	for _, field := range record.CustomFields {
		definition, _ := field["definition_id"].(string)
		key, _ := field["key"].(string)
		id, err := domain.ParseID(definition)
		if err != nil || key == "" || fieldsByID[id] != nil || fieldsByKey[key] != nil {
			return false
		}
		fieldsByID[id], fieldsByKey[key] = field, field
	}
	for _, field := range submitted {
		definition, _ := field["definition_id"].(string)
		key, _ := field["key"].(string)
		confirmed := fieldsByKey[key]
		if definition != "" {
			id, err := domain.ParseID(definition)
			if err != nil {
				return false
			}
			confirmed = fieldsByID[id]
			if existing := fieldsByKey[key]; existing != nil {
				existingDefinition, _ := existing["definition_id"].(string)
				existingID, _ := domain.ParseID(existingDefinition)
				if existingID != id {
					return false
				}
			}
		}
		if !confirmValues && confirmed == nil {
			continue
		}
		if returnedKey, _ := confirmed["key"].(string); returnedKey != key {
			return false
		}
		if !confirmValues {
			continue
		}
		expected, err := practice.CustomInputs([]map[string]any{field})
		if err != nil {
			return false
		}
		actual, err := practice.CustomInputs([]map[string]any{confirmed})
		if err != nil {
			return false
		}
		sent, returned := customValueType(field), customValueType(confirmed)
		if sent != returned {
			return false
		}
		want, got := strings.TrimSpace(expected[0].Value), strings.TrimSpace(actual[0].Value)
		if want != got && (sent != reflect.TypeOf(json.Number("")) || !equalCustomNumbers(want, got)) {
			return false
		}
	}
	return true
}

// CustomInputs has already checked that exactly one supported value key is present.
func customValueType(field map[string]any) reflect.Type {
	for _, key := range []string{"value", "text", "long_text", "number", "money_cents", "date", "boolean", "pick", "contact_id"} {
		if value, present := field[key]; present {
			return reflect.TypeOf(value)
		}
	}
	return nil
}

func equalCustomNumbers(want, got string) bool {
	wanted, ok := practice.ExactCustomNumber(want)
	if !ok {
		return false
	}
	actual, ok := practice.ExactCustomNumber(got)
	var equal int
	return ok && wanted.Cmp(actual) == equal
}

// forwardCustom sends one time_entry or expense item to the module that replaces time.
func (a *App) forwardCustom(r *http.Request, module string, it customBulkItem, expected []map[string]any, key string, reserved bool) error {
	if reserved {
		ctx, cancel := context.WithTimeout(r.Context(), a.settingSeconds(r.Context(), "modules.custom_field_write_seconds"))
		defer cancel()
		r = r.WithContext(ctx)
	}
	raw, err := json.Marshal(map[string]any{"values": it.Values})
	if err != nil {
		return err
	}
	if err := r.Context().Err(); err != nil {
		return err
	}
	rec, err := a.callCustomReplacement(r, module, http.MethodPut, forwardPath(it)+"/custom-fields", key, raw)
	if err != nil || rec.Code < http.StatusOK || rec.Code >= http.StatusInternalServerError ||
		(rec.Code >= http.StatusMultipleChoices && rec.Code < http.StatusBadRequest) {
		return errCustomModuleOutcome
	}
	if rec.Code == http.StatusNotFound {
		return domain.NotFound(it.RecordType)
	}
	if rec.Code >= http.StatusMultipleChoices {
		return domain.Invalid("record_id", "module "+module+", which replaces time, refused the values")
	}
	if !confirmedCustomRecord(rec, it.RecordID, expected) {
		return errCustomModuleOutcome
	}
	return nil
}
