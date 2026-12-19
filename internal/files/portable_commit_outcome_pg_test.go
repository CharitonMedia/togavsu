package files_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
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

func pendingArrivals(t *testing.T, w *world) (owed, delivered int) {
	t.Helper()
	owed = count(t, w.pool, `SELECT count(*) FROM portable_document_arrivals WHERE delivered_at = 0`)
	delivered = count(t, w.pool, `SELECT count(*) FROM portable_document_arrivals WHERE delivered_at > 0`)
	return owed, delivered
}

// The reply was lost and the lookup cannot decide. The bytes stay and the call
// fails as an unknown outcome without a notice. The commit had landed, so the
// arrival notice it owes is recorded. An unauthorized replay does not send it.
// Concurrent authorized retries replay the intact original and exactly one of
// them sends the notice; later retries send nothing.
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
	if !strings.Contains(err.Error(), "outcome is unknown") || strings.Contains(err.Error(), "was not stored") {
		t.Fatalf("unknown outcome reported as %q", err)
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
	if owed, delivered := pendingArrivals(t, w); owed != 1 || delivered != 0 {
		t.Fatalf("durable commit recorded arrivals owed=%d delivered=%d, want 1 owed", owed, delivered)
	}
	files.SetReconcileFault(nil)

	// A replay that fails its authorization sends nothing.
	refused := w.replayOriginal(w.env.Staff())
	refused.NotifyArrival = true
	if _, err := w.env.Service().ImportPortableOriginal(ctx, w.env.Staff(), refused, nil); err == nil {
		t.Fatal("an unauthorized replay succeeded")
	}
	if w.env.Notified() != before {
		t.Fatal("an unauthorized replay sent the arrival notice")
	}

	const retries = 4
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]portabledocumentcommit.Result, retries)
	errs := make([]error, retries)
	for i := 0; i < retries; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = w.commit.Commit(ctx, w.admin, req)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || !results[i].Repeated || results[i].FileID != results[0].FileID || results[i].VersionID != results[0].VersionID {
			t.Fatalf("retry %d after an unknown outcome %+v %v", i, results[i], errs[i])
		}
	}
	assertCommittedOriginal(t, w, results[0])
	assertOneArrival(t, w, before, results[0])
	if owed, delivered := pendingArrivals(t, w); owed != 0 || delivered != 1 {
		t.Fatalf("after delivery owed=%d delivered=%d", owed, delivered)
	}

	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != results[0].FileID {
		t.Fatalf("replay after delivery %+v %v", again, err)
	}
	if localObjects(t, w) != objects+1 || w.env.Notified() != before+1 {
		t.Fatal("replay stored more bytes or notified again")
	}
	if committedVersion(t, w, w.admin, again.FileID, again.VersionID) != originalBody {
		t.Fatal("the stored original changed")
	}
	after, err := w.env.Service().Alerts(ctx, w.admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(alerts) {
		t.Fatalf("intact replay raised a storage alert: %+v", after)
	}
}

// A notice another delivery is sending (its row is locked) is left to it, and
// the replay does not wait. When that delivery stops before marking it (its
// process ended, so its transaction rolled back), the next replay sends the
// notice once.
func TestCommitArrivalInterruptedDeliveryIsRecovered(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	before := w.env.Notified()
	lost := loseOneCommitReply(t)
	files.SetReconcileFault(func() error { return errSyntheticLookup })
	t.Cleanup(func() { files.SetReconcileFault(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, req); !*lost || !errors.Is(err, files.ErrCommitUnknown) {
		t.Fatalf("unknown outcome: %v", err)
	}
	files.SetReconcileFault(nil)

	// Another delivery holds the owed row.
	other, err := w.pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback() }()
	var held string
	if err := other.QueryRowContext(ctx, `SELECT version_id FROM portable_document_arrivals WHERE delivered_at = 0 FOR UPDATE`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	got, err := w.commit.Commit(limited, w.admin, req)
	if err != nil || !got.Repeated || string(got.VersionID) != held {
		t.Fatalf("replay during another delivery %+v %v", got, err)
	}
	if w.env.Notified() != before {
		t.Fatal("a replay sent a notice another delivery was sending")
	}

	// That delivery stops before marking it delivered.
	if err := other.Rollback(); err != nil {
		t.Fatal(err)
	}
	if owed, delivered := pendingArrivals(t, w); owed != 1 || delivered != 0 {
		t.Fatalf("after the stopped delivery owed=%d delivered=%d", owed, delivered)
	}
	got, err = w.commit.Commit(ctx, w.admin, req)
	if err != nil || !got.Repeated {
		t.Fatalf("replay after a stopped delivery %+v %v", got, err)
	}
	assertOneArrival(t, w, before, got)
	if _, err := w.commit.Commit(ctx, w.admin, req); err != nil || w.env.Notified() != before+1 {
		t.Fatalf("replay after recovery notified again: %v", err)
	}
}

// A context that ends after the transaction body finished and before COMMIT
// is a certain rollback, not an unknown outcome: the bytes are deleted and no
// file, provenance, arrival debt, or notice is left.
func TestPortableImportCancelledBeforeCommitDeletesBytes(t *testing.T) {
	w := newWorld(t)
	before := w.env.Notified()
	objects := localObjects(t, w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := w.replayOriginal(w.admin)
	in.NotifyArrival = true
	authorize := in.BeforeCommit
	in.BeforeCommit = func(ctx context.Context) error {
		if err := authorize(ctx); err != nil {
			return err
		}
		// The last step of the body succeeds and the request ends: WithTx
		// sees the cancellation before COMMIT.
		cancel()
		return nil
	}
	_, err := w.env.Service().ImportPortableOriginal(ctx, w.admin, in, strings.NewReader(originalBody))
	if !errors.Is(err, context.Canceled) || errors.Is(err, files.ErrCommitUnknown) {
		t.Fatalf("cancelled before commit: %v", err)
	}
	assertNoFile(t, w)
	if count(t, w.pool, `SELECT count(*) FROM portable_document_arrivals`) != 0 {
		t.Fatal("a rolled-back import left an arrival debt")
	}
	if localObjects(t, w) != objects {
		t.Fatal("a confirmed rollback left stored bytes")
	}
	if w.env.Notified() != before {
		t.Fatal("a rolled-back import sent an arrival notice")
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
