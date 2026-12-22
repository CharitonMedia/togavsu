package courtcal

import (
	"context"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestCancelDoesNotReuseTheHearingMarker(t *testing.T) {
	l := newLab(t)
	file := tid(170)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{})); err != nil {
		t.Fatal(err)
	}
	next := l.src(file, "The hearing on March 3, 2026 at 9:00 AM is cancelled.")
	next.VersionID = tid(171)
	l.version[file] = next.VersionID
	proposed, err := l.svc.Ingest(l.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	var cancel Proposal
	for _, row := range proposed {
		if row.Kind == KindCancel {
			cancel = row
		}
	}
	if cancel.ID.IsZero() {
		t.Fatalf("no cancellation: %+v", proposed)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, cancel.ID, seen(cancel, Edits{})); err != nil {
		t.Fatal(err)
	}
	if len(l.cal.events) != 0 {
		t.Fatalf("cancellation left the hearing: %+v", l.cal.events)
	}
}

func TestCancelRequiresTheDescribedSetting(t *testing.T) {
	l := newLab(t)
	file := tid(172)
	l.permit(l.attorney, file)
	matter := tid(8)
	start := domain.UnixMicroUTC(l.now.AddDate(0, 0, 2))
	l.cal.events = []calendar.Event{
		{CalendarEvent: domain.CalendarEvent{Meta: domain.Meta{ID: tid(173)}, Title: "Status conference", Kind: calendar.KindCourtDate, MatterID: matter, StartsAt: start, EndsAt: start + int64(timeHour())}},
		{CalendarEvent: domain.CalendarEvent{Meta: domain.Meta{ID: tid(174)}, Title: "Settlement hearing", Kind: calendar.KindCourtDate, MatterID: matter, StartsAt: start, EndsAt: start + int64(timeHour())}},
		{CalendarEvent: domain.CalendarEvent{Meta: domain.Meta{ID: tid(175)}, Title: "Status conference", Kind: calendar.KindDeadline, MatterID: matter, StartsAt: start, EndsAt: start + int64(timeHour())}},
	}
	src := l.src(file, "The status conference on March 3, 2026 at 9:00 AM is cancelled.")
	src.MatterID = matter
	rows, err := l.svc.Ingest(l.ctx, src)
	if err != nil || len(rows) != 1 || rows[0].Kind != KindCancel || rows[0].TargetEventID != tid(173) {
		t.Fatalf("cancel match: %v %+v", err, rows)
	}
	wrong := tid(174)
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{TargetEventID: &wrong})); err == nil {
		t.Fatal("a different title was cancelled")
	}
	deadline := tid(175)
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{TargetEventID: &deadline})); err == nil {
		t.Fatal("a deadline was cancelled as a hearing")
	}
}

func timeHour() int64 { return int64(60 * 60 * 1e6) }

func TestConfirmDoesNotCopyAttorneyOnlyText(t *testing.T) {
	l := newLab(t)
	file := tid(176)
	l.permit(l.attorney, file)
	l.svc.d.Restricted = func(context.Context, domain.ID) (bool, error) { return true, nil }
	src := l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2.")
	rows, err := l.svc.Ingest(l.ctx, src)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{ConfirmCalendarText: true})); err != nil {
		t.Fatal(err)
	}
	ev := l.cal.events[0]
	if ev.Title != "Court date" || ev.Location != "Courtroom 2" || ev.AllDay {
		t.Fatalf("restricted source text reached the calendar: %+v", ev)
	}
}

func TestRefreshDropsAClockTheNewVersionOmits(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(177), tid(178)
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
	next := l.src(attach, "Status conference is set for March 3, 2026.")
	next.VersionID = tid(179)
	l.version[attach] = next.VersionID
	if _, err := l.svc.Ingest(l.ctx, next); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 1 || rows[0].Time != "" || !rows[0].TimeFrom.IsZero() {
		t.Fatalf("old clock kept: %+v", rows)
	}
}

func TestRevisedAcceptedSettingBecomesAReschedule(t *testing.T) {
	l := newLab(t)
	file := tid(180)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{}))
	if err != nil {
		t.Fatal(err)
	}
	next := l.src(file, "The hearing is set for April 2, 2026 at 2:00 PM.")
	next.VersionID = tid(181)
	l.version[file] = next.VersionID
	proposed, err := l.svc.Ingest(l.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	var moved Proposal
	for _, row := range proposed {
		if row.Kind == KindHearing && row.Date == "2026-04-02" {
			t.Fatalf("revised order created a second hearing: %+v", proposed)
		}
		if row.Kind == KindReschedule {
			moved = row
		}
	}
	if moved.TargetEventID != accepted.ResultEventID || moved.Date != "2026-04-02" {
		t.Fatalf("reschedule: %+v", proposed)
	}
}

