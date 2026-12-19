package courtcal

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestClientCannotReviewCourtDates(t *testing.T) {
	l := newLab(t)
	file := tid(110)
	client := domain.Principal{UserID: tid(111), Roles: []domain.Role{domain.RoleClient}, Source: domain.SourceUI}
	l.permit(client, file)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	if _, err := l.svc.Get(l.ctx, client, rows[0].ID); err == nil {
		t.Fatal("a client opened the review")
	}
	if q, err := l.svc.Queue(l.ctx, client, ListFilter{}); err != nil || len(q) != 0 {
		t.Fatalf("client queue: %v %+v", err, q)
	}
	if _, err := l.svc.Decline(l.ctx, client, rows[0].ID, seen(rows[0], Edits{})); err == nil {
		t.Fatal("a client declined a court date")
	}
}

func TestAttorneyOnlyIsRecheckedAtApproval(t *testing.T) {
	l := newLab(t)
	file := tid(112)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2."))
	if err != nil || len(rows) != 1 || rows[0].AttorneyOnly {
		t.Fatal(err, rows)
	}
	l.svc.d.Restricted = func(context.Context, domain.ID) (bool, error) { return true, nil }
	accepted, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil {
		t.Fatal(err)
	}
	if accepted.ResultEventID.IsZero() || l.cal.events[0].Title != "Court date" || l.cal.events[0].Location != "Courtroom 2" {
		t.Fatalf("stale attorney-only flag: %+v %+v", accepted, l.cal.events)
	}
}

func TestAttachmentTimeHidesWhenAccessChanges(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(113), tid(114)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "Status conference is set for March 3, 2026.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, "Status conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 1 || rows[0].Time != "9:00 AM" {
		t.Fatalf("shared time: %+v", rows)
	}
	delete(l.allow, string(l.attorney.UserID)+"/"+string(attach))
	got, err := l.svc.Get(l.ctx, l.attorney, rows[0].ID)
	if err != nil || got.Time != "" {
		t.Fatalf("time stayed after the attachment was hidden: %v %+v", err, got)
	}
}

func TestApprovalRequiresTheRevisionThatWasReviewed(t *testing.T) {
	l := newLab(t)
	file := tid(115)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM to 10:00 AM in Courtroom 2."))
	if err != nil || len(rows) != 1 || rows[0].EndTime == "" {
		t.Fatal(err, rows)
	}
	stale := rows[0].Seen()
	next := l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM.")
	next.VersionID = tid(116)
	l.version[file] = next.VersionID
	if _, err := l.svc.Ingest(l.ctx, next); err != nil {
		t.Fatal(err)
	}
	got, err := l.svc.Get(l.ctx, l.attorney, rows[0].ID)
	if err != nil || got.EndTime != "" || got.Location != "" || got.VersionID != next.VersionID {
		t.Fatalf("newer version kept removed fields: %v %+v", err, got)
	}
	old := stale
	if _, err := l.svc.Accept(l.ctx, l.attorney, got.ID, Edits{SeenUpdatedAt: &old}); err == nil || l.cal.creates != 0 {
		t.Fatal("accepted a revision the reviewer had not opened")
	}
}

func TestCancellationIsNotTheAcceptedHearing(t *testing.T) {
	l := newLab(t)
	file := tid(117)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{})); err != nil {
		t.Fatal(err)
	}
	next := l.src(file, "The hearing on March 3, 2026 at 9:00 AM is cancelled.")
	next.VersionID = tid(118)
	l.version[file] = next.VersionID
	proposed, err := l.svc.Ingest(l.ctx, next)
	if err != nil || len(proposed) != 1 || proposed[0].Kind != KindCancel || proposed[0].ID == rows[0].ID {
		t.Fatalf("cancellation collapsed into the hearing: %v %+v", err, proposed)
	}
}

func TestLinkedFilesDoNotMergeDistinctSettings(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(119), tid(120)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "A status conference is set for March 3, 2026.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, "A pretrial conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if err := l.svc.NoteLinked(l.ctx, notice, attach); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 2 {
		t.Fatalf("distinct linked settings merged: %+v", rows)
	}
}

