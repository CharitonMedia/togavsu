package supervisor

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Copies of identical rows in a table with no primary key.
//
// A table with no primary key gives a row no id, so the diff tells its rows apart by
// counting identical ones (carryDiffWhole): two identical rows staff left and one the
// restore loaded read as one added row. A bring-back can't tell one copy from another
// either, so writing such a row is safe only while the live table holds as many copies
// as the job expects. A copy someone added or removed after the restore is newer work:
// with only a check that one copy is there, a delete would remove the copy staff kept
// after removing the other. So every check counts them. Rows answers how many live rows
// read the same as the item, evaluate and recheck compare that with the count the item
// expects (carryConflict), and the write counts them again inside its transaction
// (carryWantOf and carryCheck), every item of one value in the job against the same
// count.

// carryCounted reports whether an item's live row is checked by counting copies: an
// added or deleted item with no KeyColumns, where either the diff counted its copies
// or the live table has no primary key either. An item with no key on a table that has
// one now can have only one copy, so the check that it is there or not is enough. The
// diff never finds a changed row without a key, and Apply refuses one.
func carryCounted(it CarryItem, liveKey []string) bool {
	return len(it.KeyColumns) == 0 && it.Op != CarryChanged && (it.Copies != nil || len(liveKey) == 0)
}

// carryCopiesOf is the count Rows answers for an item with no KeyColumns: the field
// after its carryLiveColumns, or 0 when no live row reads the same (found is false). ok
// is false when the row holds no count.
func carryCopiesOf(it CarryItem, row []string, found bool) (n int, ok bool) {
	if !found {
		return 0, true
	}
	at := len(carryLiveColumns(it))
	if len(row) != at+1 {
		return 0, false
	}
	n, err := strconv.Atoi(row[at])
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

// carryWholeValue names what a whole-row item is matched on in the live table: its
// table, and each column of its row that the live table has, with its value. Items with
// the same name count the same live rows.
func carryWholeValue(it CarryItem, live CarryLiveTable) string {
	has := map[string]bool{}
	for _, c := range live.Columns {
		has[c] = true
	}
	cols, row := carryRowOf(it)
	var b strings.Builder
	b.WriteString(it.Table)
	for i, c := range cols {
		if !has[c] || i >= len(row) {
			continue
		}
		b.WriteByte(0)
		b.WriteString(c)
		b.WriteByte(1)
		b.WriteString(row[i])
	}
	return b.String()
}

// carryCountCopies sets Copies, with Live, on each counted item evaluate reads live
// (probeAt): how many copies the live table should hold now. That is the count the
// restore loaded, moved by the items of the same value brought back already: one more
// for each added copy, one less for each deleted copy. A set saved before Copies was
// kept has its count worked out from the items' keys (carryLegacyRestored). An item
// whose count can't be worked out is left with no Copies, and carryConflict holds it in
// conflict.
func carryCountCopies(evals []carryEval, schema map[string]CarryLiveTable, rows map[string][]string, probeAt []int) {
	moved := map[string]int{}
	perTable := map[string]int{}
	for i := range evals {
		e := &evals[i]
		perTable[e.item.Table]++
		live, ok := schema[e.item.Table]
		if !ok || len(e.item.KeyColumns) > 0 || e.mark == nil || e.mark.State != CarryApplied {
			continue
		}
		switch e.item.Op {
		case CarryAdded:
			moved[carryWholeValue(e.item, live)]++
		case CarryDeleted:
			moved[carryWholeValue(e.item, live)]--
		}
	}
	for _, i := range probeAt {
		e := &evals[i]
		live := schema[e.item.Table]
		if !carryCounted(e.item, live.Key) {
			continue
		}
		restored, ok := 0, false
		if e.item.Copies != nil {
			restored, ok = e.item.Copies.Restored, true
		} else {
			row, found := rows[e.item.Key]
			if n, counted := carryCopiesOf(e.item, row, found); counted {
				restored, ok = carryLegacyRestored(evals, e.item, n+perTable[e.item.Table])
			}
		}
		if !ok {
			e.item.Copies = nil
			continue
		}
		e.item.Copies = &CarryCopies{Restored: restored, Live: restored + moved[carryWholeValue(e.item, live)]}
	}
}

// carryLegacyRestored works out how many copies the restore loaded for an item of a set
// saved before Copies was kept. The diff keys the nth copy of a row apart from the first
// (carryOccurrence): the added copies of a row are numbered from the restored count up,
// and the deleted ones up to one below it. So the restored count is the lowest number
// among the set's added copies of the row, or one more than the highest among its
// deleted copies. Each copy's number is found by trying numbers below bound, the live
// count plus the number of items on the table, which holds every number while nobody
// changed the copies. ok is false when a number is not found that way.
func carryLegacyRestored(evals []carryEval, it CarryItem, bound int) (int, bool) {
	cols, row := carryRowOf(it)
	best, found := 0, false
	for i := range evals {
		o := evals[i].item
		if o.Table != it.Table || o.Op != it.Op || len(o.KeyColumns) > 0 || o.Copies != nil {
			continue
		}
		oc, orow := carryRowOf(o)
		if !slices.Equal(oc, cols) || !slices.Equal(orow, row) {
			continue
		}
		n := -1
		for j := 0; j < bound; j++ {
			if CarryKey(o.Table, carryOccurrence(orow, j)) == o.Key {
				n = j
				break
			}
		}
		switch {
		case n < 0 && it.Op == CarryDeleted:
			return 0, false
		case n < 0:
		case it.Op == CarryAdded && (!found || n < best):
			best, found = n, true
		case it.Op == CarryDeleted && (!found || n+1 > best):
			best, found = n+1, true
		}
	}
	return best, found
}

// carryCopiesConflict says why bringing a counted item back would undo work saved after
// the restore, or "" when the live table holds the copies the item expects.
func carryCopiesConflict(it CarryItem, row []string, found bool) string {
	n, ok := carryCopiesOf(it, row, found)
	switch {
	case it.Copies == nil:
		return "This table has no id, so Togavsu counts identical records, and it can't work out how many copies of this one the restore left. Someone may have added or removed a copy after the restore. Bringing it back could undo that."
	case !ok:
		return "This table has no id, so Togavsu counts identical records, and it couldn't count the copies of this one. Bringing it back could undo a change saved after the restore."
	case n != it.Copies.Live:
		return fmt.Sprintf("This table has no id, so Togavsu counts identical records: %s of this one should be there, and %s there now. Someone added or removed a copy after the restore, and bringing this one back would undo that.",
			carryCopyWords(it.Copies.Live), carryAreWords(n))
	}
	return ""
}

func carryCopyWords(n int) string {
	switch n {
	case 0:
		return "no copy"
	case 1:
		return "one copy"
	}
	return strconv.Itoa(n) + " copies"
}

func carryAreWords(n int) string {
	if n == 1 {
		return "one is"
	}
	if n == 0 {
		return "none is"
	}
	return strconv.Itoa(n) + " are"
}
