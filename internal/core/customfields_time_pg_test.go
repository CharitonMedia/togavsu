package core

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

const extTimeManifest = `id: time-plus
name: Time Plus
version: "1.0.0"
author: Synthetic author
container:
  image: ghcr.io/example/time-plus
  digest: sha256:3333333333333333333333333333333333333333333333333333333333333333
  port: 8080
permissions:
  - scope: matters:read
replaces: time
`

// extTimeModule implements the core time contract's paths. It knows the time entries in
// known, refuses custom-field values for refuse, answers 503 to everything but its
// contract while down is set, and records every custom-fields write it accepts or refuses.
type extTimeModule struct {
	known    map[string]bool
	refuse   string
	cut      string
	redirect string
	onGet    func(*http.Request)
	onPut    func(string)
	down     atomic.Bool
	mu       sync.Mutex
	puts     []string
}

func (m *extTimeModule) writes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.puts...)
}

func (m *extTimeModule) handler(t *testing.T) http.Handler {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(api.OpenAPI, &spec); err != nil {
		t.Fatal(err)
	}
	paths := map[string]map[string]json.RawMessage{}
	for p, ops := range spec.Paths {
		if modules.DomainOf(p) == modules.DomainTime {
			paths[p] = ops
		}
	}
	doc, _ := json.Marshal(map[string]any{"openapi": "3.1.0", "paths": paths})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/openapi.json" {
			_, _ = w.Write(doc)
			return
		}
		if m.down.Load() {
			http.Error(w, `{"code":"unavailable","message":"down"}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/time-entries/")
		if !ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "served_by": "time-plus"})
			return
		}
		id, custom := strings.CutSuffix(rest, "/custom-fields")
		if !m.known[id] {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"time entry"}`))
			return
		}
		if r.Method == http.MethodGet && m.onGet != nil {
			m.onGet(r)
		}
		fields := []map[string]any{}
		if custom && r.Method == http.MethodPut {
			m.mu.Lock()
			m.puts = append(m.puts, id)
			m.mu.Unlock()
			if m.onPut != nil {
				m.onPut(id)
			}
			if id == m.redirect {
				http.Redirect(w, r, "/stored", http.StatusSeeOther)
				return
			}
			if id == m.cut {
				const part = `{"id":`
				w.Header().Set("Content-Length", strconv.Itoa(len(part)+len("missing response")))
				_, _ = w.Write([]byte(part))
				return
			}
			if id == m.refuse {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"validation","message":"refused"}`))
				return
			}
			var input struct {
				Values []map[string]any `json:"values"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fields = input.Values
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "served_by": "time-plus", "custom_fields": fields})
	})
}

// TestReleaseBulkCustomFieldsReplacedTime is AC-002 for bulkCustomFieldValue while a
// module replaces time: every forwarded record is resolved on the module before the first
// write, so a missing record is not_found and an unavailable replacement is
// batch_rejected, and neither writes a module value or the batch's core matter item.
func TestCustomModuleMustConfirmTheRequestedRecord(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   bool
	}{
		{http.StatusOK, `{"id":"expected","custom_fields":[]}`, true},
		{http.StatusOK, `{"id":"another","custom_fields":[]}`, false},
		{http.StatusOK, `{"id":"expected"}`, false},
		{http.StatusOK, `{"id":"expected"`, false},
		{http.StatusAccepted, `{"id":"expected","custom_fields":[]}`, false},
		{http.StatusNoContent, "", false},
	} {
		rec := httptest.NewRecorder()
		rec.WriteHeader(tc.status)
		_, _ = rec.Body.WriteString(tc.body)
		if got := confirmedCustomRecord(rec, "expected", nil); got != tc.want {
			t.Fatalf("confirmation for %d %q = %t, want %t", tc.status, tc.body, got, tc.want)
		}
	}
}

func TestUnresolvedModuleReceiptOutlivesReplayRetention(t *testing.T) {
	const oldTimestamp = int64(0)
	if !idemReceiptRetained(customModuleBatchOp, http.StatusConflict, oldTimestamp, 0) {
		t.Fatal("an unresolved module batch became eligible for a second write")
	}
	if idemReceiptRetained(customModuleBatchOp, http.StatusCreated, oldTimestamp, 0) ||
		idemReceiptRetained("other_operation", http.StatusConflict, oldTimestamp, 0) {
		t.Fatal("ordinary receipts did not expire")
	}
}

