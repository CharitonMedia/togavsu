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

// A signed-in session's expiry is measured at a clock read after every lock
// the decision waits for. These tests hold one of those rows with an ordinary
// update that ends nothing, wait until the commit is seen blocked on it in
// PostgreSQL, move the file service's clock on by two hours, and then let the
// update commit. A session that expired during the wait is refused with
// nothing stored; a session that is still live commits or replays.

// sessionClockCase is one caller lifetime. expired says whether two hours
// carry it past its absolute or idle expiry.
type sessionClockCase struct {
	name           string
	absolute, idle time.Duration
	expired        bool
}

var sessionClockCases = []sessionClockCase{
	{name: "absolute expiry passes while waiting", absolute: time.Hour, idle: 8 * time.Hour, expired: true},
	{name: "idle expiry passes while waiting", absolute: 8 * time.Hour, idle: time.Hour, expired: true},
	{name: "still live after waiting", absolute: 8 * time.Hour, idle: 8 * time.Hour},
}

// authorizationRow is a row the locked decision waits for, and the update that
// holds it without changing anything the decision reads.
type authorizationRow struct {
	name   string
	lock   string
	update func(w *world, caller domain.Principal) (string, []any)
}

var authorizationRows = []authorizationRow{
	{name: "session row", lock: "%portable_auth_session%", update: func(w *world, caller domain.Principal) (string, []any) {
		return `UPDATE sessions SET updated_at = updated_at WHERE id = $1`, []any{string(caller.SessionID)}
	}},
	{name: "user row", lock: "%portable_auth_user%", update: func(w *world, caller domain.Principal) (string, []any) {
		return `UPDATE users SET updated_at = updated_at WHERE id = $1`, []any{string(caller.UserID)}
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
func commitWhileHeld(t *testing.T, w *world, caller domain.Principal, req portabledocumentcommit.Request, row authorizationRow) commitOutcome {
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

func assertNoStoredObjects(t *testing.T, w *world) {
	t.Helper()
	if n := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))); n != 0 {
		t.Fatalf("the refused write left %d stored objects", n)
	}
}

// The first write: a session that expires while the decision waits on its
// session, user, or folder row lock is refused and the write rolls back with
// no file, provenance, file audit, or stored object. A live session commits
// the approved original.
func TestCommitSessionExpiryMeasuredAfterTheLockWait(t *testing.T) {
	ctx := context.Background()
	for _, row := range authorizationRows {
		for _, tc := range sessionClockCases {
			t.Run(row.name+"/"+tc.name, func(t *testing.T) {
				w := newWorld(t)
				req := w.approve(t)
				caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
				out := commitWhileHeld(t, w, caller, req, row)
				if tc.expired {
					if !errors.Is(out.err, portabledocumentapproval.ErrUnavailable) || errors.Is(out.err, portabledocumentapproval.ErrStale) || out.got != (portabledocumentcommit.Result{}) {
						t.Fatalf("expired while waiting: %+v %v", out.got, out.err)
					}
					assertNoFile(t, w)
					assertNoStoredObjects(t, w)
					// The refusal left nothing behind: the administrator's
					// eight-hour session still writes the original once.
					got, err := w.commit.Commit(ctx, w.admin, req)
					if err != nil || got.Repeated {
						t.Fatalf("live session after the refusal: %+v %v", got, err)
					}
					assertCommittedOriginal(t, w, got)
					return
				}
				if out.err != nil || out.got.Repeated {
					t.Fatalf("live session after waiting: %+v %v", out.got, out.err)
				}
				assertCommittedOriginal(t, w, out.got)
			})
		}
	}
}

// The stored replay: a session that expires while the replay's decision
// waits on a row lock returns nothing and writes nothing. A live session
// replays the same file.
func TestCommitReplaySessionExpiryMeasuredAfterTheLockWait(t *testing.T) {
	ctx := context.Background()
	for _, row := range authorizationRows {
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
				if tc.expired {
					if !errors.Is(out.err, portabledocumentapproval.ErrUnavailable) || out.got != (portabledocumentcommit.Result{}) {
						t.Fatalf("replay expired while waiting: %+v %v", out.got, out.err)
					}
				} else if out.err != nil || !out.got.Repeated || out.got.FileID != first.FileID || out.got.VersionID != first.VersionID {
					t.Fatalf("live replay after waiting: %+v %v", out.got, out.err)
				}
				if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != provenance ||
					count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits || len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))) != objects {
					t.Fatal("the replay wrote a file, provenance row, file audit, or stored object")
				}
			})
		}
	}
}

