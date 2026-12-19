package courtcal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestMatterChangeRequiresTheFileBeFiledThere(t *testing.T) {
	l := newLab(t)
	file := tid(150)
	l.permit(l.attorney, file)
	l.svc.d.Placement = func(context.Context, domain.ID) (domain.ID, error) { return tid(8), nil }
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2."))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	other := tid(151)
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{MatterID: &other})); err == nil || l.cal.creates != 0 {
		t.Fatal("accepted onto a matter the file is not filed on")
	}
	ok, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil || ok.ResultEventID.IsZero() || l.cal.events[0].Title == "" {
		t.Fatal(err, ok)
	}
	if l.cal.events[0].MatterID != tid(8) || l.cal.events[0].Title == "Court date" {
		t.Fatalf("filed source: %+v", l.cal.events[0])
	}
}

func TestUnfiledSourceDoesNotCopyItsTextOntoTheCalendar(t *testing.T) {
	l := newLab(t)
	file := tid(152)
	l.permit(l.attorney, file)
	l.svc.d.Placement = func(context.Context, domain.ID) (domain.ID, error) { return "", nil }
	src := l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2.")
	src.MatterID = ""
	rows, err := l.svc.Ingest(l.ctx, src)
	if err != nil || len(rows) != 1 || rows[0].Resolution != ResUnmatched {
		t.Fatal(err, rows)
	}
	matter := tid(8)
	ok, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{MatterID: &matter, ConfirmCalendarText: true}))
	if err != nil || len(l.cal.events) != 1 {
		t.Fatal(err)
	}
	if l.cal.events[0].Title != "Court date" || l.cal.events[0].Location != "Courtroom 2" {
		t.Fatalf("source text landed on the other matter: %+v", l.cal.events[0])
	}
	_ = ok
}