func TestCustomModuleMustConfirmSubmittedValues(t *testing.T) {
	const definition = "01951592-91de-70aa-8296-4c3f7e067cd8"
	submitted := []map[string]any{{"definition_id": "01951592-91DE-70AA-8296-4C3F7E067CD8", "key": "phase", "value": "intake"}}
	for _, tc := range []struct {
		fields string
		want   bool
	}{
		{`[]`, false},
		{`[null]`, false},
		{`[{"definition_id":"` + definition + `","key":"phase","value":"other"}]`, false},
		{`[{"definition_id":"` + definition + `","key":"other","value":"intake"}]`, false},
		{`[{"definition_id":"` + definition + `","key":"phase","value":"intake"}]`, true},
		{`[{"definition_id":"` + definition + `","key":"phase","value":" intake "}]`, true},
	} {
		rec := httptest.NewRecorder()
		_, _ = rec.WriteString(`{"id":"expected","custom_fields":` + tc.fields + `}`)
		if got := confirmedCustomRecord(rec, "expected", submitted); got != tc.want {
			t.Fatalf("confirmation for %s = %t, want %t", tc.fields, got, tc.want)
		}
	}
}

func TestCustomModuleConfirmationDistinguishesLargeIntegers(t *testing.T) {
	const definition = "01951592-91de-70aa-8296-4c3f7e067cd8"
	submitted := []map[string]any{{"definition_id": definition, "key": "amount", "value": json.Number("9007199254740992")}}
	rec := httptest.NewRecorder()
	_, _ = rec.WriteString(`{"id":"expected","custom_fields":[{"definition_id":"` + definition + `","key":"amount","value":9007199254740993}]}`)
	if confirmedCustomRecord(rec, "expected", submitted) {
		t.Fatal("a different integer was accepted as confirmation of the submitted value")
	}
	rec = httptest.NewRecorder()
	_, _ = rec.WriteString(`{"id":"expected","custom_fields":[{"definition_id":"` + definition + `","key":"amount","value":9007199254740992.0}]}`)
	if !confirmedCustomRecord(rec, "expected", submitted) {
		t.Fatal("an equivalent numeric spelling was rejected")
	}
}

func TestCustomModuleConfirmationPreservesValueTypes(t *testing.T) {
	const definition = "01951592-91de-70aa-8296-4c3f7e067cd8"
	for _, tc := range []struct {
		submitted any
		returned  string
	}{
		{"1e3", "1000"},
		{"1000", "1000"},
		{"true", "true"},
		{true, `"true"`},
		{nil, `""`},
	} {
		submitted := []map[string]any{{"definition_id": definition, "key": "value", "value": tc.submitted}}
		rec := httptest.NewRecorder()
		_, _ = rec.WriteString(`{"id":"expected","custom_fields":[{"definition_id":"` + definition + `","key":"value","value":` + tc.returned + `}]}`)
		if confirmedCustomRecord(rec, "expected", submitted) {
			t.Fatalf("a %T value was accepted as confirmed by %s", tc.submitted, tc.returned)
		}
	}
}

func TestCustomModulePreflightRejectsContradictoryFieldIdentities(t *testing.T) {
	const record = "01951592-91de-70aa-8296-4c3f7e067cda"
	const definition = "01951592-91de-70aa-8296-4c3f7e067cd8"
	const other = "01951592-91de-70aa-8296-4c3f7e067cd9"
	rec := httptest.NewRecorder()
	_, _ = rec.WriteString(`{"id":"` + strings.ToUpper(record) + `","custom_fields":[{"definition_id":"` + definition + `","key":"phase","value":"old"}]}`)
	for _, tc := range []struct {
		id, key string
		want    bool
	}{
		{definition, "phase", true},
		{other, "new_field", true},
		{definition, "wrong_key", false},
		{other, "phase", false},
	} {
		submitted := []map[string]any{{"definition_id": tc.id, "key": tc.key, "value": "new"}}
		if got := matchCustomRecord(rec, record, submitted, false); got != tc.want {
			t.Fatalf("preflight for %s and %s = %t, want %t", tc.id, tc.key, got, tc.want)
		}
	}
}

