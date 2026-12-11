package supervisor

import (
	"context"
	"sort"
)

// The subject of a history row: the record an audit log or timeline row describes.
//
// An audit log row names its subject by entity and entity_id, and a timeline row by
// record_type and record_id; the practice and billing stores keep copies of both with
// the same fields in their documents. An audit row names no matter (a timeline row may),
// so a history row belongs to the matters its subject is on. The subject is often a
// record that didn't change: quarantining a file version that is the same in both
// backups writes an audit row keyed by the version's id and a quarantine mark with a
// separate id, and only those two rows are in the diff. So the subject is looked up by id
// in every table of the saved and the restored data (carryRelate, through
// subjectMatters) and of the live database (carrySubjectsNow, through carryMattersNow),
// and its parents are followed as an item's are. Its matters reach the core as the row's
// matters (CarryHistoryView.Matters), so the core's walls apply to them, and the final
// recheck reads the live ones again before the write. A row whose subject is found
// nowhere and that no other row of the set places on a matter is refused
// (carryUnplaced): Togavsu can't tell which wall keeps whom out of it, and refusing it
// is safer than letting every admin write it.

// carrySubjectFirmWide are the subject kinds that never sit on a matter: sign-in,
// account and firm settings records. A row about one of them whose subject can't be found
// is not refused. Every other kind, an unknown or empty one included, can sit on a
// matter.
var carrySubjectFirmWide = map[string]bool{
	"user":                    true,
	"totp":                    true,
	"session":                 true,
	"api_token":               true,
	"login":                   true,
	"password":                true,
	"recovery_code":           true,
	"setting":                 true,
	"install":                 true,
	"demo":                    true,
	"ai_provider":             true,
	"backup_destination":      true,
	"trusted_signing_keys":    true,
	"module_secret":           true,
	"module_device":           true,
	"calendar_account":        true,
	"practice_area":           true,
	"county":                  true,
	"referral_source":         true,
	"party_role":              true,
	"doc_category":            true,
	"custom_field_definition": true,
}

// carrySubjectUnplaced is the reason a history row whose subject can't be found is
// refused.
const carrySubjectUnplaced = "Togavsu can't find the record this history entry is about, in the saved work or in the database now, so it can't tell which matter the entry is on. It stays out so that no matter wall is passed."

// carrySubject returns the kind and the id of the record a history row describes: an
// audit log row's entity and entity_id, a timeline row's record_type and record_id, or
// the same fields of the practice and billing stores' copies. ok is false for any other
// row, mirror rows included, and for a row that names no id. The id is in the form
// carryHistoryOf gives it.
func carrySubject(it CarryItem) (kind, id string, ok bool) {
	if !it.History || it.Mirror {
		return "", "", false
	}
	cols, row := it.SavedColumns, it.Saved
	if row == nil {
		cols, row = it.RestoredColumns, it.Restored
	}
	val := carryRowVal(cols, row)
	switch {
	case it.Table == "core.audit_log":
		kind = val("entity")
	case it.Table == "core.events":
		kind = val("record_type")
	case it.Table == "core.practice_records" && it.Kind == "audit":
		kind = carryBodyPath(val, "Entry", "Entity")
	case it.Kind == "event" && carryStoreHistory[it.Table][it.Kind] != nil:
		kind = carryBodyPath(val, "RecordType")
	default:
		return "", "", false
	}
	id = carryHistoryOf(it)
	return kind, id, id != ""
}

// carrySubjectLooked reports whether a subject of this kind is looked up: every kind but
// a matter, whose id is the matter itself (carryHistoryMatters), and the firm-wide
// kinds.
func carrySubjectLooked(kind string) bool {
	return kind != "matter" && !carrySubjectFirmWide[kind]
}

// carrySubjectTable reports whether a subject is looked for in the table: one with an id
// column that isn't a history table itself.
func carrySubjectTable(name string, cols []string) bool {
	if name == "core.audit_log" || name == "core.events" {
		return false
	}
	_, ok := carryIndex(cols)["id"]
	return ok
}