func TestLinkedApprovalsCreateOneEvent(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(182), tid(183)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "Status conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, "Pretrial conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if err := l.store.Link(l.ctx, notice, attach); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 2 {
		t.Fatalf("queue: %+v", rows)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, row := range rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := l.svc.Accept(l.ctx, l.attorney, row.ID, seen(row, Edits{}))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if l.cal.creates != 1 {
		t.Fatalf("linked approvals created %d events", l.cal.creates)
	}
}

func TestBulkRollsBackWhenOneItemFails(t *testing.T) {
	l := newLab(t)
	file := tid(184)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, l.order()))
	if err != nil || len(rows) < 2 {
		t.Fatal(err, rows)
	}
	seenAt := map[domain.ID]string{}
	var ids []domain.ID
	for _, row := range rows {
		if row.Kind != KindHearing && row.Kind != KindDeadline {
			continue
		}
		ids = append(ids, row.ID)
		seenAt[row.ID] = row.Seen()
	}
	ids = append(ids, tid(185))
	if _, _, err := l.svc.Bulk(l.ctx, l.attorney, ids, "accept", seenAt); err == nil {
		t.Fatal("bulk accepted a missing id")
	}
	left := mustQueue(t, l)
	kept := 0
	for _, row := range left {
		if row.Kind == KindHearing || row.Kind == KindDeadline {
			if row.Status == StatusAccepted {
				t.Fatalf("bulk left an accepted proposal: %+v", row)
			}
			kept++
		}
	}
	if kept < 2 {
		t.Fatalf("bulk removed proposals: %+v", left)
	}
}

func TestModelReadsDatesTheGrammarMissed(t *testing.T) {
	l := newLab(t)
	model := &scriptedModel{rows: []Candidate{{
		Date: "2026-08-19", Kind: KindDeadline, Title: "Brief due",
		Excerpt: "the brief is due on 19 August 2026",
	}}}
	l.svc.d.Model = model
	file := tid(186)
	l.permit(l.attorney, file)
	text := "The hearing is set for March 3, 2026 at 9:00 AM. The brief is due on 19 August 2026."
	rows, err := l.svc.Ingest(l.ctx, l.src(file, text))
	if err != nil {
		t.Fatal(err)
	}
	if model.calls != 1 {
		t.Fatalf("model calls = %d", model.calls)
	}
	var brief bool
	for _, row := range rows {
		if row.Date == "2026-08-19" && row.Kind == KindDeadline {
			brief = true
		}
	}
	if !brief {
		t.Fatalf("missed date: %+v", rows)
	}
}

type scriptedModel struct {
	calls int
	rows  []Candidate
}

func (m *scriptedModel) Extract(context.Context, string) ([]Candidate, error) {
	m.calls++
	return m.rows, nil
}

func TestRunUsesTheDefaultIntervalWhenUnset(t *testing.T) {
	l := newLab(t)
	l.svc.d.Timing = func(context.Context) JobTiming { return JobTiming{} }
	ctx, cancel := context.WithCancel(l.ctx)
	cancel()
	if err := l.svc.Run(ctx); err != context.Canceled {
		t.Fatal(err)
	}
}

// The review form sends the extracted title back unchanged. That isn't a title the
// reviewer typed, so a firm-only notice still lands as "Court date".
func TestUnchangedFormTitleStaysOffTheCalendar(t *testing.T) {
	l := newLab(t)
	file := tid(177)
	l.permit(l.attorney, file)
	l.svc.d.Restricted = func(context.Context, domain.ID) (bool, error) { return true, nil }
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2."))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	extracted := rows[0].Title
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{Title: &extracted})); err != nil {
		t.Fatal(err)
	}
	if ev := l.cal.events[0]; ev.Title != "Court date" || ev.Location != "Courtroom 2" {
		t.Fatalf("the extracted title reached the calendar: %+v", ev)
	}
}

// A clock found only in a firm-only attachment fills in the setting's time, also when
// the production file check marks the attachment restricted.
func TestFirmOnlyAttachmentClockWithFileCheck(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(178), tid(179)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	l.svc.d.Restricted = func(_ context.Context, id domain.ID) (bool, error) { return id == attach, nil }
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "Status conference is set for March 3, 2026.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, "Status conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	if len(rows) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, seen(rows[0], Edits{})); err != nil {
		t.Fatal(err)
	}
	if ev := l.cal.events[0]; ev.AllDay {
		t.Fatalf("the firm-only clock was dropped: %+v", ev)
	}
}
