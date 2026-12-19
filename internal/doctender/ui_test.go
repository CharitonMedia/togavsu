package doctender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// A file's summary is the newest result's, read as the caller: a wall, a role and
// attorney-only hide it exactly as they hide the file. Attorney-only means firm only,
// so staff read it like an attorney; a client and an accountant read none.
func TestSummariesFollowFileAccess(t *testing.T) {
	e := newEnv(t)
	e.ai.set(func(f *fakeAI) {
		f.label["SUMMARY PROBE"] = Label{WhatItIs: "letter", WhatItIsConfidence: 0.97, DocDateConfidence: 0.96, Summary: "First summary."}
	})
	open := e.upload(e.staff, e.open, "probe.txt", "text/plain", []byte("SUMMARY PROBE\n"))
	walled := e.upload(e.staff, e.walled, "sealed.txt", "text/plain", []byte(motion))
	body := []byte(motion)
	ao, err := e.files.Create(e.ctx, e.attorney, files.NewFile{Name: "plea.txt", MatterID: e.open, MediaType: "text/plain", Source: "upload", AttorneyOnly: true},
		bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	e.drain()
	unprocessed := e.upload(e.staff, e.open, "later.txt", "text/plain", []byte(motion))

	ids := []domain.ID{open.ID, walled.ID, ao.ID, unprocessed.ID, "not-a-uuid", open.ID}
	got := func(p domain.Principal) map[domain.ID]string {
		t.Helper()
		rows, err := e.svc.Summaries(e.ctx, p, ids)
		if err != nil {
			t.Fatal(err)
		}
		out := map[domain.ID]string{}
		for _, r := range rows {
			if _, dup := out[r.FileID]; dup {
				t.Fatalf("file %s twice", r.FileID)
			}
			out[r.FileID] = r.Summary
		}
		return out
	}
	// The attorney is inside the wall and may read attorney-only files.
	if s := got(e.attorney); len(s) != 3 || s[open.ID] != "First summary." || s[walled.ID] == "" || s[ao.ID] == "" {
		t.Fatalf("attorney summaries %v", s)
	}
	// Outside the wall: the walled file is left out.
	if s := got(e.outsider); len(s) != 2 || s[walled.ID] != "" {
		t.Fatalf("outsider summaries %v", s)
	}
	// Staff inside the wall read the attorney-only file's summary too.
	if s := got(e.staff); len(s) != 3 || s[open.ID] != "First summary." || s[ao.ID] == "" || s[walled.ID] == "" {
		t.Fatalf("staff summaries %v", s)
	}
	client := domain.Principal{UserID: e.staff.UserID, Roles: []domain.Role{domain.RoleClient}, Source: domain.SourceUI}
	if s := got(client); len(s) != 0 {
		t.Fatalf("a client read summaries %v", s)
	}
	if s := got(e.accountant); len(s) != 0 {
		t.Fatalf("an accountant read summaries %v", s)
	}
	// The newest result wins after a reprocess.
	e.ai.set(func(f *fakeAI) {
		f.label["SUMMARY PROBE"] = Label{WhatItIs: "letter", WhatItIsConfidence: 0.97, DocDateConfidence: 0.96, Summary: "Second summary."}
	})
	if _, err := e.svc.Reprocess(e.ctx, e.attorney, open.ID); err != nil {
		t.Fatal(err)
	}
	e.drain()
	if s := got(e.staff); s[open.ID] != "Second summary." {
		t.Fatalf("after reprocess %q", s[open.ID])
	}
	// More ids than api.max_page_size is refused, not cut short.
	e.set("api.max_page_size", "2")
	if _, err := e.svc.Summaries(e.ctx, e.staff, ids); !isCode(err, domain.CodeValidation) {
		t.Fatalf("over the cap: %v", err)
	}
	e.set("api.max_page_size", "200")

	// The agent endpoint takes repeated or comma-separated ids.
	h := e.handler(t)
	res := e.call(h, e.staff, "GET", "/api/v1/doc-tender/summaries?file_id="+string(open.ID)+","+string(ao.ID)+"&file_id="+string(walled.ID), "")
	if res.Code != http.StatusOK {
		t.Fatalf("summaries %d %s", res.Code, res.Body)
	}
	var out struct {
		Data []FileSummary `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 3 || out.Data[0].FileID != open.ID || out.Data[1].FileID != ao.ID || out.Data[2].FileID != walled.ID {
		t.Fatalf("endpoint rows %+v", out.Data)
	}
	if res := e.call(h, domain.Principal{UserID: "nobody"}, "GET", "/api/v1/doc-tender/summaries?file_id="+string(open.ID), ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", res.Code)
	}
}

// flakyMail fails while down is set, and counts the tries.
type flakyMail struct {
	*mailbox
	mu    sync.Mutex
	down  bool
	tries int
}

func (f *flakyMail) fail(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

func (f *flakyMail) MailAdmins(ctx context.Context, subject, body string) error {
	f.mu.Lock()
	f.tries++
	down := f.down
	f.mu.Unlock()
	if down {
		return errors.New("smtp: connection refused")
	}
	return f.mailbox.MailAdmins(ctx, subject, body)
}

func (e *env) notices() []string {
	var out []string
	for _, m := range e.mail.all() {
		if strings.Contains(m, "need attention") || strings.Contains(m, "needs attention") {
			out = append(out, m)
		}
	}
	return out
}

// The needs-attention notice goes out once a day after doctender.daily_notice_time,
// lists open matters only, names walled files in full for the admins and by kind only
// for anyone else, retries an hour after a
// failed send, and sends nothing on a day with nothing open.
func TestDailyNoticeOnceADay(t *testing.T) {
	e := newEnv(t)
	e.set("doctender.daily_notice_time", "16:00") // the env's clock starts at 15:00 UTC
	flaky := &flakyMail{mailbox: e.mail}
	e.svc.d.Mail = flaky
	damaged := damagedPDF()
	e.upload(e.staff, e.open, "cut-off.pdf", "application/pdf", damaged)
	e.upload(e.staff, e.walled, "sealed-scan.pdf", "application/pdf", damaged)
	gone := e.upload(e.staff, e.other, "estate-scan.pdf", "application/pdf", damaged)
	e.drain()
	if len(e.openExceptions(gone.ID)) != 1 {
		t.Fatal("no open item on the matter that will close")
	}
	if n := len(e.notices()); n != 0 {
		t.Fatalf("%d notices before the notice time", n)
	}
	e.dir.setStatus(e.other, "closed")

	// A failed send is not marked done and waits an hour before the next try.
	flaky.fail(true)
	e.clock.advance(61 * minuteUnit)
	if err := e.svc.FlushExceptionMail(e.ctx); err == nil {
		t.Fatal("a failed send reported no error")
	}
	flaky.fail(false)
	e.clock.advance(30 * minuteUnit)
	if err := e.svc.FlushExceptionMail(e.ctx); err != nil || flaky.tries != 1 {
		t.Fatalf("retried before the hour was up: %v, %d tries", err, flaky.tries)
	}
	if msg, err := e.svc.NoticeAlert(e.ctx, e.admin); err != nil || msg != "" {
		t.Fatalf("banner after one failed try: %q %v", msg, err)
	}
	e.clock.advance(31 * minuteUnit)
	if err := e.svc.FlushExceptionMail(e.ctx); err != nil {
		t.Fatal(err)
	}
	got := e.notices()
	if len(got) != 1 {
		t.Fatalf("%d notices after the retry", len(got))
	}
	n := got[0]
	// The notice goes to the admins, and no wall keeps out a signed-in admin, so the
	// walled file is named in full.
	if !strings.HasPrefix(n, "admins|Doc Tender: 2 files need attention\n") || !strings.Contains(n, "Matter 2026-0001: cut-off.pdf") ||
		!strings.Contains(n, "Matter 2026-0002: sealed-scan.pdf") || !strings.Contains(n, "since 2026-11-10 15:00") {
		t.Fatalf("notice:\n%s", n)
	}
	for _, leak := range []string{"a file on a walled matter", "estate-scan", "2026-0003", "—"} {
		if strings.Contains(n, leak) {
			t.Fatalf("notice carries %q:\n%s", leak, n)
		}
	}
	// The copy for anyone else still names the walled file by kind only.
	if _, general, err := e.svc.DailyNotice(e.ctx, ""); err != nil || !strings.Contains(general, "\n- a file on a walled matter\n") || strings.Contains(general, "sealed-scan") {
		t.Fatalf("general notice: %v\n%s", err, general)
	}
	// Once a day: later passes the same day send nothing more.
	for i := 0; i < 3; i++ {
		e.clock.advance(2 * hourUnit)
		if err := e.svc.FlushExceptionMail(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.notices()) != 1 {
		t.Fatalf("%d notices on one day", len(e.notices()))
	}
	// The next day it goes out again while files still need attention.
	e.clock.advance(24 * hourUnit)
	if err := e.svc.FlushExceptionMail(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.notices()) != 2 {
		t.Fatalf("%d notices by the second day", len(e.notices()))
	}
	// A day with nothing open sends nothing, and still counts as done for the banner.
	if _, err := e.pool.ExecContext(e.ctx, `UPDATE doc_tender_exceptions SET status = 'resolved', resolution = 'dismissed' WHERE status = 'open'`); err != nil {
		t.Fatal(err)
	}
	e.clock.advance(24 * hourUnit)
	if err := e.svc.FlushExceptionMail(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.notices()) != 2 {
		t.Fatalf("a notice went out with nothing open")
	}
	if msg, _ := e.svc.NoticeAlert(e.ctx, e.admin); msg != "" {
		t.Fatalf("banner after a quiet day: %q", msg)
	}
}

// The home page banner: admins only, once the notice is more than 26 hours late.
func TestNoticeAlert(t *testing.T) {
	e := newEnv(t)
	if msg, err := e.svc.NoticeAlert(e.ctx, e.admin); err != nil || msg != "" {
		t.Fatalf("no jobs yet: %q %v", msg, err)
	}
	e.svc.d.Mail = nil // no mailer: the notice never goes out
	e.upload(e.staff, e.open, "cut-off.pdf", "application/pdf", damagedPDF())
	e.drain()
	e.clock.advance(25 * hourUnit)
	e.drain()
	if err := e.svc.FlushExceptionMail(e.ctx); err != nil {
		t.Fatal(err)
	}
	if msg, _ := e.svc.NoticeAlert(e.ctx, e.admin); msg != "" {
		t.Fatalf("banner at 25 hours: %q", msg)
	}
	e.clock.advance(2 * hourUnit)
	msg, err := e.svc.NoticeAlert(e.ctx, e.admin)
	if err != nil || msg != "The daily Doc Tender notice has not gone out in over 26 hours. Check the outgoing mail settings." {
		t.Fatalf("banner at 27 hours: %q %v", msg, err)
	}
	if msg, _ := e.svc.NoticeAlert(e.ctx, e.attorney); msg != "" {
		t.Fatalf("an attorney sees the admin banner: %q", msg)
	}
	e.set("doctender.enabled", "false")
	if msg, _ := e.svc.NoticeAlert(e.ctx, e.admin); msg != "" {
		t.Fatalf("banner with Doc Tender off: %q", msg)
	}
}

// The viewer's buttons: Process for a file Doc Tender never ran on, Re-run for a
// finished one, for admins, attorneys and staff, and never on a closed matter.
func TestViewerRunButtons(t *testing.T) {
	e := newEnv(t)
	done := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	never := e.upload(e.staff, e.open, "never.txt", "text/plain", []byte(motion))
	if _, err := e.pool.ExecContext(e.ctx, `DELETE FROM doc_tender_jobs WHERE file_id = $1`, string(never.ID)); err != nil {
		t.Fatal(err)
	}
	tender := func(p domain.Principal, f domain.ID) FileTender {
		t.Helper()
		v, err := e.svc.Tender(e.ctx, p, f)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := tender(e.attorney, done.ID); v.Action != ActionRerun || v.ActionLabel != "Re-run naming and category" {
		t.Fatalf("finished file: %+v", v)
	}
	if v := tender(e.admin, never.ID); v.Action != ActionProcess || v.ActionLabel != "Process with Doc Tender" {
		t.Fatalf("never-processed file: %+v", v)
	}
	if v := tender(e.staff, done.ID); v.Action != ActionRerun || v.ActionLabel != "Re-run naming and category" {
		t.Fatalf("staff button: %+v", v)
	}
	if v := tender(e.staff, never.ID); v.Action != ActionProcess {
		t.Fatalf("staff never-processed button: %+v", v)
	}
	if _, err := e.svc.RunFile(e.ctx, e.accountant, done.ID, ActionRerun); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("accountant ran it: %v", err)
	}
	staffRun := e.jobFor(done.ID)
	if _, err := e.svc.RunFile(e.ctx, e.staff, done.ID, ActionRerun); err != nil {
		t.Fatalf("staff could not re-run: %v", err)
	}
	if j := e.jobFor(done.ID); j.ID == staffRun.ID || j.Status != StatusQueued {
		t.Fatalf("staff re-run not queued: %+v", j)
	}
	e.drain()
	if _, err := e.svc.RunFile(e.ctx, e.attorney, done.ID, ActionProcess); !isCode(err, domain.CodeConflict) {
		t.Fatalf("stale action: %v", err)
	}
	if _, err := e.svc.RunFile(e.ctx, e.attorney, done.ID, "delete"); !isCode(err, domain.CodeValidation) {
		t.Fatalf("bad action: %v", err)
	}

	// The form: success goes back to the file page with a notice.
	h := e.handler(t)
	res := e.form(h, e.attorney, "/doc-tender/files/"+string(never.ID)+"/run", "action=process")
	if res.Code != http.StatusSeeOther || !strings.HasPrefix(res.Header().Get("Location"), "/files/"+string(never.ID)+"?notice=Doc+Tender+will+process") {
		t.Fatalf("process form %d %s", res.Code, res.Header().Get("Location"))
	}
	if j := e.jobFor(never.ID); j.Status != StatusQueued {
		t.Fatalf("not queued: %s", j.Status)
	}
	e.drain()
	if j := e.jobFor(never.ID); j.Status != StatusPublished {
		t.Fatalf("after process: %s %s", j.Status, j.LastError)
	}
	res = e.form(h, e.attorney, "/doc-tender/files/"+string(done.ID)+"/run", "action=rerun")
	if res.Code != http.StatusSeeOther || !strings.Contains(res.Header().Get("Location"), "notice=Doc+Tender+will+run+naming") {
		t.Fatalf("rerun form %d %s", res.Code, res.Header().Get("Location"))
	}
	e.drain()

	// A closed matter: no button, the form and the API both refuse, nothing is queued.
	e.dir.setStatus(e.open, "closed")
	if v := tender(e.attorney, done.ID); v.Action != "" || !v.Closed {
		t.Fatalf("closed matter: %+v", v)
	}
	before := e.jobFor(done.ID)
	res = e.form(h, e.attorney, "/doc-tender/files/"+string(done.ID)+"/run", "action=rerun")
	if res.Code != http.StatusSeeOther || !strings.Contains(res.Header().Get("Location"), "error=the+matter+is+closed") {
		t.Fatalf("closed form %d %s", res.Code, res.Header().Get("Location"))
	}
	if res := e.call(h, e.attorney, "POST", "/api/v1/files/"+string(done.ID)+"/doc-tender-reprocess", "{}"); res.Code != http.StatusConflict {
		t.Fatalf("reprocess API on a closed matter: %d %s", res.Code, res.Body)
	}
	if after := e.jobFor(done.ID); after.ID != before.ID {
		t.Fatal("a closed matter's file was queued")
	}
	// A walled file is not found for someone outside the wall.
	if _, err := e.svc.Tender(e.ctx, e.outsider, e.upload(e.staff, e.walled, "w.txt", "text/plain", []byte(motion)).ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("outsider read a walled file's state: %v", err)
	}
}

// Re-run naming and category keeps the file's reads: a scanned PDF's pages are not
// read again, only the label and category steps run, and the file is published again.
func TestRerunKeepsReads(t *testing.T) {
	e := newEnv(t)
	scan := e.upload(e.staff, e.open, "scan.pdf", "application/pdf", scannedPDF(t, 3))
	e.drain()
	first := e.jobFor(scan.ID)
	if first.Status != StatusPublished {
		t.Fatalf("first run %s %s", first.Status, first.LastError)
	}
	ocr := e.aiCalls("file_id = ? AND task = 'ocr'", string(scan.ID))
	labels := e.aiCalls("file_id = ? AND task = 'labeling'", string(scan.ID))
	if ocr == 0 || labels == 0 {
		t.Fatalf("first run made %d OCR and %d labeling calls", ocr, labels)
	}
	if _, err := e.svc.RunFile(e.ctx, e.attorney, scan.ID, ActionRerun); err != nil {
		t.Fatal(err)
	}
	e.drain()
	again := e.jobFor(scan.ID)
	if again.ID == first.ID || again.Status != StatusPublished || again.Reason != reasonRerun {
		t.Fatalf("re-run job %+v", again)
	}
	if got := e.aiCalls("file_id = ? AND task = 'ocr'", string(scan.ID)); got != ocr {
		t.Fatalf("re-run read the pages again: %d OCR calls, was %d", got, ocr)
	}
	if got := e.aiCalls("file_id = ? AND task = 'labeling'", string(scan.ID)); got <= labels {
		t.Fatalf("re-run did not label: %d labeling calls, was %d", got, labels)
	}
	pages := 0
	for _, u := range e.unitsFor(again.ID) {
		if strings.HasPrefix(u.Name, "page ") {
			pages++
		}
	}
	if pages != 3 {
		t.Fatalf("re-run job carries %d pages", pages)
	}
}

// Re-run naming and category decides again: a new name pattern and a new category pick
// replace Doc Tender's own earlier ones.
func TestRerunCanChangeNameAndCategory(t *testing.T) {
	e := newEnv(t)
	e.laya.answer("MOTION TO WITHDRAW", "court_filing", 0.99)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	first := e.get(e.attorney, f.ID)
	if first.CategoryID == nil || *first.CategoryID != "court_filing" {
		t.Fatalf("first category %v", first.CategoryID)
	}
	e.laya.answer("MOTION TO WITHDRAW", "correspondence", 0.99)
	e.set("doctender.naming_pattern", "<matter#>-<what-it-is>.<ext>")
	if _, err := e.svc.RunFile(e.ctx, e.attorney, f.ID, ActionRerun); err != nil {
		t.Fatal(err)
	}
	e.drain()
	got := e.get(e.attorney, f.ID)
	if got.CategoryID == nil || *got.CategoryID != "correspondence" {
		t.Fatalf("re-run kept category %v", got.CategoryID)
	}
	if got.Name == first.Name {
		t.Fatalf("re-run kept the name %q", got.Name)
	}
}

func TestRerunRoute(t *testing.T) {
	e := newEnv(t)
	h := e.handler(t)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	path := "/api/v1/files/" + string(f.ID) + "/doc-tender-rerun"
	if res := e.call(h, e.accountant, "POST", path, ""); res.Code != http.StatusForbidden {
		t.Fatalf("accountant re-ran: %d", res.Code)
	}
	if res := e.call(h, e.staff, "POST", path, ""); res.Code != http.StatusAccepted || !strings.Contains(res.Body.String(), `"queued"`) {
		t.Fatalf("staff re-run %d %s", res.Code, res.Body.String())
	}
	e.drain()
	res := e.call(h, e.attorney, "POST", path, "")
	if res.Code != http.StatusAccepted || !strings.Contains(res.Body.String(), `"queued"`) {
		t.Fatalf("attorney re-run %d %s", res.Code, res.Body.String())
	}
	if again := e.call(h, e.attorney, "POST", path, ""); again.Code != http.StatusConflict {
		t.Fatalf("second re-run while the first waits: %d %s", again.Code, again.Body.String())
	}
	e.drain()
	shut := e.upload(e.staff, e.closed, "late.txt", "text/plain", []byte("LETTER TO THE CLIENT\n"))
	if res := e.call(h, e.attorney, "POST", "/api/v1/files/"+string(shut.ID)+"/doc-tender-rerun", ""); res.Code == http.StatusAccepted {
		t.Fatalf("closed matter re-ran: %d", res.Code)
	}
}