// The replay after losing a concurrent insert: the losing import waits in its
// replay transaction on its own session row. A session that expires during
// that wait returns nothing; a live one replays the winner's file.
func TestConcurrentReplaySessionExpiryMeasuredAfterTheLockWait(t *testing.T) {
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
			releaseSession := holdRowUpdate(t, w, `UPDATE sessions SET updated_at = updated_at WHERE id = $1`, string(caller.SessionID))
			close(release)
			winner := <-winnerDone
			if winner.err != nil || winner.imported.Repeated || winner.imported.File.ID == "" {
				t.Fatalf("live session import: %+v %v", winner.imported, winner.err)
			}
			// The second import lost the provenance race and is now in the
			// replay exit's own transaction, waiting on its session row.
			waitForLock(t, w.pool, "%portable_auth_session%")
			w.env.Advance(2 * time.Hour)
			releaseSession()
			var loser outcome
			select {
			case loser = <-loserDone:
			case <-time.After(10 * time.Second):
				t.Fatal("the losing import did not finish")
			}
			if tc.expired {
				if !errors.Is(loser.err, portabledocumentapproval.ErrUnavailable) || loser.imported.File.ID != "" {
					t.Fatalf("expired concurrent replay: %+v %v", loser.imported, loser.err)
				}
			} else if loser.err != nil || !loser.imported.Repeated || loser.imported.File.ID != winner.imported.File.ID {
				t.Fatalf("live concurrent replay: %+v %v", loser.imported, loser.err)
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

// After the locked decision, the commit rechecks the staged archive and the
// approval audit inside the transaction. A session that expires during that
// work is refused by the final fresh-clock check, on the first write and on
// a stored replay, with nothing stored. A live session still commits.
func TestCommitSessionExpiryMeasuredAfterTheRecheck(t *testing.T) {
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
			if tc.expired {
				if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || got != (portabledocumentcommit.Result{}) {
					t.Fatalf("expired after the locked decision: %+v %v", got, err)
				}
				assertNoFile(t, w)
				assertNoStoredObjects(t, w)
				return
			}
			if err != nil || got.Repeated {
				t.Fatalf("live session: %+v %v", got, err)
			}
			assertCommittedOriginal(t, w, got)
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
			if tc.expired {
				if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || got != (portabledocumentcommit.Result{}) {
					t.Fatalf("replay expired after the locked decision: %+v %v", got, err)
				}
			} else if err != nil || !got.Repeated || got.FileID != first.FileID {
				t.Fatalf("live replay: %+v %v", got, err)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits {
				t.Fatal("the replay wrote a file or a file audit")
			}
		})
	}
}

// A replay verifies the stored original by reading it back from storage
// after the decision. A session that expires during that read is refused
// before the file is returned, through the commit and through the file
// service directly. A live session replays.
func TestReplaySessionExpiryMeasuredAfterVerification(t *testing.T) {
	ctx := context.Background()
	for _, tc := range sessionClockCases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			first, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil {
				t.Fatal(err)
			}
			fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
			caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
			files.SetPortableReplayVerified(func() { w.env.Advance(2 * time.Hour) })
			t.Cleanup(func() { files.SetPortableReplayVerified(nil) })
			got, err := w.commit.Commit(ctx, caller, req)
			if tc.expired {
				if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || got != (portabledocumentcommit.Result{}) {
					t.Fatalf("expired during verification: %+v %v", got, err)
				}
			} else if err != nil || !got.Repeated || got.FileID != first.FileID {
				t.Fatalf("live replay: %+v %v", got, err)
			}

			direct, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
			imported, err := w.env.Service().ImportPortableOriginal(ctx, direct, w.replayOriginal(direct), bytes.NewReader([]byte(originalBody)))
			files.SetPortableReplayVerified(nil)
			if tc.expired {
				if !errors.Is(err, files.ErrPortableSessionEnded) || imported.File.ID != "" {
					t.Fatalf("direct replay expired during verification: %+v %v", imported, err)
				}
			} else if err != nil || !imported.Repeated || imported.File.ID != first.FileID {
				t.Fatalf("direct live replay: %+v %v", imported, err)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits {
				t.Fatal("the replay wrote a file or a file audit")
			}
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

// A replay whose check of the stored original fails takes as long to find
// that as a good replay takes to pass it. A session that expires during the
// read gets the same refusal as one that expires during a passing read,
// through the commit and through the file service directly, and the storage
// alert is still raised. A live session gets the conflict, as before.
func TestReplaySessionExpiryMeasuredAfterFailedVerification(t *testing.T) {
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
				verified := 0
				files.SetPortableReplayVerified(func() {
					verified++
					w.env.Advance(2 * time.Hour)
				})
				t.Cleanup(func() { files.SetPortableReplayVerified(nil) })

				got, err := w.commit.Commit(ctx, caller, req)
				if tc.expired {
					if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentcommit.ErrConflict) || got != (portabledocumentcommit.Result{}) {
						t.Fatalf("commit replay expired during a failed check: %+v %v", got, err)
					}
				} else if !errors.Is(err, portabledocumentcommit.ErrConflict) || got != (portabledocumentcommit.Result{}) {
					t.Fatalf("commit replay with a live session and a failed check: %+v %v", got, err)
				}
				if verified != 1 {
					t.Fatalf("the commit replay reached the fresh session check %d times, want 1", verified)
				}
				if n := alertsFor(t, w, first.VersionID); n != 1 {
					t.Fatalf("the commit replay raised %d storage alerts, want 1", n)
				}

				direct, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
				imported, err := w.env.Service().ImportPortableOriginal(ctx, direct, w.replayOriginal(direct), bytes.NewReader([]byte(originalBody)))
				files.SetPortableReplayVerified(nil)
				if tc.expired {
					if !errors.Is(err, files.ErrPortableSessionEnded) || errors.Is(err, files.ErrPortableConflict) || imported.File.ID != "" {
						t.Fatalf("direct replay expired during a failed check: %+v %v", imported, err)
					}
				} else if !errors.Is(err, files.ErrPortableConflict) || imported.File.ID != "" || imported.Repeated {
					t.Fatalf("direct replay with a live session and a failed check: %+v %v", imported, err)
				}
				if verified != 2 {
					t.Fatalf("the direct replay reached the fresh session check %d times in all, want 2", verified)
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

// The other conflict exit of the same decision: a replay whose provenance
// does not match the stored original. A session that ends before that answer
// leaves gets the session refusal, and a live one the conflict.
func TestReplaySessionExpiryMeasuredBeforeProvenanceConflict(t *testing.T) {
	ctx := context.Background()
	for _, tc := range sessionClockCases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			first, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil || first.Repeated {
				t.Fatalf("first commit: %+v %v", first, err)
			}
			caller, _ := w.signInFor(t, w.env.Admin(), tc.absolute, tc.idle)
			verified := 0
			files.SetPortableReplayVerified(func() {
				verified++
				w.env.Advance(2 * time.Hour)
			})
			t.Cleanup(func() { files.SetPortableReplayVerified(nil) })
			otherBody := "different-synthetic-bytes-5d1e8c40"
			imported, err := w.env.Service().ImportPortableOriginal(ctx, caller, w.replayBody(caller, otherBody), bytes.NewReader([]byte(otherBody)))
			files.SetPortableReplayVerified(nil)
			if tc.expired {
				if !errors.Is(err, files.ErrPortableSessionEnded) || errors.Is(err, files.ErrPortableConflict) || imported.File.ID != "" {
					t.Fatalf("different provenance after expiry: %+v %v", imported, err)
				}
			} else if !errors.Is(err, files.ErrPortableConflict) || imported.File.ID != "" {
				t.Fatalf("different provenance with a live session: %+v %v", imported, err)
			}
			if verified != 1 {
				t.Fatalf("the different provenance reached the fresh session check %d times, want 1", verified)
			}
			if alertsFor(t, w, first.VersionID) != 0 {
				t.Fatal("a provenance conflict raised a storage alert")
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
				t.Fatal("different provenance wrote a second file")
			}
			if committedVersion(t, w, w.admin, first.FileID, first.VersionID) != originalBody {
				t.Fatal("different provenance changed the stored original")
			}
		})
	}
}

