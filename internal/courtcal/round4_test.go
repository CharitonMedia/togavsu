package courtcal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func TestRevokedAttachmentTimeLeavesTheResponse(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(130), tid(131)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	if _, err := l.svc.Ingest(l.ctx, l.src(notice, "Status conference is set for March 3, 2026.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(attach, "Status conference is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	rows := mustQueue(t, l)
	delete(l.allow, string(l.attorney.UserID)+"/"+string(attach))
	got, err := l.svc.Get(l.ctx, l.attorney, rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	// The wall-clock timestamps can contain the same digits as the event time.
	payload := got
	payload.CreatedAt, payload.UpdatedAt = time.Time{}, time.Time{}
	raw, _ := json.Marshal(payload)
	if got.Time != "" || !got.TimeFrom.IsZero() || strings.Contains(string(raw), "9:00") || strings.Contains(got.Fingerprint, "9:00") {
		t.Fatalf("borrowed time still visible: %s", raw)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, got.ID, seen(got, Edits{})); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(l.cal.events[0].Notes, "9:00") || !l.cal.events[0].AllDay {
		t.Fatalf("calendar kept the hidden time: %+v", l.cal.events[0])
	}
}

func TestRescheduleMatchesTheOldClockNotTheNewOne(t *testing.T) {
	l := newLab(t)
	file := tid(132)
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
	other.ID = tid(133)
	other.Title = "Settlement conference"
	other.StartsAt = domain.UnixMicroUTC(other.Start().Add(5 * time.Hour))
	other.EndsAt = domain.UnixMicroUTC(other.End().Add(5 * time.Hour))
	l.cal.events = append(l.cal.events, other)
	next := l.src(file, "The hearing on March 3, 2026 at 9:00 AM is continued to April 2, 2026 at 2:00 PM.")
	next.VersionID = tid(134)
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
	if moved.TargetEventID != accepted.ResultEventID {
		t.Fatalf("reschedule target: %+v", proposed)
	}
	if _, err := l.svc.Accept(l.ctx, l.attorney, moved.ID, seen(moved, Edits{TargetEventID: &other.ID})); err == nil {
		t.Fatal("a 2 PM event was accepted as the 9 AM hearing")
	}
}

func TestRevisedOrderReplacesTheUnresolvedProposal(t *testing.T) {
	l := newLab(t)
	file := tid(135)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	next := l.src(file, "The hearing is set for April 2, 2026 at 2:00 PM.")
	next.VersionID = tid(136)
	l.version[file] = next.VersionID
	if _, err := l.svc.Ingest(l.ctx, next); err != nil {
		t.Fatal(err)
	}
	queue := mustQueue(t, l)
	if len(queue) != 1 || queue[0].ID != rows[0].ID || queue[0].Date != "2026-04-02" || queue[0].VersionID != next.VersionID {
		t.Fatalf("old version stayed in the queue: %+v", queue)
	}
	if _, err := l.svc.Decline(l.ctx, l.attorney, queue[0].ID, seen(queue[0], Edits{})); err != nil {
		t.Fatal(err)
	}
}

func TestMissingTextPlaceholderIsRetired(t *testing.T) {
	l := newLab(t)
	file := tid(137)
	l.permit(l.attorney, file)
	empty := l.src(file, "")
	empty.ExpectCourt = true
	missing, err := l.svc.Ingest(l.ctx, empty)
	if err != nil || len(missing) != 1 || missing[0].Resolution != ResMissing {
		t.Fatal(err, missing)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	got, err := l.store.Get(l.ctx, missing[0].ID)
	if err != nil || got.Status != StatusMerged {
		t.Fatalf("placeholder: %v %+v", err, got)
	}
}

func TestYearlessDateDoesNotConfirmAModelYear(t *testing.T) {
	if dateAppearsIn("2026-03-03", "The hearing is on March 3.", 2026) || dateAppearsIn("2027-03-03", "The hearing is on March 3.", 2026) {
		t.Fatal("a yearless month and day confirmed a year")
	}
	text := "The petition was filed on January 5, 2026. The hearing is set for 22 June 2027 at 9:00 AM."
	var june bool
	for _, c := range Extract(text, 2026) {
		if c.Date == "2027-06-22" && c.Kind != KindFiling {
			june = true
		}
	}
	if !june {
		t.Fatal("22 June 2027 was missed")
	}
}

func TestSecondRelativePhraseIsKept(t *testing.T) {
	l := newLab(t)
	if err := l.store.PutRule(l.ctx, Rule{Phrase: "within 21 days of the hearing", Anchor: "hearing", OffsetDays: 21, Title: "Response due", Active: true}); err != nil {
		t.Fatal(err)
	}
	file := tid(138)
	l.permit(l.attorney, file)
	text := "A hearing is set for March 3, 2026 at 9:00 AM. Response due within 21 days of the hearing on March 3, 2026. A brief is due within 21 days of the hearing."
	rows, err := l.svc.Ingest(l.ctx, l.src(file, text))
	if err != nil {
		t.Fatal(err)
	}
	calculated, relative := 0, 0
	for _, row := range rows {
		if row.Calculated {
			calculated++
		}
		if row.Kind == KindRelative {
			relative++
		}
	}
	if calculated != 1 || relative != 1 {
		t.Fatalf("calculated=%d relative=%d %+v", calculated, relative, rows)
	}
}

func TestFilingStampStillAsksTheModel(t *testing.T) {
	l := newLab(t)
	model := &countingModel{}
	l.svc.d.Model = model
	file := tid(141)
	l.permit(l.attorney, file)
	src := l.src(file, "The petition was filed on January 5, 2026. A hearing will be set.")
	src.ExpectCourt = true
	if _, err := l.svc.Ingest(l.ctx, src); err != nil {
		t.Fatal(err)
	}
	if model.calls != 1 {
		t.Fatalf("model calls = %d", model.calls)
	}
}

func TestLinkedMergeRetiresTheTimedFingerprintFirst(t *testing.T) {
	l := newLab(t)
	notice, attach := tid(142), tid(143)
	l.permit(l.attorney, notice)
	l.permit(l.attorney, attach)
	untimed := Proposal{
		ID: tid(144), FileID: notice, VersionID: tid(50), MatterID: tid(8),
		Kind: KindHearing, Title: "Status conference", Date: "2026-03-03", Status: StatusPending,
		Sources: []SourceRef{{FileID: notice, VersionID: tid(50)}},
	}
	untimed.Fingerprint = fingerprint(untimed)
	timed := Proposal{
		ID: tid(145), FileID: attach, VersionID: tid(50), MatterID: tid(8),
		Kind: KindHearing, Title: "Status conference", Date: "2026-03-03", Time: "9:00 AM", Status: StatusPending,
		Sources: []SourceRef{{FileID: attach, VersionID: tid(50)}},
	}
	timed.Fingerprint = fingerprint(timed)
	if _, _, err := l.store.Insert(l.ctx, untimed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.store.Insert(l.ctx, timed); err != nil {
		t.Fatal(err)
	}
	if err := l.svc.NoteLinked(l.ctx, notice, attach); err != nil {
		t.Fatal(err)
	}
	kept, err := l.store.Get(l.ctx, untimed.ID)
	if err != nil || kept.Time != "9:00 AM" || kept.Status == StatusMerged {
		t.Fatalf("winner: %v %+v", err, kept)
	}
	lost, err := l.store.Get(l.ctx, timed.ID)
	if err != nil || lost.Status != StatusMerged || lost.Fingerprint == timed.Fingerprint {
		t.Fatalf("loser still held the open fingerprint: %v %+v", err, lost)
	}
	accepted := timed
	accepted.ID = tid(146)
	accepted.FileID = tid(147)
	accepted.Status = StatusAccepted
	accepted.Fingerprint = "accepted-row"
	if _, _, err := l.store.Insert(l.ctx, accepted); err != nil {
		t.Fatal(err)
	}
	_, merged, err := l.store.Combine(l.ctx, untimed.ID, accepted.ID, func(_ context.Context, p Proposal) (Proposal, error) {
		t.Fatal("a decided row was rewritten")
		return p, nil
	})
	if err != nil || merged {
		t.Fatalf("decided row merged=%v err=%v", merged, err)
	}
}

func TestUploadWaitsForPublication(t *testing.T) {
	l := newLab(t)
	model := &countingModel{}
	l.svc.d.Model = model
	h, err := NewHandler(l.svc, func(*http.Request) (domain.Principal, error) { return l.attorney, nil })
	if err != nil {
		t.Fatal(err)
	}
	h.Save = func(context.Context, domain.Principal, domain.ID, string, string, []byte) (Source, error) {
		return l.src(tid(139), ""), nil
	}
	body := "--b\r\nContent-Disposition: form-data; name=\"csrf\"\r\n\r\ntok\r\n--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"order.html\"\r\nContent-Type: text/html\r\n\r\n<html>The hearing is set for March 3, 2026 at 9:00 AM.</html>\r\n--b--\r\n"
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/calendar/court-proposals/import", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	req.AddCookie(&http.Cookie{Name: practice.CSRFCookie, Value: "tok"})
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if model.calls != 0 || len(mustQueue(t, l)) != 0 {
		t.Fatalf("upload ingested before publication: calls=%d", model.calls)
	}
}
