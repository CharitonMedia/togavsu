package files_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
)

var (
	errSyntheticReply    = errors.New("synthetic: the commit reply was lost")
	errSyntheticLookup   = errors.New("synthetic: the reconciliation lookup failed")
	errSyntheticRollback = errors.New("synthetic: the import rolled back")
)

// loseOneCommitReply makes the next commit that create reaches report an error
// although PostgreSQL committed it. Later commits are unchanged.
func loseOneCommitReply(t *testing.T) *bool {
	t.Helper()
	lost := new(bool)
	files.SetCommitReplyFault(func(err error) error {
		if err == nil && !*lost {
			*lost = true
			return errSyntheticReply
		}
		return err
	})
	t.Cleanup(func() { files.SetCommitReplyFault(nil) })
	return lost
}

func localObjects(t *testing.T, w *world) int {
	t.Helper()
	return len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local")))
}

func arrivalNotices(w *world, since int) []files.VersionCreated {
	return w.env.NotifiedVersions()[since:]
}

func assertOneArrival(t *testing.T, w *world, since int, got portabledocumentcommit.Result) {
	t.Helper()
	notices := arrivalNotices(w, since)
	if len(notices) != 1 {
		t.Fatalf("arrival notices %d, want 1: %+v", len(notices), notices)
	}
	n := notices[0]
	if n.FileID != got.FileID || n.VersionID != got.VersionID || n.MatterID != w.env.OpenMatter() || n.Number != 1 || n.How != "upload" || n.Source != "importer" || n.Library {
		t.Fatalf("arrival notice %+v for %+v", n, got)
	}
}

// The approved commit is a new arrival: the normal after-commit subscriber
// (Doc Tender) runs once. A replay does not notify again, and the file still
// replays after Doc Tender renames it, with the original and provenance intact.
func TestCommitNotifiesArrivalOnce(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	before := w.env.Notified()
	first, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || first.Repeated {
		t.Fatalf("commit %+v %v", first, err)
	}
	assertCommittedOriginal(t, w, first)
	assertOneArrival(t, w, before, first)

	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
		t.Fatalf("replay %+v %v", again, err)
	}
	if w.env.Notified() != before+1 {
		t.Fatalf("replay notified again: %d", w.env.Notified()-before)
	}

	// Doc Tender's arrival processing may publish a better name.
	if _, err := w.env.Service().ApplyTender(ctx, w.admin, first.FileID, files.TenderUpdate{Name: "Renamed by Doc Tender.pdf"}); err != nil {
		t.Fatal(err)
	}
	var current, arrived string
	if err := w.pool.QueryRowContext(ctx, `SELECT name, arrived_name FROM files WHERE id = $1`, string(first.FileID)).Scan(&current, &arrived); err != nil {
		t.Fatal(err)
	}
	if current == displayName || arrived != displayName {
		t.Fatalf("rename did not apply: name=%s arrived=%s", current, arrived)
	}
	renamed, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !renamed.Repeated || renamed.FileID != first.FileID || renamed.VersionID != first.VersionID {
		t.Fatalf("replay after rename %+v %v", renamed, err)
	}
	if w.env.Notified() != before+1 {
		t.Fatal("replay after rename notified again")
	}
	if committedVersion(t, w, w.admin, first.FileID, first.VersionID) != originalBody {
		t.Fatal("the stored original changed")
	}
	var provName, provSHA string
	if err := w.pool.QueryRowContext(ctx, `SELECT display_name, sha256 FROM portable_document_provenance WHERE file_id = $1`, string(first.FileID)).Scan(&provName, &provSHA); err != nil {
		t.Fatal(err)
	}
	if provName != displayName || provSHA != first.SHA256 {
		t.Fatalf("provenance changed: %s %s", provName, provSHA)
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
		t.Fatal("replay wrote another file or provenance row")
	}
}