// The replay after losing a concurrent insert, when the winner's original
// fails its check: the losing import's replay decision waits on its session
// row while the original is damaged, and its session expires during the
// read. It gets the session refusal and the alert is raised; a live session
// gets the conflict.
func TestConcurrentReplaySessionExpiryMeasuredAfterFailedVerification(t *testing.T) {
	for _, hurt := range hurtOriginals {
		for _, tc := range sessionClockCases {
			t.Run(hurt.name+"/"+tc.name, func(t *testing.T) {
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
				releaseSession := holdRowUpdate(t, w, `UPDATE sessions SET updated_at = updated_at WHERE id = $1`, string(caller.SessionID))
				close(release)
				winner := <-winnerDone
				if winner.err != nil || winner.imported.Repeated || winner.imported.File.ID == "" || winner.imported.File.CurrentVersionID == nil {
					t.Fatalf("live session import: %+v %v", winner.imported, winner.err)
				}
				version := *winner.imported.File.CurrentVersionID
				// The loser is now in the replay exit's own transaction, waiting
				// on its session row, and has not read the original yet.
				waitForLock(t, w.pool, "%portable_auth_session%")
				hurt.hurt(t, w.env.Root(), version)
				verified := 0
				files.SetPortableReplayVerified(func() {
					verified++
					w.env.Advance(2 * time.Hour)
				})
				t.Cleanup(func() { files.SetPortableReplayVerified(nil) })
				releaseSession()
				var loser outcome
				select {
				case loser = <-loserDone:
				case <-time.After(10 * time.Second):
					t.Fatal("the losing import did not finish")
				}
				files.SetPortableReplayVerified(nil)
				if tc.expired {
					if !errors.Is(loser.err, files.ErrPortableSessionEnded) || errors.Is(loser.err, files.ErrPortableConflict) || loser.imported.File.ID != "" {
						t.Fatalf("expired concurrent replay with a failed check: %+v %v", loser.imported, loser.err)
					}
				} else if !errors.Is(loser.err, files.ErrPortableConflict) || loser.imported.File.ID != "" {
					t.Fatalf("live concurrent replay with a failed check: %+v %v", loser.imported, loser.err)
				}
				if verified != 1 {
					t.Fatalf("the concurrent replay reached the fresh session check %d times, want 1", verified)
				}
				if n := alertsFor(t, w, version); n != 1 {
					t.Fatalf("the concurrent replay raised %d storage alerts, want 1", n)
				}
				if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
					t.Fatal("the concurrent replay wrote a second file")
				}
			})
		}
	}
}
