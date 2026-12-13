package supervisor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Replay records.
//
// A write a client sends with an Idempotency-Key leaves a replay record: the key, a hash
// of the request and the whole response. When the same client sends the same key again,
// the service answers with the stored response and writes nothing. Togavsu keeps them in
// several places, all found by one rule (carryReplayRow):
//   - core.trust_idempotency, the trust service's (internal/trust/idem.go), inserted in
//     the same transaction as the trust write and never changed;
//   - core.core_idempotency, the core's write routes (internal/core/idem.go), LawPay
//     charges among them (internal/core/lawpay_idem.go);
//   - core.calendar_idempotency, the calendar's (internal/calendar/api.go);
//   - the billing store's documents of kind idempotency in core.billing_records
//     (internal/billing/http.go) and the practice store's of kind idem in
//     core.practice_records (internal/practice/durable.go);
//   - any other table, a module's included, shaped like one: a key column, a request
//     hash column and a response column (carryReplayShape). A test reads every core and
//     built-in migration and fails on a table with an idempotency key column that this
//     rule doesn't recognize, so a new one can't slip through.
//
// Brought back without its replay record, a record lets a client that never saw the
// first answer send the request again and create the record a second time: a second
// calendar event, a second trust posting, a second LawPay charge (internal/billing sends
// LawPay no idempotency key). Brought back without the record, a replay record would
// answer that the write happened when the live database holds nothing it describes. So a
// replay record is a mirror of the write it answers: it is never listed or chosen alone,
// and it comes back in the same job as the records that write created or changed,
// never without them and never after them.
//
// The row names no record in a column. Its response does. For a trust write
// carryIdemSpecs says, for each operation, where in the response the ids of the rows the
// write created are, and which table holds them. For every other replay record the ids
// are read by shape (carryReplayIDs): the id of each object the response holds, and, for
// a top response object with no id (a result, not a record), every field of it
// whose name ends in _id or ID, which is how a result names the records it wrote (a
// LawPay charge answers with payment_id and ledger_id). A record the set doesn't hold
// was there before the backup (or the write created none: a failed request, a read),
// so the live database already holds what the stored response describes, and the replay
// record can come back alone with a bring-back of everything. A response Togavsu can't
// read waits: Togavsu can't tell which writes it answers. A replay record whose records
// stay out (left out, refused, waiting) stays out with them.
//
// One request can write several rows (a bulk post writes an entry per item, a bulk
// calendar save an event per item). The replay record goes with all of them, so each
// of those rows needs the others (carryIdemNeeds) and a bring-back takes them in one
// job or none.
//
// A replay record whose key a client used again after the restore (the live database
// holds a row with its key that reads otherwise) means the request ran again then. The
// saved replay record never replaces the live one: the next retry would then get the
// older answer and miss the newer record. For a trust write the saved write is refused
// too, with force or without, since posting it would leave the balance with the request
// in it twice (carryIdemCheck, carryIdemForced). For any other replay record the records
// its write made are in conflict, with a reason that says the same request ran again
// after the restore, so bringing them back would make a second copy; force brings them
// back, and the live replay record stays. A live replay record that reads as the saved
// one byte for byte is already there, and nothing is written for it.

const carryIdemTable = "core.trust_idempotency"

// carryReplayTables are the core's replay tables, by name.
var carryReplayTables = map[string]bool{
	carryIdemTable:              true,
	"core.core_idempotency":     true,
	"core.calendar_idempotency": true,
}

// carryReplayKinds are the document kinds of the practice and billing stores that hold
// replay records, by table.
var carryReplayKinds = map[string]string{
	"core.billing_records":  "idempotency",
	"core.practice_records": "idem",
}

// carryKeyedRecords are the core tables that keep an Idempotency-Key in the record the
// request made, with no stored answer beside it. Such a row is the record itself, so its
// key comes back whenever the record does, and a retry finds it. The migration test
// accepts a table with an idempotency key column only when it is a replay table or
// listed here.
var carryKeyedRecords = map[string]bool{
	"core.file_publication_grants": true,
}

// carryReplayKeyCols, carryReplayHashCols and carryReplayResponseCols are the column
// names that give a table the shape of a replay table: an idempotency key, a hash of
// the request, and the stored response.
var (
	carryReplayKeyCols      = []string{"idem_key", "idempotency_key"}
	carryReplayHashCols     = []string{"request_hash", "request_fingerprint", "fingerprint"}
	carryReplayResponseCols = []string{"response", "body", "response_body"}
)