// A rollback deletes the stored bytes and sends no arrival notice. The next
// successful commit notifies exactly once.
func TestCommitRollbackDeletesBytesWithoutNotice(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	before := w.env.Notified()
	objects := localObjects(t, w)
	files.SetPortableImportFault(func() error { return errSyntheticRollback })
	t.Cleanup(func() { files.SetPortableImportFault(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, errSyntheticRollback) {
		t.Fatalf("rollback: %v", err)
	}
	assertNoFile(t, w)
	if localObjects(t, w) != objects {
		t.Fatal("a confirmed rollback left stored bytes")
	}
	if w.env.Notified() != before {
		t.Fatal("a rollback sent an arrival notice")
	}
	files.SetPortableImportFault(nil)
	got, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || got.Repeated {
		t.Fatalf("commit after rollback %+v %v", got, err)
	}
	assertCommittedOriginal(t, w, got)
	assertOneArrival(t, w, before, got)
}

// PostgreSQL committed but the reply was lost. The exact version and location
// are found, so the bytes stay, the commit is reported as written, and the
// arrival notice runs once. A replay then reads the intact original.
func TestCommitLostReplyAfterDurableCommitKeepsOriginal(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	before := w.env.Notified()
	objects := localObjects(t, w)
	lost := loseOneCommitReply(t)
	first, err := w.commit.Commit(ctx, w.admin, req)
	if !*lost {
		t.Fatal("the commit reply fault did not run")
	}
	if err != nil || first.Repeated {
		t.Fatalf("durable commit with a lost reply %+v %v", first, err)
	}
	assertCommittedOriginal(t, w, first)
	if localObjects(t, w) != objects+1 {
		t.Fatal("a durable commit lost its stored bytes")
	}
	assertOneArrival(t, w, before, first)

	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
		t.Fatalf("replay %+v %v", again, err)
	}
	if committedVersion(t, w, w.admin, again.FileID, again.VersionID) != originalBody {
		t.Fatal("replay read different bytes")
	}
	if w.env.Notified() != before+1 || localObjects(t, w) != objects+1 {
		t.Fatal("replay notified again or stored more bytes")
	}
}

// The reply was lost and the lookup cannot decide. The bytes stay and the call
// fails without a notice. The commit had landed, so a retry replays the intact
// original instead of finding provenance with no object.
func TestCommitUnknownOutcomeRetainsBytes(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	before := w.env.Notified()
	objects := localObjects(t, w)
	alerts, err := w.env.Service().Alerts(ctx, w.admin)
	if err != nil {
		t.Fatal(err)
	}
	lost := loseOneCommitReply(t)
	files.SetReconcileFault(func() error { return errSyntheticLookup })
	t.Cleanup(func() { files.SetReconcileFault(nil) })
	_, err = w.commit.Commit(ctx, w.admin, req)
	if !*lost || !errors.Is(err, errSyntheticReply) || !errors.Is(err, files.ErrCommitUnknown) {
		t.Fatalf("unknown outcome: lost=%t %v", *lost, err)
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
		t.Fatal("the synthetic lost reply did not follow a durable commit")
	}
	if localObjects(t, w) != objects+1 {
		t.Fatal("an unknown commit outcome deleted the stored bytes")
	}
	if w.env.Notified() != before {
		t.Fatal("an unconfirmed commit sent an arrival notice")
	}
	files.SetReconcileFault(nil)

	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated {
		t.Fatalf("replay after an unknown outcome %+v %v", again, err)
	}
	assertCommittedOriginal(t, w, again)
	if localObjects(t, w) != objects+1 || w.env.Notified() != before {
		t.Fatal("replay stored more bytes or notified")
	}
	after, err := w.env.Service().Alerts(ctx, w.admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(alerts) {
		t.Fatalf("intact replay raised a storage alert: %+v", after)
	}
}

// A callback-bearing or notifying import inside an enclosing transaction on
// the same pool is refused before it reads bytes, takes a lock, or raises an
// alert, even with a one-connection pool and a missing or corrupt original.
// The same import that owns its transaction holds its alert until it ends.
func TestPortableImportOwnsItsTransaction(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		hurt func(t *testing.T, root string, object domain.ID)
	}{
		{name: "missing", hurt: removeStoredObject},
		{name: "corrupt", hurt: corruptStoredObject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			first, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil {
				t.Fatal(err)
			}
			tc.hurt(t, w.env.Root(), first.VersionID)
			svc := w.env.Service()
			w.pool.SetMaxOpenConns(1)
			t.Cleanup(func() { w.pool.SetMaxOpenConns(0) })
			limited, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			started := time.Now()
			err = audit.WithTx(limited, w.pool, func(ctx context.Context) error {
				if _, err := svc.ImportPortableOriginal(ctx, w.admin, w.replayOriginal(w.admin), nil); !errors.Is(err, files.ErrPortableTransaction) {
					t.Errorf("callback inside an enclosing transaction: %v", err)
				}
				notify := w.replayOriginal(w.admin)
				notify.BeforeCommit = nil
				notify.NotifyArrival = true
				if _, err := svc.ImportPortableOriginal(ctx, w.admin, notify, nil); !errors.Is(err, files.ErrPortableTransaction) {
					t.Errorf("notice inside an enclosing transaction: %v", err)
				}
				return nil
			})
			if err != nil || time.Since(started) > 4*time.Second {
				t.Fatalf("enclosing transaction stalled or failed: %v after %s", err, time.Since(started))
			}
			alerts, err := svc.Alerts(ctx, w.admin)
			if err != nil {
				t.Fatal(err)
			}
			if len(alerts) != 0 {
				t.Fatalf("a refused import raised an alert: %+v", alerts)
			}
			batch, finish := files.AfterCommit(ctx)
			if _, err := svc.ImportPortableOriginal(batch, w.admin, w.replayOriginal(w.admin), nil); !errors.Is(err, files.ErrPortableTransaction) {
				t.Errorf("callback inside an AfterCommit batch: %v", err)
			}
			finish(nil)

			// Owning its transaction, the import finishes on one connection and
			// sends the held alert after the lock is released.
			owned, cancelOwned := context.WithTimeout(ctx, 5*time.Second)
			defer cancelOwned()
			started = time.Now()
			_, err = svc.ImportPortableOriginal(owned, w.admin, w.replayOriginal(w.admin), nil)
			if time.Since(started) > 4*time.Second || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("owned replay stalled: %v after %s", err, time.Since(started))
			}
			if !errors.Is(err, files.ErrPortableConflict) {
				t.Fatalf("owned replay: %v", err)
			}
			alerts, err = svc.Alerts(ctx, w.admin)
			if err != nil {
				t.Fatal(err)
			}
			if len(alerts) != 1 || alerts[0].FileID != first.FileID || alerts[0].ObjectID != first.VersionID {
				t.Fatalf("alerts %+v", alerts)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
				t.Fatal("a refused or failed replay wrote another file or provenance row")
			}
		})
	}
}

