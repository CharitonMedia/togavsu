package supervisor

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Replay records of trust writes.
//
// The trust service keeps one core.trust_idempotency row for each trust write a client
// sent with an Idempotency-Key (internal/trust/idem.go): the actor, the operation, the
// key, a hash of the request body and the whole response. The row is inserted in the
// same transaction as the write, and nothing ever changes or deletes it. When the same
// client sends the same key again, the service answers with the stored response and
// writes nothing.
//
// Brought back without its replay record, a withdrawal sent again by a client that never
// saw the first answer would post a second time. Brought back without the withdrawal, a
// replay record would answer that the withdrawal was posted when the ledger holds no such
// entry. So a replay record is a mirror of the write it answers: it is never listed or
// chosen alone, and it comes back in the same job as the rows that write created, never
// without them and never after them.
//
// The row names no record in a column. Its response does: carryIdemSpecs says, for each
// operation, where in the response the ids of the rows the write created are, and which
// table holds them. A record the set doesn't hold was there before the backup (or the
// write created none, such as a replenishment run that raised no request), so the live
// database already holds what the stored response describes, and the replay record can
// come back alone with a bring-back of everything. An operation this version doesn't
// know, or a response it can't read, waits: Togavsu can't tell which writes it answers.
//
// One request can write several rows (a bulk post writes an entry per item, a match a
// row per member). The replay record goes with all of them, so each of those rows needs
// the others (carryIdemNeeds) and a bring-back takes them in one job or none.
//
// A replay record whose key a client used again after the restore is refused, and so is
// every row the write it answers created: the live database holds the answer to that
// newer request, and the rows the newer request wrote. Bringing the saved write back
// would record the request twice (a withdrawal retried after the restore would leave the
// balance with the withdrawal in it twice), and its replay record would replace the newer
// answer, so the next retry of the newer request would write it a third time. Force
// can't change that, in the list or inside the write (carryIdemCheck, carryIdemForced).
// This holds for a replay record whose rows were there before the backup too, since it
// would still replace the newer answer.

const carryIdemTable = "core.trust_idempotency"

const (
	// carryIdemRetried refuses a row of a money-moving trust write whose key a client
	// used again after the restore; carryIdemRewritten refuses a row of any other.
	carryIdemRetried    = "The client sent this same request again after the restore, with the same Idempotency-Key, and the trust service posted it again then; that posting is live. Bringing this one back would post the same request twice, so it can't come back, with force or without."
	carryIdemRewritten  = "The client sent this same request again after the restore, with the same Idempotency-Key, and the trust service wrote it again then; that write is live. Bringing this one back would record the same request twice, so it can't come back, with force or without."
	carryIdemRowRetried = "A client sent the request this replay record answers again after the restore, with the same Idempotency-Key, so the live database holds the answer to that newer request. This replay record can't replace it, with force or without, and the trust write it answers stays out with it."
	carryIdemUnknown    = "Togavsu can't tell which trust write this replay record answers, so it can't bring it back with that write. It waits for an update that knows its operation."
	carryIdemHeld       = "The replay record that stops the client's retry of this request from writing it again can't come back with it. "
	// carryIdemForcedMsg stops a write handed a replay record to write over a live one.
	carryIdemForcedMsg = "a trust replay record is never written over a live one, since the trust write it answers would then be recorded twice"
)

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
// refuses such a record, so a bring-back never chooses it; this is the same rule checked
// again inside the write, before anything runs.
func carryIdemForced(items []CarryItem, forced map[string]carryLive) error {
	for _, it := range items {
		if _, ok := forced[it.Key]; ok && carryIdemRow(it) {
			return fmt.Errorf("carry-over apply: %s item %s: %s: %w", it.Table, it.Key, carryIdemForcedMsg, ErrBadRequest)
		}
	}
	return nil
}

// carryIdemRef is one place a replay record's response names the rows its write created:
// the ids at path, found in table either as the row's record id (column "") or in
// column, on rows whose where column holds is ("" checks nothing).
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

// carryIdemRow reports whether it is a replay record.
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

// carryIdemIDs reads, for each ref of the row's operation, the ids its response names.
// ok is false for an operation with no spec or a response that isn't JSON.
func carryIdemIDs(it CarryItem) (refs []carryIdemRef, ids [][]string, ok bool) {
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
// created that the set holds (added or changed, never history). A replay record that
// names none of them is absent. unknown lists the replay records whose operation or
// response Togavsu can't read.
func carryIdemCovers(evals []carryEval) (covers map[*carryEval][]*carryEval, unknown []*carryEval) {
	covers = map[*carryEval][]*carryEval{}
	// index finds the listed rows of a table by a column's value ("" for the record id),
	// built once per table and column the first time a replay record asks.
	type field struct{ table, column string }
	index := map[field]map[string][]*carryEval{}
	find := func(table, column, id string) []*carryEval {
		f := field{table, column}
		byVal, ok := index[f]
		if !ok {
			byVal = map[string][]*carryEval{}
			for i := range evals {
				e := &evals[i]
				if e.item.Table != table || e.item.History || e.item.Op == CarryDeleted || e.item.Saved == nil {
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
		if !carryIdemRow(r.item) {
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
	for _, rows := range covers {
		for _, e := range rows {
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

// carryIdemCheck runs after evaluate has every status. A replay record Togavsu can't
// place waits. A replay record whose key a client used again after the restore (its key
// is live, so it reads as a conflict) is refused, and so is every row its write created,
// with a reason that says the request was made again and its write is live. Force never
// brings a refused item back. Otherwise the rows a replay record's write created share
// what keeps the record back: they wait or are refused with it. A row the admin left out
// keeps that status, but its base changes too, so naming it can't bring it back without
// its replay record.
func carryIdemCheck(evals []carryEval) {
	covers, unknown := carryIdemCovers(evals)
	placed := map[*carryEval]bool{}
	for _, r := range unknown {
		placed[r] = true
		if r.status == CarryApplied || r.base != CarryPending && r.base != CarryConflict {
			continue
		}
		r.base, r.reason = CarryWaiting, carryIdemUnknown
		if r.status != CarryLeftOut {
			r.status = CarryWaiting
		}
	}
	// Every replay record whose key is live, whether or not the set holds the rows its
	// write created: written back, it would replace the newer answer either way.
	retried := map[*carryEval]bool{}
	for i := range evals {
		r := &evals[i]
		if !carryIdemRow(r.item) || placed[r] || r.status == CarryApplied || r.base != CarryConflict {
			continue
		}
		retried[r] = true
		r.base, r.reason = CarryRefused, carryIdemRowRetried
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
	if carryIdemRow(e.item) {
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
