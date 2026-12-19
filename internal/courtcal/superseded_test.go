package courtcal

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// version2 returns a later version of file with text, and makes it the file's current one.
func (l *lab) version2(file, version domain.ID, text string) Source {
	src := l.src(file, text)
	src.VersionID = version
	l.version[file] = version
	return src
}

func (l *lab) ingest(src Source) []Proposal {
	l.t.Helper()
	rows, err := l.svc.Ingest(l.ctx, src)
	if err != nil {
		l.t.Fatal(err)
	}
	return rows
}

// borrowedSetting files a notice with no clock and an attachment that lends the
// clock and the courtroom, and returns the one proposal in the queue.
func borrowedSetting(t *testing.T, l *lab, notice, attach domain.ID, noticeText string) Proposal {
	t.Helper()
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	l.ingest(l.src(notice, noticeText))
	l.ingest(l.src(attach, "Status conference is set for March 3, 2026 at 9:00 AM in Courtroom 2."))
	rows := mustQueue(t, l)
	if len(rows) != 1 || rows[0].Time != "9:00 AM" || rows[0].TimeFrom != attach {
		t.Fatalf("borrowed time: %+v", rows)
	}
	return rows[0]
}

func supersededLines(notes string) int {
	return strings.Count(notes, "Superseded:")
}

func TestNewAttachmentVersionUpdatesTheBorrowedCourtroom(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(140), tid(141)
	row := borrowedSetting(t, l, notice, attach, "Status conference is set for March 3, 2026.")
	if row.Location != "Courtroom 2" || row.LocationFrom != attach {
		t.Fatalf("borrowed courtroom: %+v", row)
	}
	l.ingest(l.version2(attach, tid(142), "Status conference is set for March 3, 2026 at 9:00 AM in Courtroom 4."))
	rows := mustQueue(t, l)
	if len(rows) != 1 || rows[0].ID != row.ID || rows[0].Location != "Courtroom 4" || rows[0].Time != "9:00 AM" || rows[0].LocationFrom != attach {
		t.Fatalf("changed courtroom: %+v", rows)
	}
	l.ingest(l.version2(attach, tid(143), "Status conference is set for March 3, 2026."))
	rows = mustQueue(t, l)
	if len(rows) != 1 || rows[0].Time != "" || rows[0].EndTime != "" || rows[0].Location != "" {
		t.Fatalf("dropped time and courtroom stayed: %+v", rows)
	}
	if !rows[0].TimeFrom.IsZero() || !rows[0].LocationFrom.IsZero() {
		t.Fatalf("lenders stayed after the values were dropped: %+v", rows[0])
	}
	if rows[0].Fingerprint != fingerprint(rows[0]) {
		t.Fatalf("fingerprint not recomputed: %s", rows[0].Fingerprint)
	}
}

func TestCallerWithoutTheAttachmentGetsNoBorrowedCourtroom(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(144), tid(145)
	row := borrowedSetting(t, l, notice, attach, "Status conference is set for March 3, 2026.")
	l.permit(l.staff, notice)
	got, err := l.svc.Get(l.ctx, l.staff, row.ID)
	if err != nil || got.Time != "" || got.Location != "" || !got.LocationFrom.IsZero() {
		t.Fatalf("borrowed values reached a caller without the attachment: %v %+v", err, got)
	}

	// A version that drops the clock but keeps the courtroom still lends the place.
	l.ingest(l.version2(attach, tid(146), "Status conference is set for March 3, 2026 in Courtroom 2."))
	full, err := l.svc.Get(l.ctx, l.attorney, row.ID)
	if err != nil || full.Time != "" || !full.TimeFrom.IsZero() || full.Location != "Courtroom 2" || full.LocationFrom != attach {
		t.Fatalf("courtroom without a clock: %v %+v", err, full)
	}
	got, err = l.svc.Get(l.ctx, l.staff, row.ID)
	if err != nil || got.Location != "" {
		t.Fatalf("courtroom reached a caller without the attachment: %v %+v", err, got)
	}

	// The notice's own courtroom is the notice's; only the borrowed clock is withheld.
	m := newLab(t)
	notice2, attach2 := tid(147), tid(148)
	own := borrowedSetting(t, m, notice2, attach2, "Status conference is set for March 3, 2026 in Courtroom 7.")
	if own.Location != "Courtroom 7" || !own.LocationFrom.IsZero() {
		t.Fatalf("notice courtroom: %+v", own)
	}
	m.permit(m.staff, notice2)
	got, err = m.svc.Get(m.ctx, m.staff, own.ID)
	if err != nil || got.Time != "" || got.Location != "Courtroom 7" {
		t.Fatalf("notice courtroom was withheld or the clock leaked: %v %+v", err, got)
	}
}