func TestRescheduleIgnoresADateThatIsNotThePriorSetting(t *testing.T) {
	l := newLab(t)
	file := tid(121)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil {
		t.Fatal(err)
	}
	next := l.src(file, "The petition was filed on March 3, 2026. The matter is continued to April 2, 2026 at 9:00 AM.")
	next.VersionID = tid(122)
	l.version[file] = next.VersionID
	proposed, err := l.svc.Ingest(l.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range proposed {
		if row.Kind == KindReschedule && row.TargetEventID == accepted.ResultEventID && row.Resolution == "" {
			t.Fatalf("filing date selected the hearing: %+v", row)
		}
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, proposed[0].ID, seen(proposed[0], Edits{TargetEventID: &accepted.ResultEventID})); err == nil {
		t.Fatal("approved a reschedule onto a date the notice does not name as the prior setting")
	}
}

func TestPublicationUsesTheCourtClassification(t *testing.T) {
	if !ShouldQueuePublication("court_notice", "ordinary letter", false) {
		t.Fatal("court_notice was not queued")
	}
	if !ShouldQueuePublication("", "", true) {
		t.Fatal("an unreadable rendition was skipped")
	}
	if ShouldQueuePublication("correspondence", "Please find the enclosed invoice.", false) {
		t.Fatal("an ordinary document was queued")
	}
}

func TestDoneDeadlineIsNotReused(t *testing.T) {
	l := newLab(t)
	file := tid(123)
	l.permit(l.attorney, file)
	l.cal.deadlines = append(l.cal.deadlines, calendar.Deadline{Deadline: domain.Deadline{
		Meta: domain.Meta{ID: tid(124)}, MatterID: tid(8), Title: "Discovery responses are due on April 15, 2026.",
		DueOn: "2026-04-15", Status: calendar.StatusDone, ResponsibleUserID: l.attorney.UserID,
	}})
	rows, err := l.svc.Ingest(l.ctx, l.src(file, l.order()))
	if err != nil {
		t.Fatal(err)
	}
	var deadline Proposal
	for _, row := range rows {
		if row.Kind == KindDeadline {
			deadline = row
		}
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, deadline.ID, seen(deadline, Edits{})); err != nil {
		t.Fatal(err)
	}
	if len(l.cal.deadlines) != 2 || l.cal.deadlines[1].Status == calendar.StatusDone {
		t.Fatalf("reused a finished deadline: %+v", l.cal.deadlines)
	}
}

func TestOldClaimCannotFinishTheNewOne(t *testing.T) {
	l := newLab(t)
	file, version := tid(125), tid(126)
	if _, err := l.svc.Enqueue(l.ctx, Job{FileID: file, VersionID: version}); err != nil {
		t.Fatal(err)
	}
	first, ok, err := l.store.Claim(l.ctx, "worker-a", l.now, time.Minute)
	if err != nil || !ok {
		t.Fatal(err, ok)
	}
	l.store.ExpireLease(first.ID)
	second, ok, err := l.store.Claim(l.ctx, "worker-b", l.now.Add(2*time.Minute), time.Minute)
	if err != nil || !ok || second.ClaimToken == first.ClaimToken {
		t.Fatal(err, ok, first.ClaimToken, second.ClaimToken)
	}
	if err := l.store.Finish(l.ctx, first.ID, first.LeaseOwner, first.ClaimToken); err != nil {
		t.Fatal(err)
	}
	if err := l.store.Requeue(l.ctx, first.ID, first.LeaseOwner, first.ClaimToken, jobFailed, "stale", l.now); err != nil {
		t.Fatal(err)
	}
	got, found, err := l.store.JobByVersion(l.ctx, file, version)
	if err != nil || !found || got.Status != jobRunning || got.ClaimToken != second.ClaimToken {
		t.Fatalf("old claim changed the job: found=%v err=%v %+v", found, err, got)
	}
}
