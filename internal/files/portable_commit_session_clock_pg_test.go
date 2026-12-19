package files_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
)

// A signed-in caller is authorized once, when its commit request starts, and
// that decision holds until the request returns. A session that passes its
// absolute or idle expiry while the request waits on the approver or folder
// row, or while it rechecks the staged original, or while a replay reads the
// stored original back, does not stop that request: it commits or replays as
// a live session would. The next request with that session is refused before
// anything is read.

// sessionClockCase is one caller lifetime. expired says whether two hours
// carry it past its absolute or idle expiry.
type sessionClockCase struct {
	name           string
	absolute, idle time.Duration
	expired        bool
}

var sessionClockCases = []sessionClockCase{
	{name: "absolute expiry passes mid-request", absolute: time.Hour, idle: 8 * time.Hour, expired: true},
	{name: "idle expiry passes mid-request", absolute: 8 * time.Hour, idle: time.Hour, expired: true},
	{name: "still live", absolute: 8 * time.Hour, idle: 8 * time.Hour},
}

// approvalRow is a row the in-transaction decision about the approved
// operation locks and so waits for, and the update that holds it without
// changing anything the decision reads. The caller signs in as the original
// approver, so the user row is both. The caller's session row is not locked.
type approvalRow struct {
	name   string
	lock   string
	update func(w *world, caller domain.Principal) (string, []any)
}

var approvalRows = []approvalRow{
	{name: "approver row", lock: "%portable_auth_user%", update: func(w *world, caller domain.Principal) (string, []any) {
		return `UPDATE users SET updated_at = updated_at WHERE id = $1`, []any{string(w.admin.UserID)}
	}},
	{name: "folder row", lock: "%portable_auth_folder%", update: func(w *world, caller domain.Principal) (string, []any) {
		return `UPDATE folders SET updated_at = updated_at WHERE id = $1`, []any{string(w.folder)}
	}},
}

