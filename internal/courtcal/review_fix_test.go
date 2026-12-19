package courtcal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestSameDaySettingsStaySeparate(t *testing.T) {
	l := newLab(t)
	file := tid(40)
	l.permit(l.attorney, file)
	text := "A status conference is set for March 3, 2026. A pretrial conference is set for March 3, 2026."
	rows, err := l.svc.Ingest(l.ctx, l.src(file, text))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, row := range rows {
		if row.Date == "2026-03-03" && row.Kind == KindHearing {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("same-day hearings collapsed: %+v", rows)
	}
}

func TestNoticeAndAttachmentShareOneTime(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(41), tid(42)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	a := l.src(notice, "Trial Setting is set for March 3, 2026.")
	b := l.src(attach, "Trial Setting is set for March 3, 2026 at 9:00 AM.")
	b.MatterID = a.MatterID
	if _, err := l.svc.Ingest(l.ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, b); err != nil {
		t.Fatal(err)
	}
	rows, err := l.svc.Queue(l.ctx, l.attorney, ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	var kept Proposal
	for _, row := range rows {
		if row.Date == "2026-03-03" {
			n++
			kept = row
		}
	}
	if n != 1 || kept.Time != "9:00 AM" {
		t.Fatalf("notice and attachment: %d %+v", n, rows)
	}
}

func TestNewVersionUpdatesTheReviewableSource(t *testing.T) {
	l := newLab(t)
	file := tid(43)
	l.permit(l.attorney, file)
	first := l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM.")
	rows, err := l.svc.Ingest(l.ctx, first)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	next := first
	next.VersionID = tid(44)
	l.version[file] = next.VersionID
	next.Text = "The hearing is set for March 3, 2026 at 9:00 AM. No change to the setting."
	if _, err := l.svc.Ingest(l.ctx, next); err != nil {
		t.Fatal(err)
	}
	got, err := l.svc.Get(l.ctx, l.attorney, rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.VersionID != next.VersionID {
		t.Fatalf("review still cites %s", got.VersionID)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, got.ID, seen(got, Edits{})); err != nil {
		t.Fatal(err)
	}
}

func TestAttorneyOnlyCalendarTextStaysGeneric(t *testing.T) {
	l := newLab(t)
	file := tid(45)
	l.permit(l.attorney, file)
	src := l.src(file, "The privileged hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2.")
	src.AttorneyOnly = true
	rows, err := l.svc.Ingest(l.ctx, src)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	accepted, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil {
		t.Fatal(err)
	}
	if accepted.Status != StatusAccepted {
		t.Fatal(accepted.Status)
	}
	ev := l.cal.events[0]
	// The notice's text stays off the calendar; the court's date, time and place stay on.
	if ev.Title != "Court date" || ev.Location != "Courtroom 2" || strings.Contains(ev.Notes, "privileged") {
		t.Fatalf("calendar kept attorney-only text or lost the setting: %+v", ev)
	}
	if len(ev.Attendees) != 1 || ev.Attendees[0] != l.attorney.UserID {
		t.Fatalf("attendees: %+v", ev.Attendees)
	}
}

func TestTwoHearingsDoNotFeedOneRule(t *testing.T) {
	l := newLab(t)
	if err := l.store.PutRule(l.ctx, Rule{Phrase: "within 21 days of the hearing", Anchor: "hearing", OffsetDays: 21, Title: "Response due", Active: true}); err != nil {
		t.Fatal(err)
	}
	file := tid(46)
	l.permit(l.attorney, file)
	text := "A hearing is set for March 3, 2026 at 9:00 AM. Another hearing is set for June 1, 2026 at 1:30 PM. Response due within 21 days of the hearing."
	rows, err := l.svc.Ingest(l.ctx, l.src(file, text))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Calculated {
			t.Fatalf("calculated from an ambiguous anchor: %+v", row)
		}
	}
}

func TestHiddenSourceAndUnverifiedVersion(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(70), tid(71)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	text := "The hearing is set for March 3, 2026 at 9:00 AM."
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, text)); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, text)); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 1 || len(rows[0].Sources) != 2 {
		t.Fatalf("sources: %+v", rows)
	}
	delete(l.allow, string(l.attorney.UserID)+"/"+string(attach))
	got, err := l.svc.Get(l.ctx, l.attorney, rows[0].ID)
	if err != nil || len(got.Sources) != 1 || got.Sources[0].FileID != notice {
		t.Fatalf("hidden source still exposed: %v %+v", err, got.Sources)
	}
	l.svc.d.SeeMatter = func(context.Context, domain.Principal, domain.ID) error {
		return errors.New("matter lookup failed")
	}
	if _, err := l.svc.Get(l.ctx, l.attorney, rows[0].ID); err == nil {
		t.Fatal("an unverified matter still opened the proposal")
	}
	l.svc.d.SeeMatter = nil
	l.svc.d.Version = func(context.Context, domain.ID) (domain.ID, error) {
		return "", errors.New("version lookup failed")
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, Edits{}); err == nil || l.cal.creates != 0 {
		t.Fatal("accepted when the current version could not be read")
	}
	l.svc.d.Version = func(_ context.Context, file domain.ID) (domain.ID, error) { return l.version[file], nil }
	l.svc.d.Placement = func(context.Context, domain.ID) (domain.ID, error) { return tid(99), nil }
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, Edits{}); err == nil || l.cal.creates != 0 {
		t.Fatal("accepted after the file moved to another matter")
	}
}