const (
	// carryIdemRetried refuses a row of a money-moving trust write whose key a client
	// used again after the restore; carryIdemRewritten refuses a row of any other.
	carryIdemRetried    = "The client sent this same request again after the restore, with the same Idempotency-Key, and the trust service posted it again then; that posting is live. Bringing this one back would post the same request twice, so it can't come back, with force or without."
	carryIdemRewritten  = "The client sent this same request again after the restore, with the same Idempotency-Key, and the trust service wrote it again then; that write is live. Bringing this one back would record the same request twice, so it can't come back, with force or without."
	carryIdemRowRetried = "A client sent the request this replay record answers again after the restore, with the same Idempotency-Key, so the live database holds the answer to that newer request. This replay record can't replace it, with force or without, and the trust write it answers stays out with it."
	carryIdemUnknown    = "Togavsu can't tell which trust write this replay record answers, so it can't bring it back with that write. It waits for an update that knows its operation."
	carryIdemHeld       = "The replay record that stops the client's retry of this request from writing it again can't come back with it. "
	// carryReplayRerun puts a record in conflict whose request ran again after the
	// restore; carryReplayLive keeps out the saved replay record of that request.
	carryReplayRerun   = "The same request ran again after the restore, with the same Idempotency-Key, and made its record again then; that copy is live. Bringing this one back would make a second copy. With force it comes back, and the live replay record of that request stays as it is, so a retry still gets the newer answer."
	carryReplayLive    = "A client sent the request this replay record answers again after the restore, with the same Idempotency-Key, so the live database holds the answer to that newer request. A saved replay record never replaces a live one, with force or without."
	carryReplayUnknown = "Togavsu can't read the stored answer of this replay record, so it can't tell which records it goes with. It waits for an update that can."
	// carryIdemForcedMsg stops a write handed a replay record to write over a live one.
	carryIdemForcedMsg = "a replay record is never written over a live one, since the request it answers would then be recorded twice"
)

// carryReplayShape reports whether columns give a table the shape of a replay table. A
// record that keeps the key of the request that made it, beside its data, is no
// replay table: core.file_publication_grants holds idempotency_key and request_hash, but
// its authorization_body is the grant itself, not a stored answer, so the grant comes
// back as a record with its key in it.
func carryReplayShape(cols []string) bool {
	has := func(names []string) bool {
		for _, c := range cols {
			if slices.Contains(names, c) {
				return true
			}
		}
		return false
	}
	return has(carryReplayKeyCols) && has(carryReplayHashCols) && has(carryReplayResponseCols)
}

// carryReplayTable reports whether a table with these columns holds replay records in
// every row: one of the core's replay tables, or any table of that shape. The stores'
// replay kinds are rows of a table that holds other documents too, so they count by row
// (carryReplayRow).
func carryReplayTable(table string, cols []string) bool {
	return carryReplayTables[table] || carryReplayShape(cols)
}

// carryReplayRow reports whether it is a replay record.
func carryReplayRow(it CarryItem) bool {
	if kind, ok := carryReplayKinds[it.Table]; ok {
		return it.Kind == kind
	}
	cols := it.SavedColumns
	if cols == nil {
		cols = it.RestoredColumns
	}
	return carryReplayTable(it.Table, cols)
}

// carryIdemMoves reports whether an operation moves money: it posts a trust ledger entry.
func carryIdemMoves(op string) bool {
	switch {
	case op == "trust.post", op == "trust.post_bulk":
		return true
	case strings.HasPrefix(op, "trust.reverse:"), strings.HasPrefix(op, "trust.flat_fee:"):
		return true
	}
	return false
}

// carryIdemForced refuses a write that would replace a live replay record. evaluate
// keeps such a record out, so a bring-back never chooses it; this is the same rule
// checked again inside the write, before anything runs.
func carryIdemForced(items []CarryItem, forced map[string]carryLive) error {
	for _, it := range items {
		if _, ok := forced[it.Key]; ok && carryReplayRow(it) {
			return fmt.Errorf("carry-over apply: %s item %s: %s: %w", it.Table, it.Key, carryIdemForcedMsg, ErrBadRequest)
		}
	}
	return nil
}

// carryIdemRef is one place a replay record's response names the rows its write created:
// the ids at path, found in table either as the row's record id (column "") or in
// column, on rows whose where column holds is ("" checks nothing). A ref with no table
// finds the ids as the record id of a listed row of any table.
type carryIdemRef struct {
	path          []string
	table, column string
	where, is     string
}

