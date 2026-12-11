package supervisor

import (
	"context"
	"slices"
)

// Companion rows of a file version or rendition.
//
// The files service never changes a version or rendition row; what can change about the
// stored object sits beside it (0600_files_store): the file_object_locations row that
// says where its bytes live now, and the scanner's file_quarantine_marks rows on a
// version. Both point back to the object, so carryNeeds, which follows the rows an item
// points at, would never bring them with the object. Written back alone, a version moved
// after the backup would read its bytes from the copy the move deleted, and a version a
// scanner quarantined would download without the warning.
//
// So a version or rendition needs the added or changed companion rows the set holds for
// it, and a bring-back that names the version takes them along in the same transaction.
// When a companion can't come (it waits, it was refused, it was left out, it is walled or
// it conflicts without force), the version waits with it, with a reason that says why.
//
// Something must also say where the bytes are: a version or rendition with no location
// row in the set and none on the live database is refused, since the core would read it
// from a home nothing vouches for. Whether the bytes are there, at that location, is
// checked through the running core (carryover_bytes.go).
//
// A file comes back only with its version and its location together. A location row
// that no carried version or rendition in the set brings (a storage move repointed a
// file that was there at the backup) is refused, named or not, and all skips it: written
// alone, it would point a version the restore put back at bytes a later move may have
// deleted, with nothing checked. A storage move's item rows are refused for the same
// reason, since the core picks a move up again when it starts and would repoint the file
// by itself. The admin runs that move again from the storage page instead. And a
// location row a version or rendition brings needs that object in the same job
// (carryLocationNeeds), and can't come back when its object can't
// (carryCompanionsFollow), so a location row is only ever written beside a version or
// rendition whose bytes were checked.

const (
	carryLocationTable   = "core.file_object_locations"
	carryQuarantineTable = "core.file_quarantine_marks"
	carryMoveItemsTable  = "core.storage_move_items"

	carryBytesNowhere = "Togavsu has no record of where this file's contents are stored, in the saved work or on this server, so written back it couldn't be opened. Upload the file again."
	// carryLocationAlone refuses a location row no carried version or rendition brings.
	carryLocationAlone = "A storage move changed where this file is kept after the restore. Togavsu brings a file's location back only with the file version it belongs to, so run that move again: go to Administrative > Files and storage > Storage backends and use Move files."
	// carryMoveAlone refuses a storage move's item row.
	carryMoveAlone = "A storage move changed where this file is kept after the restore. Togavsu doesn't bring a storage move back, since the move would start again and change where the file is kept with nothing checked, so run that move again: go to Administrative > Files and storage > Storage backends and use Move files."
)

// carryAloneReason is the reason it is refused when it changes where a stored object is
// kept without the version or rendition it belongs to, or "": a location row no carried
// object brings (brought is false), or a storage move item row that a bring-back would
// write. History rows are neither.
func carryAloneReason(it CarryItem, brought bool) string {
	switch {
	case it.History:
		return ""
	case it.Table == carryLocationTable && !brought:
		return carryLocationAlone
	case it.Table == carryMoveItemsTable && it.Op != CarryDeleted:
		return carryMoveAlone
	}
	return ""
}

// carryLocationNeeds adds to need, for each location row a version or rendition of the
// set brings, that object: the location comes back only in the same job as it.
func carryLocationNeeds(evals []carryEval, need map[*carryEval][]*carryEval) {
	for o, ds := range carryCompanions(evals) {
		for _, d := range ds {
			if d.item.Table == carryLocationTable && !slices.Contains(need[d], o) {
				need[d] = append(need[d], o)
			}
		}
	}
}

// carryCompanionsFollow runs after every check of evaluate that can refuse a version or
// rendition, the byte check last. A location row whose object waits or was refused waits
// or is refused with it, so the list never offers it alone.
func carryCompanionsFollow(evals []carryEval) {
	for o, ds := range carryCompanions(evals) {
		if o.status == CarryApplied || (o.base != CarryWaiting && o.base != CarryRefused) {
			continue
		}
		for _, d := range ds {
			if d.item.Table != carryLocationTable || d.status == CarryApplied || (d.base != CarryPending && d.base != CarryConflict) {
				continue
			}
			d.base = o.base
			if d.status != CarryLeftOut {
				d.status = o.base
			}
			d.reason = "This comes back only with the file " + carryObjectKind(o.item.Table) + " it belongs to, and that can't come back now. " + o.reason
		}
	}
}

// carryObjectKind is the object_kind a location row gives a table's rows, or "" for a
// table whose rows are not stored objects.
func carryObjectKind(table string) string {
	switch table {
	case "core.file_versions":
		return "version"
	case "core.file_renditions":
		return "rendition"
	}
	return ""
}

// carryCompanionLabel names a companion row in a reason.
func carryCompanionLabel(c *carryEval) string {
	if c.item.Table == carryQuarantineTable {
		return "The scanner's quarantine mark on this version"
	}
	return "The record of where this file's contents are stored"
}

