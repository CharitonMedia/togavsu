package courtcal

import (
	"context"
	"errors"
	"strings"
	"testing"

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
	if _, err := l.svc.Accept(l.ctx, l.attorney, got.ID, Edits{}); err != nil {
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
	accepted, err := l.svc.Accept(l.ctx, l.attorney, rows[0].ID, Edits{})
	if err != nil {
		t.Fatal(err)
	}
	if accepted.Status != StatusAccepted {
		t.Fatal(accepted.Status)
	}
	ev := l.cal.events[0]
	if ev.Title != "Court date" || ev.Location != "" || strings.Contains(ev.Notes, "privileged") || strings.Contains(ev.Notes, "Courtroom") {
		t.Fatalf("calendar kept attorney-only text: %+v", ev)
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
	l.svc.d.Matter = func(context.Context, domain.ID) (string, domain.ID, error) {
		return "", "", errors.New("matter lookup failed")
	}
	if _, err := l.svc.Get(l.ctx, l.attorney, rows[0].ID); err == nil {
		t.Fatal("an unverified matter still opened the proposal")
	}
	l.svc.d.Matter = nil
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

func TestMissingDatesStayVisible(t *testing.T) {
	l := newLab(t)
	file := tid(47)
	other := tid(48)
	l.permit(l.attorney, file)
	l.permit(l.attorney, other)
	l.svc.d.Model = errModel{}
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "This order discusses procedure and names no calendar day."))
	if err != nil || len(rows) != 1 || rows[0].ID.IsZero() || rows[0].Resolution != ResMissing {
		t.Fatalf("missing dates: %v %+v", err, rows)
	}
	more, err := l.svc.Ingest(l.ctx, l.src(other, ""))
	if err != nil || len(more) != 1 || more[0].ID.IsZero() || more[0].ID == rows[0].ID {
		t.Fatalf("second missing notice: %v %+v", err, more)
	}
}

type errModel struct{}

func (errModel) Extract(context.Context, string) ([]Candidate, error) {
	return nil, errors.New("model unavailable")
}