// carryIdemSpec is what one operation's write creates. The refs were read from the trust
// service: each operation's response type and the rows its transaction inserts.
type carryIdemSpec struct {
	op string
	// prefix is true for an operation whose name goes on with the id it acts on
	// (trust.reverse:<entry>, trust.signoff/<reconciliation>).
	prefix bool
	refs   []carryIdemRef
}

var carryIdemEntry = []carryIdemRef{
	{path: []string{"entry", "id"}, table: "core.trust_ledger"},
	{path: []string{"entry", "id"}, table: "core.trust_ledger_details", column: "ledger_id"},
}

var carryIdemSpecs = []carryIdemSpec{
	// PostResult: the ledger entry and its details row.
	{op: "trust.post", refs: carryIdemEntry},
	{op: "trust.reverse:", prefix: true, refs: carryIdemEntry},
	{op: "trust.flat_fee:", prefix: true, refs: append(append([]carryIdemRef{}, carryIdemEntry...),
		carryIdemRef{path: []string{"entry", "id"}, table: "core.trust_flat_fee_applications", column: "trust_entry_id"})},
	// []PostResult: one entry per item, in one transaction.
	{op: "trust.post_bulk", refs: []carryIdemRef{
		{path: []string{"*", "entry", "id"}, table: "core.trust_ledger"},
		{path: []string{"*", "entry", "id"}, table: "core.trust_ledger_details", column: "ledger_id"},
	}},
	{op: "trust.account", refs: []carryIdemRef{{path: []string{"id"}, table: "core.trust_accounts"}}},
	// Match: the response id is the group; each member is a trust_matches row of it.
	{op: "trust.match", refs: []carryIdemRef{{path: []string{"id"}, table: "core.trust_matches", column: "group_id", where: "action", is: "match"}}},
	{op: "trust.unmatch/", prefix: true, refs: []carryIdemRef{{path: []string{"id"}, table: "core.trust_matches", column: "group_id", where: "action", is: "unmatch"}}},
	{op: "trust.replenishment", refs: []carryIdemRef{{path: []string{"*", "id"}, table: "core.trust_replenishment_requests"}}},
	{op: "trust.reconcile", refs: []carryIdemRef{{path: []string{"*", "id"}, table: "core.trust_reconciliations"}}},
	{op: "trust.signoff/", prefix: true, refs: []carryIdemRef{{path: []string{"id"}, table: "core.trust_reconciliation_signoffs"}}},
	{op: "trust.signoff_worksheet", refs: []carryIdemRef{
		{path: []string{"id"}, table: "core.trust_reconciliation_signoffs"},
		{path: []string{"reconciliation_id"}, table: "core.trust_reconciliations"},
	}},
	// ReopenResult: the next version's reconciliation, and the reopen row that names it.
	{op: "trust.reopen/", prefix: true, refs: []carryIdemRef{
		{path: []string{"reconciliation", "id"}, table: "core.trust_reconciliations"},
		{path: []string{"reconciliation", "id"}, table: "core.trust_reconciliation_signoffs", column: "next_reconciliation_id", where: "action", is: "reopen"},
	}},
	{op: "trust.bank_import/", prefix: true, refs: []carryIdemRef{
		{path: []string{"import", "id"}, table: "core.bank_statement_imports"},
		{path: []string{"import", "id"}, table: "core.bank_statement_lines", column: "import_id"},
	}},
}

// carryIdemRow reports whether it is a trust replay record, which follows carryIdemSpecs
// and is refused, never in conflict, when its key was used again after the restore.
func carryIdemRow(it CarryItem) bool {
	return it.Table == carryIdemTable
}

// carryIdemSpecOf returns the spec for an operation, and whether there is one.
func carryIdemSpecOf(op string) (carryIdemSpec, bool) {
	for _, s := range carryIdemSpecs {
		if op == s.op || (s.prefix && strings.HasPrefix(op, s.op) && len(op) > len(s.op)) {
			return s, true
		}
	}
	return carryIdemSpec{}, false
}