// carryCompanions maps each version or rendition item that writes a row to the items of
// the set that point back to it: its location rows and, for a version, its quarantine
// marks. Deleted rows and history rows are neither.
func carryCompanions(evals []carryEval) map[*carryEval][]*carryEval {
	type ref struct{ table, kind, id string }
	objects := map[ref]*carryEval{}
	for i := range evals {
		e := &evals[i]
		if kind := carryObjectKind(e.item.Table); kind != "" && !e.item.History && e.item.Op != CarryDeleted && e.item.RecordID != "" {
			objects[ref{e.item.Table, kind, e.item.RecordID}] = e
		}
	}
	out := map[*carryEval][]*carryEval{}
	if len(objects) == 0 {
		return out
	}
	for i := range evals {
		c := &evals[i]
		if c.item.History || c.item.Op == CarryDeleted || c.item.Saved == nil {
			continue
		}
		val := carryRowVal(c.item.SavedColumns, c.item.Saved)
		var to *carryEval
		switch c.item.Table {
		case carryLocationTable:
			switch val("object_kind") {
			case "version":
				to = objects[ref{"core.file_versions", "version", val("object_id")}]
			case "rendition":
				to = objects[ref{"core.file_renditions", "rendition", val("object_id")}]
			}
		case carryQuarantineTable:
			to = objects[ref{"core.file_versions", "version", val("file_version_id")}]
		}
		if to != nil && to != c {
			out[to] = append(out[to], c)
		}
	}
	return out
}

// carryCompanionsCheck runs after evaluate has every status. It refuses a version or
// rendition that no location row places, in the set or on the live database, and holds
// one whose companion can't come: one that waits or was refused makes it wait or refuses
// it too, and one left out or in conflict gives it a reason (carryNeeds keeps it back).
func (c *Carryover) carryCompanionsCheck(ctx context.Context, schema map[string]CarryLiveTable, evals []carryEval) error {
	comps := carryCompanions(evals)
	// A location row no carried version or rendition brings, and a storage move's item
	// row, are refused: a file's location comes back only with its version.
	brought := map[*carryEval]bool{}
	for _, ds := range comps {
		for _, d := range ds {
			brought[d] = true
		}
	}
	for i := range evals {
		e := &evals[i]
		if e.status == CarryApplied {
			continue
		}
		if reason := carryAloneReason(e.item, brought[e]); reason != "" {
			e.base, e.reason = CarryRefused, reason
			if e.status != CarryLeftOut {
				e.status = CarryRefused
			}
		}
	}
	open := func(e *carryEval) bool {
		return carryObjectKind(e.item.Table) != "" && !e.item.History && e.item.Op != CarryDeleted &&
			e.status != CarryApplied && e.status != CarryLeftOut && (e.base == CarryPending || e.base == CarryConflict)
	}
	// Objects with no location row in the set: is there one on the live database?
	if _, ok := schema[carryLocationTable]; ok {
		var unplaced []*carryEval
		var ids []string
		for i := range evals {
			e := &evals[i]
			if !open(e) || slices.ContainsFunc(comps[e], func(x *carryEval) bool { return x.item.Table == carryLocationTable }) {
				continue
			}
			if id, ok := carryRawColumn(e.item.SavedColumns, e.item.Saved, "id"); ok {
				unplaced = append(unplaced, e)
				ids = append(ids, id)
			}
		}
		if len(unplaced) > 0 {
			res, err := c.DB.Lookup(ctx, []CarryLookup{{Table: carryLocationTable, Column: "object_id", Values: ids}})
			if err != nil {
				return err
			}
			var found CarryLookupRows
			if len(res.Found) > 0 {
				found = res.Found[0]
			}
			kindAt, hasKind := carryIndex(found.Columns)["object_kind"]
			for j, e := range unplaced {
				row, ok := found.Rows[ids[j]]
				if ok && (!hasKind || (kindAt < len(row) && carryUnescape(row[kindAt]) == carryObjectKind(e.item.Table))) {
					continue
				}
				e.base, e.status, e.reason = CarryRefused, CarryRefused, carryBytesNowhere
			}
		}
	}
	for i := range evals {
		e := &evals[i]
		if !open(e) {
			continue
		}
		for _, d := range comps[e] {
			if d.status == CarryApplied {
				continue
			}
			label := carryCompanionLabel(d)
			switch {
			case d.status == CarryLeftOut:
				e.reason = label + " was left out, and this comes back only with it."
			case d.base == CarryWaiting || d.base == CarryRefused:
				e.base, e.status = d.base, d.base
				e.reason = label + " can't come back with it. " + d.reason
			case d.base == CarryConflict && e.reason == "":
				e.reason = label + " conflicts with work saved after the restore, so this comes back with it only with force."
			default:
				continue
			}
			if e.status != CarryPending && e.status != CarryConflict {
				break
			}
		}
	}
	return nil
}

// carryRawColumn returns the raw COPY value of col in row, and whether it holds one.
func carryRawColumn(cols, row []string, col string) (string, bool) {
	i, ok := carryIndex(cols)[col]
	if !ok || i >= len(row) || row[i] == CarryNull || row[i] == "" {
		return "", false
	}
	return row[i], true
}

// carryWithCompanions adds to a named bring-back the companions of the chosen versions and
// renditions that are ready (ready says so for the request's force), not left out, not
// skipped and on no matter the object isn't on, so the core's wall check on the object
// covers them. A companion that can't come this way stays out, and carryNeedsMissing
// names it, so the request is refused rather than writing the object without it.
func carryWithCompanions(chosen []*carryEval, evals []carryEval, seen, skipped map[string]bool, ready func(*carryEval) bool) []*carryEval {
	comps := carryCompanions(evals)
	for _, e := range slices.Clone(chosen) {
		on := carryItemMatters(e.item, e.mattersNow)
		for _, d := range comps[e] {
			k := d.item.Key
			if seen[k] || d.status == CarryApplied || d.status == CarryLeftOut || skipped[k] || !ready(d) {
				continue
			}
			if !carryMattersWithin(carryItemMatters(d.item, d.mattersNow), on) {
				continue
			}
			chosen = append(chosen, d)
			seen[k] = true
		}
	}
	return chosen
}

// carryMattersWithin reports whether every matter of ms is one of on.
func carryMattersWithin(ms, on []string) bool {
	for _, m := range ms {
		if !slices.Contains(on, m) {
			return false
		}
	}
	return true
}