func TestSameDayRescheduleKeepsThePriorClock(t *testing.T) {
	l := newLab(t)
	file := tid(153)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil {
		t.Fatal(err)
	}
	later := l.cal.events[0]
	later.ID = tid(154)
	later.Title = "Settlement conference"
	later.StartsAt = domain.UnixMicroUTC(later.Start().Add(5 * time.Hour))
	later.EndsAt = domain.UnixMicroUTC(later.End().Add(5 * time.Hour))
	l.cal.events = append(l.cal.events, later)
	text := "The hearing on March 3, 2026 at 9:00 AM is continued to March 3, 2026 at 2:00 PM."
	var moved, prior int
	for _, c := range Extract(text, 2026) {
		if c.Kind == KindReschedule {
			moved++
		}
		if c.Date == "2026-03-03" && c.Time == "9:00 AM" && c.Kind == KindReschedule {
			t.Fatal("the prior time was classified as the new setting")
		}
	}
	if moved != 1 {
		t.Fatalf("reschedule candidates: %d", moved)
	}
	next := l.src(file, text)
	next.VersionID = tid(155)
	l.version[file] = next.VersionID
	proposed, err := l.svc.Ingest(l.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	var row Proposal
	for _, p := range proposed {
		if p.Kind == KindReschedule {
			row = p
		}
		if p.Kind == KindHistorical {
			prior++
		}
	}
	if row.Time != "2:00 PM" || row.TargetEventID != accepted.ResultEventID {
		t.Fatalf("same-day move: %+v", proposed)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, row.ID, seen(row, Edits{TargetEventID: &later.ID})); err == nil {
		t.Fatal("the 2 PM event was treated as the prior setting")
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, row.ID, seen(row, Edits{})); err != nil {
		t.Fatal(err)
	}
	last := l.cal.events[len(l.cal.events)-1]
	if eventClock(last.Start().In(l.svc.d.Zone())) != "2:00 PM" {
		t.Fatalf("new entry clock: %s", last.Start())
	}
}

func TestMissingRenditionStopsAfterTheRetryLimit(t *testing.T) {
	l := newLab(t)
	file := tid(156)
	if _, err := l.svc.Enqueue(l.ctx, Job{FileID: file, VersionID: tid(157), MatterID: tid(8)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		l.now = l.now.Add(time.Minute)
		if _, err := l.svc.RunOnce(l.ctx); err != nil {
			t.Fatal(err)
		}
	}
	job, found, err := l.store.JobByVersion(l.ctx, file, tid(157))
	if err != nil || !found || job.Status != jobDone {
		t.Fatalf("job kept waiting: found=%v err=%v %+v", found, err, job)
	}
	rows, err := l.store.List(l.ctx, ListFilter{})
	if err != nil || len(rows) != 1 || rows[0].Resolution != ResMissing {
		t.Fatalf("placeholder: %v %+v", err, rows)
	}
	l.now = l.now.Add(time.Minute)
	if ran, err := l.svc.RunOnce(l.ctx); err != nil || ran {
		t.Fatalf("finished job ran again: %v %v", ran, err)
	}
}

func TestClosedMatterDoesNotWaitForPublication(t *testing.T) {
	l := newLab(t)
	file := tid(158)
	l.svc.d.Matter = func(context.Context, domain.ID) (string, domain.ID, error) { return "closed", "", nil }
	if _, err := l.svc.Enqueue(l.ctx, Job{FileID: file, VersionID: tid(159), MatterID: tid(8)}); err != nil {
		t.Fatal(err)
	}
	l.now = l.now.Add(time.Minute)
	if _, err := l.svc.RunOnce(l.ctx); err != nil {
		t.Fatal(err)
	}
	job, found, err := l.store.JobByVersion(l.ctx, file, tid(159))
	if err != nil || !found || job.Status != jobDone || job.Attempts != 1 {
		t.Fatalf("closed matter kept waiting: found=%v err=%v %+v", found, err, job)
	}
}

func TestWaitingImportIsUpdatedWhenPublicationIsOrdinary(t *testing.T) {
	if !AttachPublication(true, "correspondence", "Please find the enclosed invoice.", false) {
		t.Fatal("a waiting import was left without its published copy")
	}
	if AttachPublication(false, "correspondence", "Please find the enclosed invoice.", false) {
		t.Fatal("an ordinary document was queued")
	}
}

func TestNewerAttachmentVersionCanStillBeDeclined(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(160), tid(161)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "Status conference is set for March 3, 2026.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, "Status conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if err := l.svc.NoteLinked(l.ctx, notice, attach); err != nil {
		t.Fatal(err)
	}
	next := l.src(attach, "Status conference is set for March 3, 2026 at 9:00 AM.")
	next.VersionID = tid(162)
	l.version[attach] = next.VersionID
	if _, err := l.svc.Ingest(l.ctx, next); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 1 {
		t.Fatalf("queue: %+v", rows)
	}
	var old bool
	for _, src := range rows[0].Sources {
		if src.FileID == attach && src.VersionID != next.VersionID {
			old = true
		}
	}
	if old {
		t.Fatalf("old attachment version retained: %+v", rows[0].Sources)
	}
	if _, err := l.svc.Decline(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{})); err != nil {
		t.Fatal(err)
	}
}

func TestLinkedSameClockIsOneHearingWhenTitlesDiffer(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(163), tid(164)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "Status conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, "Pretrial conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if rows := mustQueue(t, l); len(rows) != 2 {
		t.Fatalf("unlinked titles: %+v", rows)
	}
	if err := l.store.Link(l.ctx, notice, attach); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	first, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil {
		t.Fatal(err)
	}
	second, err := l.svc.Accept(l.ctx, l.attorney, rows[1].ID, seen(rows[1], Edits{}))
	if err != nil {
		t.Fatal(err)
	}
	if l.cal.creates != 1 || second.ResultEventID != first.ResultEventID {
		t.Fatalf("creates=%d first=%s second=%s", l.cal.creates, first.ResultEventID, second.ResultEventID)
	}
	if err := l.svc.NoteLinked(l.ctx, notice, attach); err != nil {
		t.Fatal(err)
	}
}

func TestLinkedIngestCollapsesDifferentTitlesAtTheSameTime(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(165), tid(166)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	if err := l.store.Link(l.ctx, notice, attach); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "Status conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, "Pretrial conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if rows := mustQueue(t, l); len(rows) != 1 || rows[0].Time != "9:00 AM" {
		t.Fatalf("linked same-time hearings stayed apart: %+v", rows)
	}
}

func TestRuleOffsetSurvivesALongerLowercase(t *testing.T) {
	text := strings.Repeat("İ", 400) + " Response due within 21 days of the hearing on March 3, 2026."
	cands := []Candidate{{Kind: KindHearing, Date: "2026-03-03", Title: "Hearing"}}
	out := applyRules(text, cands, []Rule{{Phrase: "within 21 days of the hearing", Anchor: "hearing", OffsetDays: 21, Title: "Response due", Active: true}})
	n := 0
	for _, c := range out {
		if c.Calculated && c.Date == "2026-03-24" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("calculated=%d %+v", n, out)
	}
}