// carryIdemIDs reads, for each ref of the replay record, the ids its response names.
// A trust replay record has a ref for each place its operation's spec names; any other
// has one ref with no table, holding the ids carryReplayIDs reads. ok is false for a
// trust operation with no spec or a response Togavsu can't read.
func carryIdemIDs(it CarryItem) (refs []carryIdemRef, ids [][]string, ok bool) {
	if !carryIdemRow(it) {
		named, ok := carryReplayIDs(it)
		if !ok {
			return nil, nil, false
		}
		return []carryIdemRef{{}}, [][]string{named}, true
	}
	cols, row := it.SavedColumns, it.Saved
	if row == nil {
		cols, row = it.RestoredColumns, it.Restored
	}
	val := carryRowVal(cols, row)
	spec, ok := carryIdemSpecOf(val("operation"))
	if !ok {
		return nil, nil, false
	}
	var doc any
	if json.Unmarshal([]byte(val("response")), &doc) != nil {
		return nil, nil, false
	}
	ids = make([][]string, len(spec.refs))
	for i, r := range spec.refs {
		ids[i] = carryJSONStrings(doc, r.path)
	}
	return spec.refs, ids, true
}

// carryReplayIDs reads the ids of the records a replay record's stored response names
// (carryReplayWalk). A row deleted after the backup names none in the set: what it
// answered was there before the backup. ok is false for a response that isn't JSON.
func carryReplayIDs(it CarryItem) ([]string, bool) {
	if it.Saved == nil {
		return nil, true
	}
	doc, ok := carryReplayResponse(it)
	if !ok {
		return nil, false
	}
	var out []string
	seen := map[string]bool{}
	carryReplayWalk(doc, true, func(id string) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	})
	return out, true
}

// carryReplayResponse reads the stored response of a replay record as JSON: the body
// field of a billing idempotency document (the response as JSON), the Body field of a
// practice idem document (the response, base64 encoded as JSON writes bytes), or the
// response column of any other. An empty response is nil, which names nothing.
func carryReplayResponse(it CarryItem) (any, bool) {
	val := carryRowVal(it.SavedColumns, it.Saved)
	var raw []byte
	switch it.Table {
	case "core.billing_records":
		var d struct {
			Body json.RawMessage `json:"body"`
		}
		if json.Unmarshal([]byte(val("body")), &d) != nil {
			return nil, false
		}
		raw = d.Body
	case "core.practice_records":
		var d struct {
			Body []byte `json:"Body"`
		}
		if json.Unmarshal([]byte(val("body")), &d) != nil {
			return nil, false
		}
		raw = d.Body
	default:
		for _, c := range carryReplayResponseCols {
			if slices.Contains(it.SavedColumns, c) {
				raw = []byte(val(c))
				break
			}
		}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, true
	}
	doc, ok := carryReplayJSON(raw)
	return doc, ok
}

// carryReplayJSON parses a JSON document, keeping numbers as written.
func carryReplayJSON(raw []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil || dec.More() {
		return nil, false
	}
	return doc, true
}

// carryReplayWalk calls add for each record id a response names: the id (or ID) of
// every object in it, and, in a top object that has no id (a result that
// names the records its write made rather than being one), every field whose name ends
// in _id or ID. A field of a record that ends in _id points at another record (an
// event's matter_id) and is not read: that record is not what the request wrote. The
// elements of a top array are top objects (a bulk answer), and so is a string that
// holds a JSON document (a LawPay charge keeps the answer it sent as such a string).
func carryReplayWalk(doc any, top bool, add func(string)) {
	switch v := doc.(type) {
	case string:
		s := strings.TrimSpace(v)
		if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
			if inner, ok := carryReplayJSON([]byte(s)); ok {
				carryReplayWalk(inner, true, add)
			}
		}
	case []any:
		for _, el := range v {
			carryReplayWalk(el, top, add)
		}
	case map[string]any:
		own := false
		for _, k := range []string{"id", "ID"} {
			if id := carryReplayID(v[k]); id != "" {
				add(id)
				own = true
			}
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			if k != "id" && k != "ID" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if strings.HasSuffix(k, "_id") || strings.HasSuffix(k, "ID") {
				if id := carryReplayID(v[k]); top && !own && id != "" {
					add(id)
				}
				continue
			}
			carryReplayWalk(v[k], false, add)
		}
	}
}

// carryReplayID is an id value as a record id reads: a string, or a number as written.
func carryReplayID(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return ""
}

// carryJSONStrings returns the non-empty strings at path in doc; "*" steps into each
// element of an array.
func carryJSONStrings(doc any, path []string) []string {
	if len(path) == 0 {
		if s, ok := doc.(string); ok && s != "" {
			return []string{s}
		}
		return nil
	}
	if path[0] == "*" {
		arr, _ := doc.([]any)
		var out []string
		for _, el := range arr {
			out = append(out, carryJSONStrings(el, path[1:])...)
		}
		return out
	}
	obj, _ := doc.(map[string]any)
	if obj == nil {
		return nil
	}
	return carryJSONStrings(obj[path[0]], path[1:])
}

