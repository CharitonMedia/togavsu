package doctender

import (
	"testing"
	"time"
)

// PRD 8.21: files already in the system when Doc Tender is installed are not swept;
// they wait for a person to press Process with Doc Tender. Files that arrive after
// install are swept as before.
func TestSweepSkipsFilesFromBeforeInstall(t *testing.T) {
	e := newEnv(t)
	old := e.upload(e.staff, e.open, "old.txt", "text/plain", []byte(motion))
	if _, err := e.pool.ExecContext(e.ctx, `DELETE FROM doc_tender_jobs WHERE file_id = $1`, string(old.ID)); err != nil {
		t.Fatal(err)
	}
	// Install happens now: the cutoff is the newest file's creation time.
	if _, err := e.pool.ExecContext(e.ctx, `INSERT INTO doc_tender_mail (kind, sent_at, sent_on)
SELECT 'installed', COALESCE(MAX(created_at), 0), '' FROM files
ON CONFLICT (kind) DO UPDATE SET sent_at = excluded.sent_at`); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.Sweep(e.ctx); err != nil || n != 0 {
		t.Fatalf("sweep queued %d files from before install (%v)", n, err)
	}
	v, err := e.svc.Tender(e.ctx, e.admin, old.ID)
	if err != nil || v.Action != ActionProcess {
		t.Fatalf("pre-install file: %+v (%v)", v, err)
	}
	if _, err := e.svc.RunFile(e.ctx, e.admin, old.ID, ActionProcess); err != nil {
		t.Fatalf("process: %v", err)
	}
	e.drain()
	if j := e.jobFor(old.ID); j.Status != StatusPublished {
		t.Fatalf("after process: %s %s", j.Status, j.LastError)
	}

	// A file that arrives after install and loses its job is still swept.
	e.clock.advance(time.Minute)
	fresh := e.upload(e.staff, e.open, "fresh.txt", "text/plain", []byte(motion))
	if _, err := e.pool.ExecContext(e.ctx, `DELETE FROM doc_tender_jobs WHERE file_id = $1`, string(fresh.ID)); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.Sweep(e.ctx); err != nil || n != 1 {
		t.Fatalf("sweep queued %d new files (%v)", n, err)
	}
	if j := e.jobFor(fresh.ID); j.Reason != reasonSweep {
		t.Fatalf("reason %s", j.Reason)
	}
}