// carrySubjectTables lists, sorted, the tables of data a subject is looked for in.
func carrySubjectTables(data CarryData) []string {
	var out []string
	for name, t := range data {
		if t != nil && carrySubjectTable(name, t.Columns) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// subjectMatters returns the matters of a history row's subject, read from the saved and
// the restored data: every row on either side whose id is the subject's id, the matter
// that row names, and every matter its parents reach (matters). found reports whether
// any such row is there. A row that isn't a history row, or whose subject isn't looked
// up, finds nothing.
func (r *carryMatterGraph) subjectMatters(it CarryItem) (ms []string, found bool) {
	kind, id, ok := carrySubject(it)
	if !ok || !carrySubjectLooked(kind) {
		return nil, false
	}
	if r.subjects == nil {
		r.subjects = &[2][]string{carrySubjectTables(r.sides[0]), carrySubjectTables(r.sides[1])}
	}
	for side := range r.sides {
		for _, name := range r.subjects[side] {
			row, cols := r.rowOn(side, name, "id", id)
			if row == nil {
				continue
			}
			found = true
			val := carryRowVal(cols, row)
			ms = append(ms, carryRowMatter(name, val, val("id")))
			ms = append(ms, r.matters(side, name, cols, row)...)
		}
	}
	return ms, found
}

// carrySubjectsNow looks up, in one Lookup, the live row of every history row's subject
// among items, by id in every live table with an id column. It returns each row found
// as a start to follow to its parents (carryLiveMatters) with the index of its item in
// items, and by item key the history rows whose subject it found. carryMattersNow adds
// the matters those rows lead to, so a subject staff moved to another matter after the
// restore walls the history row by the matter it is on now, in the list and at the
// recheck before the write.
func carrySubjectsNow(ctx context.Context, db CarryDB, schema map[string]CarryLiveTable, items []CarryItem) ([]carryLiveStart, []int, map[string]bool, error) {
	found := map[string]bool{}
	var at []int
	var ids, vals []string
	seen := map[string]bool{}
	for i, it := range items {
		kind, id, ok := carrySubject(it)
		if !ok || !carrySubjectLooked(kind) {
			continue
		}
		at = append(at, i)
		ids = append(ids, id)
		if !seen[id] {
			seen[id] = true
			vals = append(vals, id)
		}
	}
	if len(at) == 0 {
		return nil, nil, found, nil
	}
	var tables []string
	for name, t := range schema {
		if carrySubjectTable(name, t.Columns) {
			tables = append(tables, name)
		}
	}
	if len(tables) == 0 {
		return nil, nil, found, nil
	}
	sort.Strings(tables)
	want := make([]CarryLookup, len(tables))
	for j, name := range tables {
		want[j] = CarryLookup{Table: name, Column: "id", Values: vals}
	}
	res, err := db.Lookup(ctx, want)
	if err != nil {
		return nil, nil, nil, err
	}
	var starts []carryLiveStart
	var startAt []int
	for k, i := range at {
		for j, name := range tables {
			if j >= len(res.Found) {
				break
			}
			row, ok := res.Found[j].Rows[ids[k]]
			if !ok {
				continue
			}
			found[items[i].Key] = true
			starts = append(starts, carryLiveStart{name, res.Found[j].Columns, row})
			startAt = append(startAt, i)
		}
	}
	return starts, startAt, found, nil
}

// carryUnplaced refuses every history row that could still come back and whose subject
// is found nowhere: not in the saved or the restored data (SubjectFound), not in the
// live database (live, from carryMattersNow), not as a listed record, and that no row of
// the set places on a matter (carryHistoryMatters finds none for it). A row about a
// matter, about a firm-wide record, or with no subject is never refused here.
func carryUnplaced(evals []carryEval, live map[string]bool) {
	hm := carryHistoryMatters(evals)
	listed := map[string]bool{}
	for i := range evals {
		if !evals[i].item.History {
			listed[evals[i].item.RecordID] = true
		}
	}
	for i := range evals {
		e := &evals[i]
		if e.base != CarryPending && e.base != CarryConflict {
			continue
		}
		if e.mark != nil && e.mark.State == CarryApplied {
			continue
		}
		kind, id, ok := carrySubject(e.item)
		if !ok || !carrySubjectLooked(kind) {
			continue
		}
		if e.item.SubjectFound || live[e.item.Key] || listed[id] || len(hm[e.item.Key]) > 0 {
			continue
		}
		e.base, e.reason = CarryRefused, carrySubjectUnplaced
	}
}