// An ordinary callback-free replay is unchanged: it may still run inside a
// caller's transaction and returns the stored original without a notice.
func TestPortableCallbackFreeReplayJoinsTransaction(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	first, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	notified := w.env.Notified()
	plain := w.replayOriginal(w.admin)
	plain.BeforeCommit = nil
	err = audit.WithTx(ctx, w.pool, func(ctx context.Context) error {
		got, err := w.env.Service().ImportPortableOriginal(ctx, w.admin, plain, nil)
		if err != nil {
			return err
		}
		if !got.Repeated || got.File.ID != first.FileID {
			t.Errorf("callback-free replay %+v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if w.env.Notified() != notified {
		t.Fatal("a callback-free replay notified")
	}
}

// The body finished and the context ended before COMMIT was sent. That is a
// certain rollback, not an unknown outcome: the stored bytes are deleted, no
// row or notice is left, and the same request then commits and notifies once.
func TestCommitCancelledBeforeCommitDeletesBytes(t *testing.T) {
	w := newWorld(t)
	req := w.approve(t)
	before := w.env.Notified()
	objects := localObjects(t, w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fired := false
	files.SetCommitBoundaryFault(func() {
		fired = true
		cancel()
	})
	t.Cleanup(func() { files.SetCommitBoundaryFault(nil) })
	_, err := w.commit.Commit(ctx, w.admin, req)
	files.SetCommitBoundaryFault(nil)
	if !fired || !errors.Is(err, context.Canceled) || errors.Is(err, files.ErrCommitUnknown) {
		t.Fatalf("cancelled before COMMIT: fired=%t %v", fired, err)
	}
	assertNoFile(t, w)
	if localObjects(t, w) != objects {
		t.Fatal("a rollback before COMMIT left stored bytes")
	}
	if w.env.Notified() != before {
		t.Fatal("a rollback before COMMIT sent an arrival notice")
	}

	got, err := w.commit.Commit(context.Background(), w.admin, req)
	if err != nil || got.Repeated {
		t.Fatalf("commit after the cancelled attempt %+v %v", got, err)
	}
	assertCommittedOriginal(t, w, got)
	assertOneArrival(t, w, before, got)
	if localObjects(t, w) != objects+1 {
		t.Fatal("the committed original is not the only stored object")
	}
}

// sweeper is Doc Tender with only what Sweep reads: the pool and the file
// service. The model, settings, matter, and wall readers are never called by
// Sweep or Enqueue, so they are left empty and would panic if used.
func sweeper(t *testing.T, w *world) *doctender.Service {
	t.Helper()
	svc, err := doctender.New(doctender.Deps{
		Pool: w.pool, Files: w.env.Service(),
		Settings: struct{ doctender.Settings }{}, Models: struct{ doctender.Models }{},
		Matters: struct{ doctender.Matters }{}, Walls: struct{ domain.WallReader }{},
		System: domain.Principal{UserID: domain.SystemUserID, Source: domain.SourceSystem}, Worker: "sweep-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// The commit reply is lost and the reconciliation lookup fails, although
// PostgreSQL committed. The file is saved first and nothing about Doc Tender
// happens inside or before that save. No after-commit notice is sent, and an
// intact authorized replay sends none either. Doc Tender's existing nightly
// Sweep then finds the durably imported original and queues it once, for that
// exact version. Further sweeps and replays add no job. This is the approved
// recovery for a lost notice, not a queue inside the save.
func TestCommitUnknownOutcomeIsQueuedByDocTenderSweep(t *testing.T) {
	ctx := context.Background()
	migrations, err := doctender.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, migrations...)
	dt := sweeper(t, w)
	req := w.approve(t)
	before := w.env.Notified()
	objects := localObjects(t, w)
	jobs := func() int {
		return count(t, w.pool, `SELECT count(*) FROM doc_tender_jobs`)
	}
	if n, err := dt.Sweep(ctx); err != nil || n != 0 {
		t.Fatalf("sweep before the import: %d %v", n, err)
	}

	// Inside the import transaction, before COMMIT, nothing has been queued or
	// notified.
	inside := false
	files.SetPortableImportFault(func() error {
		inside = true
		if n := jobs(); n != 0 {
			return fmt.Errorf("%d Doc Tender jobs before the save committed", n)
		}
		if w.env.Notified() != before {
			return errors.New("an arrival notice ran before the save committed")
		}
		return nil
	})
	t.Cleanup(func() { files.SetPortableImportFault(nil) })
	lost := loseOneCommitReply(t)
	files.SetReconcileFault(func() error { return errSyntheticLookup })
	t.Cleanup(func() { files.SetReconcileFault(nil) })
	_, err = w.commit.Commit(ctx, w.admin, req)
	files.SetReconcileFault(nil)
	files.SetPortableImportFault(nil)
	if !inside || !*lost || !errors.Is(err, files.ErrCommitUnknown) {
		t.Fatalf("unknown outcome: inside=%t lost=%t %v", inside, *lost, err)
	}
	var fileID, versionID string
	if err := w.pool.QueryRowContext(ctx, `SELECT f.id, f.current_version_id FROM files AS f
		JOIN portable_document_provenance AS p ON p.file_id = f.id`).Scan(&fileID, &versionID); err != nil {
		t.Fatalf("the synthetic lost reply did not follow a durable commit: %v", err)
	}
	if localObjects(t, w) != objects+1 {
		t.Fatal("an unknown commit outcome deleted the stored bytes")
	}
	if w.env.Notified() != before || jobs() != 0 {
		t.Fatal("an unconfirmed commit notified or queued Doc Tender")
	}

	// An authorized replay reads the intact original and still sends nothing.
	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || string(again.FileID) != fileID || string(again.VersionID) != versionID {
		t.Fatalf("replay after an unknown outcome %+v %v", again, err)
	}
	assertCommittedOriginal(t, w, again)
	if w.env.Notified() != before || jobs() != 0 {
		t.Fatal("the replay notified or queued Doc Tender")
	}

	// The nightly sweep queues the saved original once.
	if n, err := dt.Sweep(ctx); err != nil || n != 1 {
		t.Fatalf("sweep after the lost notice: %d %v", n, err)
	}
	var jobFile, jobMatter, reason, status string
	if err := w.pool.QueryRowContext(ctx, `SELECT file_id, matter_id, reason, status FROM doc_tender_jobs WHERE file_version_id = $1 AND kind = 'file'`,
		versionID).Scan(&jobFile, &jobMatter, &reason, &status); err != nil {
		t.Fatalf("the sweep did not queue the saved original: %v", err)
	}
	if jobFile != fileID || jobMatter != string(w.env.OpenMatter()) || reason != "sweep" || status != doctender.StatusQueued {
		t.Fatalf("swept job file=%s matter=%s reason=%s status=%s", jobFile, jobMatter, reason, status)
	}

	// Replays and later sweeps add nothing.
	if again, err := w.commit.Commit(ctx, w.admin, req); err != nil || !again.Repeated {
		t.Fatalf("replay after the sweep %+v %v", again, err)
	}
	if n, err := dt.Sweep(ctx); err != nil || n != 0 {
		t.Fatalf("second sweep: %d %v", n, err)
	}
	if jobs() != 1 || w.env.Notified() != before {
		t.Fatalf("duplicates after replay and sweep: %d jobs, %d notices", jobs(), w.env.Notified()-before)
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 ||
		localObjects(t, w) != objects+1 {
		t.Fatal("replays wrote another file, provenance row, or object")
	}
}