func TestOrdinaryDocumentIsNotAReviewItem(t *testing.T) {
	l := newLab(t)
	model := &countingModel{}
	l.svc.d.Model = model
	rows, err := l.svc.Ingest(l.ctx, l.src(tid(80), "Please find the enclosed invoice for services rendered."))
	if err != nil || len(rows) != 0 || model.calls != 0 {
		t.Fatalf("ordinary document: calls=%d err=%v rows=%+v", model.calls, err, rows)
	}
	hearing := l.src(tid(81), "The hearing is set for March 3, 2026 at 9:00 AM.")
	l.permit(l.attorney, tid(81))
	if _, err := l.svc.Ingest(l.ctx, hearing); err != nil {
		t.Fatal(err)
	}
	if model.calls != 1 {
		t.Fatalf("model calls = %d", model.calls)
	}
	for _, row := range mustQueue(t, l) {
		if row.Date == "2026-05-01" {
			t.Fatalf("invented model date kept: %+v", row)
		}
	}
}

type countingModel struct{ calls int }

func (m *countingModel) Extract(context.Context, string) ([]Candidate, error) {
	m.calls++
	return []Candidate{{Date: "2026-05-01", Kind: KindHearing, Title: "Invented"}}, nil
}

// A firm-only attachment is the firm's, so its time fills in the setting for everyone at
// the firm.
func TestFirmOnlyAttachmentLendsItsTime(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(82), tid(83)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	l.permit(l.staff, notice)
	l.permit(l.staff, attach)
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "Status conference is set for March 3, 2026.")); err != nil {
		t.Fatal(err)
	}
	secret := l.src(attach, "Status conference is set for March 3, 2026 at 9:00 AM to 10:30 AM in Courtroom 2.")
	secret.AttorneyOnly = true
	if _, err := l.svc.Ingest(l.ctx, secret); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 1 || rows[0].Time != "9:00 AM" || rows[0].EndTime == "" || rows[0].Location == "" {
		t.Fatalf("firm-only time or end time not used: %+v", rows)
	}
	shown, err := l.svc.Get(l.ctx, l.staff, rows[0].ID)
	if err != nil || shown.Time != "9:00 AM" {
		t.Fatalf("staff didn't see the time: %v %+v", err, shown)
	}
}

func TestRunOnceKeepsAttorneyOnly(t *testing.T) {
	l := newLab(t)
	file := tid(84)
	l.permit(l.attorney, file)
	l.svc.d.Restricted = func(context.Context, domain.ID) (bool, error) { return true, nil }
	l.svc.d.Text = func(context.Context, Job) (string, error) {
		return "The hearing is set for March 3, 2026 at 9:00 AM.", nil
	}
	if _, err := l.svc.Enqueue(l.ctx, Job{FileID: file, VersionID: tid(85), RenditionID: tid(86), MatterID: tid(8)}); err != nil {
		t.Fatal(err)
	}
	l.version[file] = tid(85)
	if _, err := l.svc.RunOnce(l.ctx); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 1 || !rows[0].AttorneyOnly {
		t.Fatalf("automatic proposal: %+v", rows)
	}
	accepted, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil || accepted.ResultEventID.IsZero() {
		t.Fatal(err)
	}
	if l.cal.events[0].Title != "Court date" {
		t.Fatalf("title: %s", l.cal.events[0].Title)
	}
}

func TestRenditionDuringARunIsNotMarkedDone(t *testing.T) {
	l := newLab(t)
	file, version, rendition := tid(86), tid(87), tid(88)
	if _, err := l.svc.Enqueue(l.ctx, Job{FileID: file, VersionID: version}); err != nil {
		t.Fatal(err)
	}
	job, ok, err := l.store.Claim(l.ctx, "worker", l.now, time.Minute)
	if err != nil || !ok || job.Status != jobRunning {
		t.Fatal(err, ok, job.Status)
	}
	if _, err := l.svc.Enqueue(l.ctx, Job{FileID: file, VersionID: version, RenditionID: rendition}); err != nil {
		t.Fatal(err)
	}
	if err := l.store.Finish(l.ctx, job.ID, job.LeaseOwner, job.ClaimToken); err != nil {
		t.Fatal(err)
	}
	got, found, err := l.store.JobByVersion(l.ctx, file, version)
	if err != nil || !found || got.Status != jobQueued || got.RenditionID != rendition {
		t.Fatalf("job: found=%v err=%v %+v", found, err, got)
	}
}