func TestReleaseBulkCustomFieldsReplacedTime(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	open, _ := x.matter("Estate of Rowe", "", nil)
	def := func(record, key string) string {
		return str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/custom-field-definitions",
			map[string]any{"record_type": record, "key": key, "label": key, "field_type": "text"}).json, "id")
	}
	room := def("matter", "court_room")
	phase := def("time_entry", "phase")
	newID := func() string {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		return string(id)
	}
	one, two, refused, missing, cut, redirect := newID(), newID(), newID(), newID(), newID(), newID()
	roomValue := func() any {
		t.Helper()
		g := x.staff.must(http.StatusOK, "GET", "/api/v1/matters/"+open, nil)
		list, _ := g.json["custom_fields"].([]any)
		for _, v := range list {
			if m := v.(map[string]any); m["definition_id"] == room {
				return m["value"]
			}
		}
		return nil
	}
	type duringModuleWrite struct {
		value  any
		audits int
	}
	seen := make(chan duringModuleWrite, 1)
	var switchOnRead atomic.Bool
	admin := x.adminP()
	mod := &extTimeModule{
		known:    map[string]bool{one: true, two: true, refused: true, cut: true, redirect: true},
		refuse:   refused,
		cut:      cut,
		redirect: redirect,
		onPut: func(id string) {
			if id == refused {
				seen <- duringModuleWrite{value: roomValue(), audits: len(x.app.Store.Audits())}
			}
		},
		onGet: func(r *http.Request) {
			if switchOnRead.Swap(false) {
				if _, err := x.app.Modules.SwitchDomain(r.Context(), admin, modules.DomainTime, ""); err != nil {
					t.Errorf("switch time back to core: %v", err)
				}
			}
		},
	}
	x.rt.Handle("time-plus", mod.handler(t))
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extTimeManifest))); problem != "" {
		t.Fatalf("install time-plus: %s", problem)
	}
	x.approveOnTab("time-plus")
	if _, problem := x.tabForm(x.admin, "domain", url.Values{"domain": {"time"}, "module_id": {"time-plus"}}, nil); problem != "" {
		t.Fatalf("switch time: %s", problem)
	}

	item := func(typ, id, def, v string) map[string]any {
		return map[string]any{"record_type": typ, "record_id": id, "values": []map[string]any{{"definition_id": def, "key": "k", "value": v}}}
	}
	bulk := func(items ...map[string]any) resp {
		return x.staff.do("POST", "/api/v1/custom-field-values:bulk", map[string]any{"items": items})
	}

	accountant, _ := enrollUser(t, x.app, x.srv.URL, x.admin, "Casey Accountant", "module-accountant@example.test", domain.RoleAccountant)
	denied := accountant.do("POST", "/api/v1/custom-field-values:bulk",
		map[string]any{"items": []map[string]any{item("time_entry", one, phase, "x")}},
		"Idempotency-Key", "unauthorized-module-batch")
	if denied.code != http.StatusForbidden || len(mod.writes()) != 0 {
		t.Fatalf("accountant could forward a module write: %d %s", denied.code, denied.body)
	}
	duplicate := item("time_entry", two, phase, "y")
	duplicate["values"] = []map[string]any{
		{"definition_id": phase, "key": "phase", "value": "y"},
		{"definition_id": phase, "key": "phase", "value": "z"},
	}
	if r := bulk(item("time_entry", one, phase, "x"), duplicate); r.code != http.StatusUnprocessableEntity || len(mod.writes()) != 0 {
		t.Fatalf("duplicate definitions reached the replacement: %d %s", r.code, r.body)
	}

	if r := bulk(item("time_entry", one, phase, "x"), item("time_entry", one, phase, "y")); r.code != http.StatusUnprocessableEntity || len(mod.writes()) != 0 {
		t.Fatalf("duplicate definitions across items reached the replacement: %d %s", r.code, r.body)
	}

	// A record the module does not have is not_found before any module write.
	if r := bulk(item("matter", open, room, "1A"), item("time_entry", one, phase, "x"), item("time_entry", missing, phase, "y")); r.code != http.StatusNotFound {
		t.Fatalf("batch with a missing time entry: %d %s", r.code, r.body)
	}
	if got := mod.writes(); len(got) != 0 || roomValue() == "1A" {
		t.Fatalf("a not_found batch wrote: module %v, matter %v", got, roomValue())
	}

	// An unavailable replacement rejects the batch, core matter item included.
	mod.down.Store(true)
	r := bulk(item("matter", open, room, "1A"), item("time_entry", one, phase, "x"))
	mod.down.Store(false)
	if r.code != http.StatusUnprocessableEntity || !strings.Contains(r.body, "batch_rejected") {
		t.Fatalf("batch with the replacement down: %d %s", r.code, r.body)
	}
	if got := mod.writes(); len(got) != 0 || roomValue() == "1A" {
		t.Fatalf("a batch rejected for an unavailable replacement wrote: module %v, matter %v", got, roomValue())
	}

	// A good batch writes the module's items there and the core's matter item here.
	if r := bulk(item("matter", open, room, "2B"), item("time_entry", one, phase, "x"), item("time_entry", two, phase, "y")); r.code != http.StatusCreated {
		t.Fatalf("good batch: %d %s", r.code, r.body)
	}
	if got := mod.writes(); len(got) != 2 || roomValue() != "2B" {
		t.Fatalf("good batch: module %v, matter %v", got, roomValue())
	}

	otherField := item("time_entry", one, "01951592-91de-70aa-8296-4c3f7e067cd9", "text")
	otherField["values"].([]map[string]any)[0]["key"] = "other"
	if r := bulk(item("time_entry", one, phase, "x"), otherField); r.code != http.StatusCreated || len(mod.writes()) != 3 {
		t.Fatalf("distinct fields on one record did not use one write: %d %s, writes %v", r.code, r.body, mod.writes())
	}

	// A module that refuses an item's values rejects the batch and the core's item stays
	// unwritten (the documented ceiling: the module keeps a value it already accepted).
	beforeRefusal := len(x.app.Store.Audits())
	if r := bulk(item("matter", open, room, "3C"), item("time_entry", refused, phase, "z")); r.code != http.StatusUnprocessableEntity || !strings.Contains(r.body, "batch_rejected") {
		t.Fatalf("batch the module refused: %d %s", r.code, r.body)
	}
	if observation := <-seen; observation.value != "2B" || observation.audits != beforeRefusal {
		t.Fatalf("module observed unpublished values or audit rows: %+v", observation)
	}
	if roomValue() != "2B" {
		t.Fatalf("a refused batch wrote the core item: %v", roomValue())
	}

	beforeCut := len(mod.writes())
	cutBatch := map[string]any{"items": []map[string]any{item("matter", open, room, "4D"), item("time_entry", cut, phase, "z")}}
	for range 2 {
		r := x.staff.do("POST", "/api/v1/custom-field-values:bulk", cutBatch, "Idempotency-Key", "module-reply-cut")
		if r.code != http.StatusConflict || !strings.Contains(r.body, "may have saved") {
			t.Fatalf("truncated module response: %d %s", r.code, r.body)
		}
	}
	if count := len(mod.writes()); count != beforeCut+1 {
		t.Fatalf("module write ran %d times across the original and retry", count-beforeCut)
	}
	if roomValue() != "2B" {
		t.Fatalf("a truncated module response left the core item visible: %v", roomValue())
	}

	beforeRedirect := len(mod.writes())
	redirectBatch := map[string]any{"items": []map[string]any{item("matter", open, room, "4D"), item("time_entry", redirect, phase, "z")}}
	for range 2 {
		r := x.staff.do("POST", "/api/v1/custom-field-values:bulk", redirectBatch, "Idempotency-Key", "module-reply-redirect")
		if r.code != http.StatusConflict || !strings.Contains(r.body, "may have saved") {
			t.Fatalf("module redirect: %d %s", r.code, r.body)
		}
	}
	if count := len(mod.writes()); count != beforeRedirect+1 || roomValue() != "2B" {
		t.Fatalf("module redirect retried a write or changed the core item: %v, %v", mod.writes(), roomValue())
	}

	beforeInterleaved := len(mod.writes())
	if r := bulk(item("matter", open, room, "4E"), item("time_entry", one, phase, "x"),
		item("time_entry", two, phase, "y"), otherField); r.code != http.StatusConflict || !strings.Contains(r.body, "may have saved") {
		t.Fatalf("last module response omitted an earlier field on the same record: %d %s", r.code, r.body)
	}
	if len(mod.writes()) != beforeInterleaved+3 || roomValue() != "2B" {
		t.Fatalf("unconfirmed interleaved batch reported the wrong outcome: %v, %v", mod.writes(), roomValue())
	}

	before := len(mod.writes())
	switchOnRead.Store(true)
	if r := bulk(item("matter", open, room, "5E"), item("time_entry", one, phase, "z")); r.code != http.StatusUnprocessableEntity ||
		!strings.Contains(r.body, "refused the values") {
		t.Fatalf("replacement changed during the batch: %d %s", r.code, r.body)
	}
	if len(mod.writes()) != before || roomValue() != "2B" {
		t.Fatalf("routing change wrote module or core values: %v, %v", mod.writes(), roomValue())
	}
	r = x.staff.do("POST", "/api/v1/custom-field-values:bulk", cutBatch, "Idempotency-Key", "module-reply-cut")
	if r.code != http.StatusConflict || !strings.Contains(r.body, "may have saved") || roomValue() != "2B" {
		t.Fatalf("uncertain batch retried after switching back to core: %d %s", r.code, r.body)
	}
}
