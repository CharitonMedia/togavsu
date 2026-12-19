package courtcal

import (
	"strings"
	"testing"
)

// A court date changes or it doesn't. When a newer version of the notice sets the same
// hearing on another day, the new date goes on the calendar as its own entry and the
// old entry stays, with one line saying it's superseded and linking to the matter.
func TestNewerDateSupersedesTheOldEntry(t *testing.T) {
	l := newLab(t)
	file := tid(140)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2."))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{})); err != nil {
		t.Fatal(err)
	}
	if len(l.cal.events) != 1 {
		t.Fatalf("events after the first accept: %d", len(l.cal.events))
	}
	old := l.cal.events[0]

	next := l.src(file, "The hearing is set for March 10, 2026 at 9:00 AM in Courtroom 2.")
	next.VersionID = tid(141)
	l.version[file] = next.VersionID
	proposed, err := l.svc.Ingest(l.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	var moved Proposal
	for _, row := range proposed {
		if row.Date == "2026-03-10" {
			moved = row
		}
	}
	if moved.ID.IsZero() {
		t.Fatalf("no proposal for the new date: %+v", proposed)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, moved.ID, seen(moved, Edits{})); err != nil {
		t.Fatal(err)
	}
	if len(l.cal.events) != 2 {
		t.Fatalf("the new date should be its own entry, events %d; moved %+v; events %+v", len(l.cal.events), moved, l.cal.events)
	}
	var kept bool
	for _, ev := range l.cal.events {
		if ev.ID != old.ID {
			continue
		}
		kept = true
		if ev.StartsAt != old.StartsAt {
			t.Fatal("the old entry moved")
		}
		line := supersededPrefix + "this hearing is now set for 2026-03-10 at 9:00 AM. See the matter: /practice/matters/" + string(next.MatterID)
		if strings.Count(ev.Notes, line) != 1 {
			t.Fatalf("old entry notes %q", ev.Notes)
		}
	}
	if !kept {
		t.Fatal("the old entry is gone")
	}
}

// A date that doesn't change adds no entry and no line.
func TestSameDateAddsNothing(t *testing.T) {
	l := newLab(t)
	file := tid(142)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2."))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{})); err != nil {
		t.Fatal(err)
	}
	again := l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2.")
	again.VersionID = tid(143)
	l.version[file] = again.VersionID
	if _, err := l.svc.Ingest(l.ctx, again); err != nil {
		t.Fatal(err)
	}
	for _, row := range mustQueue(t, l) {
		if row.Date == "2026-03-03" && row.Status != StatusAccepted {
			if _, err := l.svc.Accept(l.ctx, l.attorney, row.ID, seen(row, Edits{})); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(l.cal.events) != 1 || strings.Contains(l.cal.events[0].Notes, supersededPrefix) {
		t.Fatalf("an unchanged date changed the calendar: %+v", l.cal.events)
	}
}