func TestLinkedFilesMergeWithoutTheSameFingerprint(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(89), tid(90)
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
	ids, err := l.store.Linked(l.ctx, notice)
	if err != nil || len(ids) != 1 || ids[0] != attach {
		t.Fatalf("link: %v %+v", err, ids)
	}
	rows := mustQueue(t, l)
	if len(rows) != 1 || rows[0].Time != "9:00 AM" {
		t.Fatalf("linked proposals: %+v", rows)
	}
}

func TestDeclineDoesNotEraseAnAcceptedEvent(t *testing.T) {
	l := newLab(t)
	file := tid(91)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{})); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Decline(l.ctx, l.attorney, rows[0].ID, Edits{}); err == nil || len(l.cal.events) != 1 {
		t.Fatalf("decline removed the event: %v %d", err, len(l.cal.events))
	}
}

func TestRescheduleTargetMustMatchTheOriginalSetting(t *testing.T) {
	l := newLab(t)
	file := tid(92)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil {
		t.Fatal(err)
	}
	other := l.cal.events[0]
	other.ID = tid(93)
	other.StartsAt = domain.UnixMicroUTC(other.Start().AddDate(0, 0, 10))
	other.EndsAt = domain.UnixMicroUTC(other.End().AddDate(0, 0, 10))
	l.cal.events = append(l.cal.events, other)
	next := l.src(file, "The hearing on March 3, 2026 at 9:00 AM is continued to April 2, 2026 at 9:00 AM.")
	next.VersionID = tid(94)
	l.version[file] = next.VersionID
	proposed, err := l.svc.Ingest(l.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	var moved Proposal
	for _, row := range proposed {
		if row.Date == "2026-04-02" {
			moved = row
		}
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, moved.ID, Edits{TargetEventID: &other.ID}); err == nil {
		t.Fatal("accepted a reschedule onto an event the notice does not name")
	}
	if l.cal.events[0].Start().In(l.svc.d.Zone()).Format("2006-01-02") != "2026-03-03" {
		t.Fatal("the original event moved")
	}
	_ = accepted
}

func TestMovedFileDoesNotKeepTheOldMatter(t *testing.T) {
	l := newLab(t)
	file := tid(95)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil {
		t.Fatal(err)
	}
	target := tid(96)
	_, err = l.store.Update(l.ctx, rows[0].ID, func(_ context.Context, p Proposal) (Proposal, []Decision, error) {
		p.TargetEventID = target
		p.Conflict = "another event on this matter"
		return p, nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	l.svc.d.Placement = func(context.Context, domain.ID) (domain.ID, error) { return tid(97), nil }
	got, err := l.svc.Get(l.ctx, l.attorney, rows[0].ID)
	if err != nil || !got.MatterID.IsZero() || !got.TargetEventID.IsZero() || got.Conflict != "" {
		t.Fatalf("old matter still visible: %v %+v", err, got)
	}
}

func TestRuleDoesNotUseADateThePhraseDoesNotName(t *testing.T) {
	l := newLab(t)
	if err := l.store.PutRule(l.ctx, Rule{Phrase: "within 21 days of the hearing", Anchor: "hearing", OffsetDays: 21, Title: "Response due", Active: true}); err != nil {
		t.Fatal(err)
	}
	file := tid(98)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM. Response due within 21 days of the hearing."))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Calculated {
			t.Fatalf("calculated without the date in the phrase: %+v", row)
		}
	}
}

func TestMissingDatesStayVisible(t *testing.T) {
	l := newLab(t)
	file := tid(47)
	other := tid(48)
	l.permit(l.attorney, file)
	l.permit(l.attorney, other)
	l.svc.d.Model = errModel{}
	src := l.src(file, "This scheduling order discusses procedure and names no calendar day.")
	src.ExpectCourt = true
	rows, err := l.svc.Ingest(l.ctx, src)
	if err != nil || len(rows) != 1 || rows[0].ID.IsZero() || rows[0].Resolution != ResMissing {
		t.Fatalf("missing dates: %v %+v", err, rows)
	}
	empty := l.src(other, "")
	empty.ExpectCourt = true
	more, err := l.svc.Ingest(l.ctx, empty)
	if err != nil || len(more) != 1 || more[0].ID.IsZero() || more[0].ID == rows[0].ID {
		t.Fatalf("second missing notice: %v %+v", err, more)
	}
}

type errModel struct{}

func (errModel) Extract(context.Context, string) ([]Candidate, error) {
	return nil, errors.New("model unavailable")
}