func TestAcceptedDateIsMarkedSupersededWhenTheCourtroomChanges(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(150), tid(151)
	row := borrowedSetting(t, l, notice, attach, "Status conference is set for March 3, 2026.")
	accepted, err := l.svc.Accept(l.ctx, l.attorney, row.ID, seen(row, Edits{}))
	if err != nil || accepted.ResultEventID.IsZero() || len(l.cal.events) != 1 {
		t.Fatal(err, accepted, l.cal.events)
	}
	before := l.cal.events[0]
	if before.Location != "Courtroom 2" {
		t.Fatalf("accepted event: %+v", before)
	}
	link := "/practice/matters/" + string(tid(8))
	v2 := l.version2(attach, tid(152), "Status conference is set for March 3, 2026 at 9:00 AM in Courtroom 4.")
	for round := 0; round < 2; round++ {
		l.ingest(v2)
		if len(l.cal.events) != 1 {
			t.Fatalf("round %d: events %+v", round, l.cal.events)
		}
		ev := l.cal.events[0]
		if ev.StartsAt != before.StartsAt || ev.EndsAt != before.EndsAt || ev.Location != "Courtroom 2" {
			t.Fatalf("round %d: the accepted entry moved: %+v", round, ev)
		}
		if supersededLines(ev.Notes) != 1 || !strings.Contains(ev.Notes, link) || !strings.HasPrefix(ev.Notes, before.Notes) {
			t.Fatalf("round %d: notes %q", round, ev.Notes)
		}
		if strings.Contains(ev.Notes, "Courtroom 4") || strings.Contains(ev.Notes, "Status conference") {
			t.Fatalf("round %d: the line quotes the document: %q", round, ev.Notes)
		}
		queue := mustQueue(t, l)
		if len(queue) != 1 || queue[0].Supersedes != row.ID || queue[0].Location != "Courtroom 4" || queue[0].Time != "9:00 AM" || queue[0].Status != StatusPending {
			t.Fatalf("round %d: replacement %+v", round, queue)
		}
	}

	// A later version updates the waiting replacement instead of opening another.
	l.ingest(l.version2(attach, tid(153), "Status conference is set for March 3, 2026 at 9:00 AM in Courtroom 5."))
	queue := mustQueue(t, l)
	if len(queue) != 1 || queue[0].Location != "Courtroom 5" || supersededLines(l.cal.events[0].Notes) != 1 {
		t.Fatalf("third version: %+v %q", queue, l.cal.events[0].Notes)
	}

	// Accepting the replacement adds the new entry and keeps the old one.
	next, err := l.svc.Accept(l.ctx, l.attorney, queue[0].ID, seen(queue[0], Edits{}))
	if err != nil || next.ResultEventID.IsZero() || next.ResultEventID == accepted.ResultEventID {
		t.Fatalf("replacement folded into the old entry: %v %+v", err, next)
	}
	if len(l.cal.events) != 2 || l.cal.events[0].Location != "Courtroom 2" || l.cal.events[1].Location != "Courtroom 5" {
		t.Fatalf("events after accepting the replacement: %+v", l.cal.events)
	}
}

func TestAcceptedDateIsMarkedSupersededWhenTheTimeIsDropped(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(154), tid(155)
	row := borrowedSetting(t, l, notice, attach, "Status conference is set for March 3, 2026.")
	if _, err := l.svc.Accept(l.ctx, l.attorney, row.ID, seen(row, Edits{})); err != nil {
		t.Fatal(err)
	}
	before := l.cal.events[0]
	v2 := l.version2(attach, tid(156), "Status conference is set for March 3, 2026.")
	for round := 0; round < 2; round++ {
		l.ingest(v2)
		ev := l.cal.events[0]
		if len(l.cal.events) != 1 || ev.StartsAt != before.StartsAt || ev.AllDay != before.AllDay || ev.Location != "Courtroom 2" {
			t.Fatalf("round %d: the accepted entry changed: %+v", round, l.cal.events)
		}
		if supersededLines(ev.Notes) != 1 || !strings.Contains(ev.Notes, "/practice/matters/"+string(tid(8))) {
			t.Fatalf("round %d: notes %q", round, ev.Notes)
		}
		queue := mustQueue(t, l)
		if len(queue) != 1 || queue[0].Supersedes != row.ID || queue[0].Time != "" || queue[0].Location != "" {
			t.Fatalf("round %d: replacement %+v", round, queue)
		}
	}
}

func TestNewAttachmentClockUpdatesTheBorrowedTime(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(157), tid(158)
	row := borrowedSetting(t, l, notice, attach, "Status conference is set for March 3, 2026.")
	l.ingest(l.version2(attach, tid(159), "Status conference is set for March 3, 2026 at 10:00 AM in Courtroom 2."))
	rows := mustQueue(t, l)
	if len(rows) != 1 || rows[0].ID != row.ID || rows[0].Time != "10:00 AM" || rows[0].Resolution != "" {
		t.Fatalf("a new clock from the lending attachment read as another hearing: %+v", rows)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{})); err != nil {
		t.Fatal(err)
	}
	before := l.cal.events[0]
	l.ingest(l.version2(attach, tid(160), "Status conference is set for March 3, 2026 at 1:30 PM in Courtroom 2."))
	queue := mustQueue(t, l)
	if len(queue) != 1 || queue[0].Supersedes != row.ID || queue[0].Time != "1:30 PM" {
		t.Fatalf("replacement for a new clock: %+v", queue)
	}
	if ev := l.cal.events[0]; len(l.cal.events) != 1 || ev.StartsAt != before.StartsAt || supersededLines(ev.Notes) != 1 {
		t.Fatalf("accepted entry after a new clock: %+v", l.cal.events)
	}
}