// holdRowUpdate runs query in a transaction it leaves open, so the one row it
// updates stays locked. The returned function commits it; cleanup commits it
// too if the test did not.
func holdRowUpdate(t *testing.T, w *world, query string, args ...any) func() {
	t.Helper()
	ctx := context.Background()
	tx, err := w.pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		_ = tx.Rollback()
		t.Fatalf("held %d rows (%v): %s", n, err, query)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			if err := tx.Commit(); err != nil {
				t.Errorf("commit the held update: %v", err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

type commitOutcome struct {
	got portabledocumentcommit.Result
	err error
}

// commitWhileHeld starts the commit, waits until PostgreSQL shows it blocked
// on the held row, moves the clock on by two hours while it is blocked, and
// then lets the held update commit.
func commitWhileHeld(t *testing.T, w *world, caller domain.Principal, req portabledocumentcommit.Request, row approvalRow) commitOutcome {
	t.Helper()
	query, args := row.update(w, caller)
	release := holdRowUpdate(t, w, query, args...)
	done := make(chan commitOutcome, 1)
	go func() {
		got, err := w.commit.Commit(context.Background(), caller, req)
		done <- commitOutcome{got, err}
	}()
	waitForLock(t, w.pool, row.lock)
	w.env.Advance(2 * time.Hour)
	select {
	case out := <-done:
		t.Fatalf("the commit finished while the %s was still held: %+v %v", row.name, out.got, out.err)
	default:
	}
	release()
	select {
	case out := <-done:
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("the commit did not finish after the held row was released")
		return commitOutcome{}
	}
}

// refusedAfter checks that a new request with caller, made after the request
// that was already running finished, is refused when the session has ended,
// with nothing written, and replays when it is still live.
func refusedAfter(t *testing.T, w *world, caller domain.Principal, req portabledocumentcommit.Request, tc sessionClockCase, want portabledocumentcommit.Result) {
	t.Helper()
	stored := count(t, w.pool, `SELECT count(*) FROM files`)
	fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
	got, err := w.commit.Commit(context.Background(), caller, req)
	if tc.expired {
		if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) || got != (portabledocumentcommit.Result{}) {
			t.Fatalf("a new request with the expired session: %+v %v", got, err)
		}
	} else if err != nil || !got.Repeated || got.FileID != want.FileID || got.VersionID != want.VersionID {
		t.Fatalf("a new request with the live session: %+v %v", got, err)
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits {
		t.Fatal("the new request wrote a file or a file audit")
	}
}

// The first write: a session that expires while the in-transaction decision
// waits on the approver or folder row lock still commits the approved
// original. The next request with that session is refused.
func TestCommitSessionExpiryDuringTheLockWaitFinishes(t *testing.T) {
	for _, row := range approvalRows {
		for _, tc := range sessionClockCases {
			t.Run(row.name+"/"+tc.name, func(t *testing.T) {
				w := newWorld(t)
				req := w.approve(t)
				caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
				out := commitWhileHeld(t, w, caller, req, row)
				if out.err != nil || out.got.Repeated {
					t.Fatalf("commit authorized at its start: %+v %v", out.got, out.err)
				}
				assertCommittedOriginal(t, w, out.got)
				refusedAfter(t, w, caller, req, tc, out.got)
			})
		}
	}
}

// The stored replay: a session that expires while the replay's decision waits
// on a row lock still receives the stored file, and nothing is written. The
// next request with that session is refused.
func TestCommitReplaySessionExpiryDuringTheLockWaitFinishes(t *testing.T) {
	ctx := context.Background()
	for _, row := range approvalRows {
		for _, tc := range sessionClockCases {
			t.Run(row.name+"/"+tc.name, func(t *testing.T) {
				w := newWorld(t)
				req := w.approve(t)
				first, err := w.commit.Commit(ctx, w.admin, req)
				if err != nil || first.Repeated {
					t.Fatalf("first commit: %+v %v", first, err)
				}
				caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
				stored := count(t, w.pool, `SELECT count(*) FROM files`)
				provenance := count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`)
				fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
				objects := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local")))
				out := commitWhileHeld(t, w, caller, req, row)
				if out.err != nil || !out.got.Repeated || out.got.FileID != first.FileID || out.got.VersionID != first.VersionID {
					t.Fatalf("replay authorized at its start: %+v %v", out.got, out.err)
				}
				if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != provenance ||
					count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits || len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))) != objects {
					t.Fatal("the replay wrote a file, provenance row, file audit, or stored object")
				}
				refusedAfter(t, w, caller, req, tc, first)
			})
		}
	}
}

// After the locked decision, the commit rechecks the staged archive and the
// approval audit inside the transaction. A session that expires during that
// work still finishes, on the first write and on a stored replay. The next
// request with that session is refused.
func TestCommitSessionExpiryAfterTheRecheckFinishes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range sessionClockCases {
		t.Run("first write/"+tc.name, func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
			portabledocumentcommit.SetAuthorizationBarrier(func() { w.env.Advance(2 * time.Hour) })
			t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
			got, err := w.commit.Commit(ctx, caller, req)
			portabledocumentcommit.SetAuthorizationBarrier(nil)
			if err != nil || got.Repeated {
				t.Fatalf("commit authorized at its start: %+v %v", got, err)
			}
			assertCommittedOriginal(t, w, got)
			refusedAfter(t, w, caller, req, tc, got)
		})
		t.Run("stored replay/"+tc.name, func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			first, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil {
				t.Fatal(err)
			}
			caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
			fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
			portabledocumentcommit.SetAuthorizationBarrier(func() { w.env.Advance(2 * time.Hour) })
			t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
			got, err := w.commit.Commit(ctx, caller, req)
			portabledocumentcommit.SetAuthorizationBarrier(nil)
			if err != nil || !got.Repeated || got.FileID != first.FileID {
				t.Fatalf("replay authorized at its start: %+v %v", got, err)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits {
				t.Fatal("the replay wrote a file or a file audit")
			}
			refusedAfter(t, w, caller, req, tc, first)
		})
	}
}

// hurtOriginal damages a stored original so its replay check fails.
type hurtOriginal struct {
	name string
	hurt func(t *testing.T, root string, object domain.ID)
}

var hurtOriginals = []hurtOriginal{
	{name: "missing original", hurt: removeStoredObject},
	{name: "corrupt original", hurt: corruptStoredObject},
}

func alertsFor(t *testing.T, w *world, object domain.ID) int {
	t.Helper()
	return count(t, w.pool, `SELECT count(*) FROM storage_alerts WHERE object_id = $1`, string(object))
}

// A replay whose check of the stored original fails answers with the conflict
// and raises the storage alert, whether or not the caller's session expired
// during the request. The answer is about the stored original, not the
// caller, and the session is not read again to replace it.
func TestReplayFailedVerificationAnswersTheConflict(t *testing.T) {
	ctx := context.Background()
	for _, hurt := range hurtOriginals {
		for _, tc := range sessionClockCases {
			t.Run(hurt.name+"/"+tc.name, func(t *testing.T) {
				w := newWorld(t)
				req := w.approve(t)
				first, err := w.commit.Commit(ctx, w.admin, req)
				if err != nil || first.Repeated {
					t.Fatalf("first commit: %+v %v", first, err)
				}
				hurt.hurt(t, w.env.Root(), first.VersionID)
				objects := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local")))
				fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
				caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
				portabledocumentcommit.SetAuthorizationBarrier(func() { w.env.Advance(2 * time.Hour) })
				t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
				got, err := w.commit.Commit(ctx, caller, req)
				portabledocumentcommit.SetAuthorizationBarrier(nil)
				if !errors.Is(err, portabledocumentcommit.ErrConflict) || errors.Is(err, portabledocumentapproval.ErrUnavailable) || got != (portabledocumentcommit.Result{}) {
					t.Fatalf("commit replay with a failed check: %+v %v", got, err)
				}
				if n := alertsFor(t, w, first.VersionID); n != 1 {
					t.Fatalf("the commit replay raised %d storage alerts, want 1", n)
				}

				direct, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
				in := w.replayOriginal(direct)
				decide := in.BeforeCommit
				in.BeforeCommit = func(ctx context.Context) error {
					w.env.Advance(2 * time.Hour)
					return decide(ctx)
				}
				imported, err := w.env.Service().ImportPortableOriginal(ctx, direct, in, bytes.NewReader([]byte(originalBody)))
				if !errors.Is(err, files.ErrPortableConflict) || imported.File.ID != "" || imported.Repeated {
					t.Fatalf("direct replay with a failed check: %+v %v", imported, err)
				}
				if n := alertsFor(t, w, first.VersionID); n != 2 {
					t.Fatalf("the two replays raised %d storage alerts, want 2", n)
				}
				if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 ||
					count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits || len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))) != objects {
					t.Fatal("the failed replay wrote a file, provenance row, file audit, or stored object")
				}
			})
		}
	}
}

// The replay after losing a concurrent insert: the losing import's session
// expires while it waits for the winner, and it still receives the winner's
// file. No second file, provenance row, or object is stored.
func TestConcurrentReplaySessionExpiryFinishes(t *testing.T) {
	for _, tc := range sessionClockCases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			if req := w.approve(t); req.Revision == "" {
				t.Fatal("approval missing")
			}
			caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
			release := make(chan struct{})
			started := make(chan struct{})
			var once sync.Once
			files.SetPortableImportFault(func() error {
				once.Do(func() { close(started) })
				select {
				case <-release:
					return nil
				case <-time.After(10 * time.Second):
					return errors.New("the competing import did not reach the provenance lock")
				}
			})
			t.Cleanup(func() { files.SetPortableImportFault(nil) })
			type outcome struct {
				imported files.PortableImported
				err      error
			}
			winnerDone := make(chan outcome, 1)
			loserDone := make(chan outcome, 1)
			go func() {
				imported, err := w.env.Service().ImportPortableOriginal(context.Background(), w.admin, w.replayOriginal(w.admin), bytes.NewReader([]byte(originalBody)))
				winnerDone <- outcome{imported, err}
			}()
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("the first import did not reach its inserted row")
			}
			go func() {
				imported, err := w.env.Service().ImportPortableOriginal(context.Background(), caller, w.replayOriginal(caller), bytes.NewReader([]byte(originalBody)))
				loserDone <- outcome{imported, err}
			}()
			waitForLock(t, w.pool, "%INSERT INTO portable_document_provenance%")
			w.env.Advance(2 * time.Hour)
			close(release)
			winner := <-winnerDone
			if winner.err != nil || winner.imported.Repeated || winner.imported.File.ID == "" {
				t.Fatalf("winner import: %+v %v", winner.imported, winner.err)
			}
			var loser outcome
			select {
			case loser = <-loserDone:
			case <-time.After(10 * time.Second):
				t.Fatal("the losing import did not finish")
			}
			if loser.err != nil || !loser.imported.Repeated || loser.imported.File.ID != winner.imported.File.ID {
				t.Fatalf("concurrent replay authorized at its start: %+v %v", loser.imported, loser.err)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
				t.Fatal("the concurrent replay wrote a second file")
			}
			if n := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))); n != 1 {
				t.Fatalf("the concurrent replay left %d stored objects, want the winner's one", n)
			}
		})
	}
}