// carryIdemCovers maps each replay record of the set to the listed rows its write
// created or changed that the set holds (added or changed, never history). A replay
// record that names none of them is absent. unknown lists the replay records whose
// operation or response Togavsu can't read.
func carryIdemCovers(evals []carryEval) (covers map[*carryEval][]*carryEval, unknown []*carryEval) {
	covers = map[*carryEval][]*carryEval{}
	noGo := carryNoGoNeeds(evals)
	// index finds the listed rows of a table (any table for "") by a column's value (""
	// for the record id), built once per table and column the first time a replay
	// record asks.
	type field struct{ table, column string }
	index := map[field]map[string][]*carryEval{}
	find := func(table, column, id string) []*carryEval {
		f := field{table, column}
		byVal, ok := index[f]
		if !ok {
			byVal = map[string][]*carryEval{}
			for i := range evals {
				e := &evals[i]
				if (table != "" && e.item.Table != table) || e.item.History || e.item.Op == CarryDeleted || e.item.Saved == nil {
					continue
				}
				v := e.item.RecordID
				if column != "" {
					v = carryRowVal(e.item.SavedColumns, e.item.Saved)(column)
				}
				if v != "" {
					byVal[v] = append(byVal[v], e)
				}
			}
			index[f] = byVal
		}
		return byVal[id]
	}
	for i := range evals {
		r := &evals[i]
		// No-Go replay changes follow the specific intake purge, not every ID
		// the original response mentioned. carryNoGoNeeds links those rows.
		if !carryReplayRow(r.item) || len(noGo[r]) != 0 {
			continue
		}
		refs, ids, ok := carryIdemIDs(r.item)
		if !ok {
			unknown = append(unknown, r)
			continue
		}
		seen := map[*carryEval]bool{}
		for j, ref := range refs {
			for _, id := range ids[j] {
				for _, e := range find(ref.table, ref.column, id) {
					if !seen[e] && carryIdemWhere(e.item, ref) {
						seen[e] = true
						covers[r] = append(covers[r], e)
					}
				}
			}
		}
	}
	return covers, unknown
}

func carryIdemWhere(it CarryItem, ref carryIdemRef) bool {
	return ref.where == "" || carryRowVal(it.SavedColumns, it.Saved)(ref.where) == ref.is
}

// carryIdemRecords returns the record ids of the rows a replay record's write created,
// as carryIdemCovers found them.
func carryIdemRecords(rows []*carryEval) []string {
	var out []string
	for _, e := range rows {
		out = append(out, e.item.RecordID)
	}
	return out
}

// carryIdemNeeds adds to need, for every replay record, that each row its write created
// needs the others, so they come back in one job with the record (carryNeeds).
func carryIdemNeeds(evals []carryEval, need map[*carryEval][]*carryEval) {
	covers, _ := carryIdemCovers(evals)
	for replay, rows := range covers {
		for _, e := range rows {
			// Trust writes must not be restored without their replay record,
			// including when an administrator explicitly skips the hidden row.
			if carryIdemRow(replay.item) {
				if !carryHasEval(need[e], replay) {
					need[e] = append(need[e], replay)
				}
				if !carryHasEval(need[replay], e) {
					need[replay] = append(need[replay], e)
				}
			}
			for _, d := range rows {
				if d != e && !carryHasEval(need[e], d) {
					need[e] = append(need[e], d)
				}
			}
		}
	}
}

func carryHasEval(list []*carryEval, e *carryEval) bool {
	for _, x := range list {
		if x == e {
			return true
		}
	}
	return false
}

// carryReplaySame reports whether the live row read for a replay record (in
// carryLiveColumns order) holds the row staff saved, every column alike.
func carryReplaySame(it CarryItem, live []string) bool {
	cols := carryLiveColumns(it)
	at := carryIndex(cols)
	for i, c := range it.SavedColumns {
		j, ok := at[c]
		if !ok || i >= len(it.Saved) || j >= len(live) || live[j] != it.Saved[i] {
			return false
		}
	}
	return len(it.SavedColumns) > 0
}

