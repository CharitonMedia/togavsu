package trust

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPGLedgerPageMatchesLedger: the ledger screen's newest-first batches return, page by
// page, exactly the ledger in reverse posting order, every matter's entries included for
// every firm user, and an offset past the end starts over.
func TestPGLedgerPageMatchesLedger(t *testing.T) {
	e := newEnv(t)
	m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
	for i := 0; i < 7; i++ {
		in := e.in(TypeDeposit, int64(1000+i))
		if i%3 == 1 {
			in.MatterID = m2.ID
			e.post(e.other, in)
			continue
		}
		e.post(e.attorney, in)
	}
	for name, who := range map[string]domain.Principal{"staff": e.staff, "other": e.other} {
		all, err := e.svc.visibleEntries(e.ctx, who, EntryFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 7 {
			t.Fatalf("%s reads %d of 7 entries", name, len(all))
		}
		want := newestFirst(all)
		var got []Entry
		for from := 0; ; from += 2 {
			page, more, err := e.svc.ledgerPage(e.ctx, who, EntryFilter{}, from, 2)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, page...)
			if !more {
				break
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d entries over the pages, ledger has %d", name, len(got), len(want))
		}
		for i := range want {
			if got[i].ID != want[i].ID {
				t.Fatalf("%s: entry %d is %s, want %s", name, i, got[i].ID, want[i].ID)
			}
		}
		past, _, err := e.svc.ledgerPage(e.ctx, who, EntryFilter{}, len(want)+5, 2)
		if err != nil || len(past) != min(2, len(want)) || past[0].ID != want[0].ID {
			t.Fatalf("%s: an offset past the end gave %d entries, %v", name, len(past), err)
		}
	}
}
