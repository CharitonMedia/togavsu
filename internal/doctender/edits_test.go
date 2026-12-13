package doctender

import (
	"bytes"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/files"
)

// PRD 8.21 "Edits": an edited file waits until it has sat unchanged for
// doctender.edit_settle, is read again, keeps its name and category, and gets a new
// summary only when its text changed by more than a tenth.
func TestAnEditKeepsTheNameAndCategory(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	first := e.get(e.attorney, f.ID)
	firstRes, err := e.svc.FileResult(e.ctx, e.attorney, f.ID)
	if err != nil || first.CategoryID == nil || first.Name == "motion.txt" {
		t.Fatalf("setup: %q %v %v", first.Name, first.CategoryID, err)
	}
	e.ai.set(func(fa *fakeAI) {
		fa.label["MOTION TO WITHDRAW"] = Label{WhatItIs: "something else entirely", WhatItIsConfidence: 0.99, Summary: "A rewritten motion."}
		fa.category["MOTION TO WITHDRAW"] = map[string]string{"*": "reference"}
	})
	save := func(body string) {
		t.Helper()
		if _, err := e.files.SaveVersion(e.ctx, e.staff, f.ID, strings.NewReader(body), int64(len(body)), files.SaveOptions{How: "editor"}); err != nil {
			t.Fatal(err)
		}
	}
	// A small edit, saved twice inside the wait: one job, read after the last save,
	// with no model call for a new summary.
	small := motion + "\n"
	save(small)
	e.clock.advance(minuteUnit)
	save(small + " ")
	e.drain()
	if n := e.editJobs(f.ID); n != 1 {
		t.Fatalf("%d edit jobs, want the second save to replace the first", n)
	}
	if j := e.jobFor(f.ID); j.Status != StatusQueued || j.Reason != reasonEdit {
		t.Fatalf("edit job %s/%s before the file settled", j.Status, j.Reason)
	}
	labels := e.ai.callCount("labeling")
	e.clock.advance(2*minuteUnit + secondUnit)
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished {
		t.Fatalf("edit job %s (%s)", j.Status, j.LastError)
	}
	if n := e.ai.callCount("labeling"); n != labels {
		t.Fatalf("a small edit called the labeling model %d times", n-labels)
	}
	res, err := e.svc.FileResult(e.ctx, e.attorney, f.ID)
	if err != nil || res.Summary != firstRes.Summary {
		t.Fatalf("small edit summary %v, want %v (%v)", res.Summary, firstRes.Summary, err)
	}
	// A large edit gets a new summary, and still no new name or category.
	save("MOTION TO WITHDRAW\nCompletely new grounds are set out here at length, with new facts, new dates and new requests to the court.\n")
	e.clock.advance(2*minuteUnit + secondUnit)
	e.drain()
	res, err = e.svc.FileResult(e.ctx, e.attorney, f.ID)
	if err != nil || res.Summary != "A rewritten motion." {
		t.Fatalf("large edit summary %v (%v)", res.Summary, err)
	}
	got := e.get(e.attorney, f.ID)
	if got.Name != first.Name || got.CategoryID == nil || *got.CategoryID != *first.CategoryID {
		t.Fatalf("an edit renamed or re-filed the file: %q %v", got.Name, got.CategoryID)
	}
	if ex := e.openExceptions(f.ID); len(ex) != 0 {
		t.Fatalf("an edit opened review items: %+v", ex)
	}
}

func (e *env) editJobs(file interface{ String() string }) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM doc_tender_jobs WHERE file_id = $1 AND reason = $2`, file.String(), reasonEdit).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestTextChange(t *testing.T) {
	if c := textChange("a b c d e f g h i j", "a b c d e f g h i x"); c != 0.1 {
		t.Fatalf("one word in ten %v", c)
	}
	if c := textChange("", ""); c != 0 {
		t.Fatalf("empty %v", c)
	}
	if got := markdownBody("---\nsource: a.txt\n---\n\nBody text"); got != "Body text" {
		t.Fatalf("body %q", got)
	}
}

// A small edit to a recording keeps its summary, and its transcript PDF still follows
// the new version.
func TestASmallRecordingEditRefreshesItsTranscript(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "call.wav", "audio/wav", toneWAV(onFor(4)))
	e.drain()
	docs := e.derivedOf(e.get(e.attorney, f.ID))
	if docs[roleTranscript].ID == "" {
		t.Fatalf("setup: derived %v", docs)
	}
	before := e.versionCount(docs[roleTranscript])
	longer := toneWAV(onFor(6))
	if _, err := e.files.SaveVersion(e.ctx, e.staff, f.ID, bytes.NewReader(longer), int64(len(longer)), files.SaveOptions{How: "upload"}); err != nil {
		t.Fatal(err)
	}
	e.clock.advance(2*minuteUnit + secondUnit)
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished || j.Reason != reasonEdit {
		t.Fatalf("edit job %s/%s (%s)", j.Status, j.Reason, j.LastError)
	}
	after := e.derivedOf(e.get(e.attorney, f.ID))
	if after[roleTranscript].ID != docs[roleTranscript].ID {
		t.Fatalf("a second transcript was made: %v", after)
	}
	if n := e.versionCount(after[roleTranscript]); n != before+1 {
		t.Fatalf("transcript has %d versions after the edit, was %d", n, before)
	}
}