// carryIdemCheck runs after evaluate has every status.
//
// A replay record is a mirror row whatever the set recorded: a set collected before
// this version listed the stores' replay documents as work. A replay record whose live
// row reads as the one staff saved is there already, and nothing is written for it. A
// replay record Togavsu can't place waits. A replay record whose key a client used
// again after the restore (its key is live and reads otherwise, so it reads as a
// conflict) never comes back. For a trust write every row its write created is refused
// with it, with a reason that says the request was made again and its write is live,
// and force never brings them back. For any other the records its write made are in
// conflict, with a reason that says the same request ran again after the restore; force
// brings them back without the replay record. Otherwise the rows a replay record's write
// created share what keeps the record back: they wait or are refused with it. A row the
// admin left out keeps that status, but its base changes too, so naming it can't bring
// it back without its replay record.
func carryIdemCheck(evals []carryEval) {
	for i := range evals {
		r := &evals[i]
		if !carryReplayRow(r.item) {
			continue
		}
		r.item.History, r.item.Mirror = true, true
		if r.status != CarryApplied && r.base == CarryConflict && r.found && r.item.Saved != nil && carryReplaySame(r.item, r.live) {
			r.base, r.reason = CarryApplied, ""
			if r.status != CarryLeftOut {
				r.status = CarryApplied
			}
		}
	}
	covers, unknown := carryIdemCovers(evals)
	placed := map[*carryEval]bool{}
	for _, r := range unknown {
		placed[r] = true
		if r.status == CarryApplied || r.base != CarryPending && r.base != CarryConflict {
			continue
		}
		r.base, r.reason = CarryWaiting, carryReplayUnknown
		if carryIdemRow(r.item) {
			r.reason = carryIdemUnknown
		}
		if r.status != CarryLeftOut {
			r.status = CarryWaiting
		}
	}
	// Every replay record whose key is live, whether or not the set holds the rows its
	// write created: written back, it would replace the newer answer either way.
	retried := map[*carryEval]bool{}
	rerun := map[*carryEval]bool{}
	for i := range evals {
		r := &evals[i]
		if !carryReplayRow(r.item) || placed[r] || r.status == CarryApplied || r.base != CarryConflict {
			continue
		}
		if carryIdemRow(r.item) {
			retried[r] = true
			r.base, r.reason = CarryRefused, carryIdemRowRetried
		} else {
			rerun[r] = true
			r.base, r.reason = CarryRefused, carryReplayLive
		}
		if r.status != CarryLeftOut {
			r.status = CarryRefused
		}
	}
	for r, rows := range covers {
		if r.status == CarryApplied {
			continue
		}
		for _, d := range rows {
			if d.status == CarryApplied {
				continue
			}
			switch {
			case retried[r]:
				// Refused whatever else keeps it back, unless it is refused already.
				if d.base == CarryRefused {
					continue
				}
				d.base, d.reason = CarryRefused, carryIdemRewritten
				if carryIdemMoves(carryRowVal(r.item.SavedColumns, r.item.Saved)("operation")) {
					d.reason = carryIdemRetried
				}
			case rerun[r]:
				// In conflict, so only force brings it back, unless something else
				// keeps it back already.
				if d.base != CarryPending && d.base != CarryConflict {
					continue
				}
				d.base, d.reason = CarryConflict, carryReplayRerun
			case d.base != CarryPending && d.base != CarryConflict:
				continue
			case r.base == CarryWaiting, r.base == CarryRefused:
				d.base, d.reason = r.base, carryIdemHeld+r.reason
			default:
				continue
			}
			if d.status != CarryLeftOut {
				d.status = d.base
			}
		}
	}
}

// carryHistoryRecords returns the record ids a history or mirror row goes with: for a
// replay record, every row its write created that the set holds (covers, from
// carryIdemCovers); for any other, carryHistoryOf. Nil for none.
func carryHistoryRecords(e *carryEval, covers map[*carryEval][]*carryEval) []string {
	if carryReplayRow(e.item) {
		return carryIdemRecords(covers[e])
	}
	if id := carryHistoryOf(e.item); id != "" {
		return []string{id}
	}
	return nil
}

// carryHistoryComes reports whether a history or mirror row that goes with the records
// of comes in a job that writes records and leaves held out: with a record the job
// writes when none of its records stays held, and with a bring-back of everything when
// none is held. A row with no record comes with a bring-back of everything.
func carryHistoryComes(of []string, records, held map[string]bool, all bool) bool {
	if len(of) == 0 {
		return records[""] || (all && !held[""])
	}
	any := false
	for _, r := range of {
		switch {
		case records[r]:
			any = true
		case held[r]:
			return false
		}
	}
	return any || all
}
