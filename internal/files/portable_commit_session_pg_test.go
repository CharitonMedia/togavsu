package files_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
)

// A signed-in caller commits only while the browser session the request
// authenticated with is live under identity's own rule. These tests use real
// session rows written through the identity session store, end them through
// identity's sign-out and session deletion, and ask identity whether each
// cookie still authenticates, so the commit and identity are held to one
// decision.

// endedSession is a signed-in caller whose session is no longer live, and the
// raw cookie when the session row is a real browser session, so the test can
// confirm identity refuses it too.
type endedSession struct {
	caller domain.Principal
	cookie string
}

func (w *world) endedSessions(t *testing.T) map[string]endedSession {
	t.Helper()
	ctx := context.Background()
	out := map[string]endedSession{}

	// Expiry is measured on the file service's clock, which identity shares
	// in these tests. Both short sessions are created first and the clock
	// then moves on by two hours; every other session lasts eight.
	absolute, absoluteCookie := w.signInFor(t, w.env.Admin(), time.Hour, 8*time.Hour)
	idle, idleCookie := w.signInFor(t, w.env.Admin(), 8*time.Hour, 30*time.Minute)
	w.env.Advance(2 * time.Hour)
	out["absolute expiry passed"] = endedSession{absolute, absoluteCookie}
	out["idle expiry passed"] = endedSession{idle, idleCookie}

	signedOut, signedOutCookie := w.signInFor(t, w.env.Admin(), 8*time.Hour, 8*time.Hour)
	if err := w.ids.Logout(ctx, identity.Caller{Principal: signedOut}); err != nil {
		t.Fatal(err)
	}
	out["signed out"] = endedSession{signedOut, signedOutCookie}

	deleted, deletedCookie := w.signInFor(t, w.env.Admin(), 8*time.Hour, 8*time.Hour)
	other := w.insertAdmin(t)
	if err := w.ids.DeleteSession(ctx, identity.Caller{Principal: other}, deleted.SessionID); err != nil {
		t.Fatal(err)
	}
	out["deleted by another administrator"] = endedSession{deleted, deletedCookie}

	ownDeleted, ownDeletedCookie := w.signInFor(t, w.env.Admin(), 8*time.Hour, 8*time.Hour)
	if err := w.ids.DeleteSession(ctx, identity.Caller{Principal: w.admin}, ownDeleted.SessionID); err != nil {
		t.Fatal(err)
	}
	out["deleted from the owner's other session"] = endedSession{ownDeleted, ownDeletedCookie}

	foreign := w.insertAdmin(t)
	borrowed := w.admin
	borrowed.SessionID = foreign.SessionID
	out["another user's session"] = endedSession{caller: borrowed}

	missing, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	unknown := w.admin
	unknown.SessionID = missing
	out["no such session"] = endedSession{caller: unknown}

	none := w.admin
	none.SessionID = ""
	out["no session id"] = endedSession{caller: none}

	// A sign-in challenge shares the sessions table under another hash
	// prefix. It never authenticates a signed-in request.
	challengeID, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	now := w.env.Now().UTC()
	if err := identity.NewPG(w.pool).Sessions().Insert(ctx, domain.Session{
		Meta:   domain.Meta{ID: challengeID, CreatedAt: now, UpdatedAt: now, CreatedBy: w.admin.UserID},
		UserID: w.admin.UserID, TokenHash: "c:" + hex.EncodeToString(secret),
		ExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	challenge := w.admin
	challenge.SessionID = challengeID
	out["a sign-in challenge row"] = endedSession{caller: challenge}

	for name, ended := range out {
		if ended.cookie == "" {
			continue
		}
		if _, err := w.ids.Recheck(ctx, identity.Presented{SessionToken: ended.cookie}); err == nil {
			t.Fatalf("%s: identity still accepts the session", name)
		}
	}
	return out
}

// A session that was signed out, deleted, or has expired, or that is not the
// caller's live browser session, is refused with the uniform unavailable
// response whether the approval is absent, stale, or current, and on a
// stored replay. The response before any approval exists is the same as after,
// so the refusal comes before the upload or approval is read. Nothing is
// written: no file, provenance, object, or audit row. The live session still
// commits and replays.
func TestCommitRefusesAnEndedSession(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	ended := w.endedSessions(t)
	refused := func(stage string, req portabledocumentcommit.Request) {
		t.Helper()
		stored := count(t, w.pool, `SELECT count(*) FROM files`)
		audits := count(t, w.pool, `SELECT count(*) FROM audit_log`)
		for name, s := range ended {
			got, err := w.commit.Commit(ctx, s.caller, req)
			if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) || got != (portabledocumentcommit.Result{}) {
				t.Errorf("%s, %s: %+v %v", stage, name, got, err)
			}
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM audit_log`) != audits {
			t.Fatalf("%s: an ended session wrote a file or an audit row", stage)
		}
	}
	refused("before approval", portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: commitSHA([]byte("missing"))})
	req := w.approve(t)
	stale := req
	stale.Revision = commitSHA([]byte("other-revision"))
	refused("approved", req)
	refused("stale revision", stale)
	assertNoFile(t, w)
	if n := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))); n != 0 {
		t.Fatalf("an ended session left %d stored objects", n)
	}
	first, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || first.Repeated {
		t.Fatalf("live session: %+v %v", first, err)
	}
	refused("stored replay", req)
	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
		t.Fatalf("live session replay: %+v %v", again, err)
	}
}

// holdSessionRevocation revokes a session through the identity session store
// inside a transaction it leaves open, as identity's sign-out does, so the
// session row stays locked by that update. The returned function commits it.
func holdSessionRevocation(t *testing.T, w *world, id domain.ID) func() error {
	t.Helper()
	sessions := identity.NewPG(w.pool).Sessions()
	updated := make(chan error, 1)
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- audit.WithTx(context.Background(), w.pool, func(ctx context.Context) error {
			row, err := sessions.Get(ctx, id)
			if err != nil {
				updated <- err
				return err
			}
			now := time.Now().UTC()
			row.RevokedAt = &now
			row.UpdatedAt = now
			if err := sessions.Update(ctx, row); err != nil {
				updated <- err
				return err
			}
			updated <- nil
			<-release
			return nil
		})
	}()
	select {
	case err := <-updated:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the session revocation did not run")
	}
	var once sync.Once
	return func() error {
		committed := false
		once.Do(func() {
			close(release)
			committed = true
		})
		if !committed {
			return nil
		}
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			return errors.New("the session revocation did not commit")
		}
	}
}

// A session revoked while the commit waits for its row lock is refused on
// every exit that can return a file: the first write rolls back, the stored
// replay returns nothing, and the replay after losing a concurrent insert
// returns nothing.
func TestCommitSessionEndedWhileWaitingIsRefused(t *testing.T) {
	ctx := context.Background()
	t.Run("before the first write", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		caller := w.signIn(t, w.env.Admin())
		release := holdSessionRevocation(t, w, caller.SessionID)
		t.Cleanup(func() { _ = release() })
		done := make(chan error, 1)
		go func() {
			_, err := w.commit.Commit(context.Background(), caller, req)
			done <- err
		}()
		waitForLock(t, w.pool, "%portable_auth_session%")
		if err := release(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
			t.Fatalf("signed out while waiting: %v", err)
		}
		assertNoFile(t, w)
		if n := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))); n != 0 {
			t.Fatalf("the refused write left %d stored objects", n)
		}
		if got, err := w.commit.Commit(ctx, w.admin, req); err != nil || got.Repeated {
			t.Fatalf("live session after the refusal: %+v %v", got, err)
		}
	})
	t.Run("before a stored replay", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		first, err := w.commit.Commit(ctx, w.admin, req)
		if err != nil {
			t.Fatal(err)
		}
		caller := w.signIn(t, w.env.Admin())
		stored := count(t, w.pool, `SELECT count(*) FROM files`)
		fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
		release := holdSessionRevocation(t, w, caller.SessionID)
		t.Cleanup(func() { _ = release() })
		type outcome struct {
			got portabledocumentcommit.Result
			err error
		}
		done := make(chan outcome, 1)
		go func() {
			got, err := w.commit.Commit(context.Background(), caller, req)
			done <- outcome{got, err}
		}()
		waitForLock(t, w.pool, "%portable_auth_session%")
		if err := release(); err != nil {
			t.Fatal(err)
		}
		out := <-done
		if !errors.Is(out.err, portabledocumentapproval.ErrUnavailable) || out.got != (portabledocumentcommit.Result{}) {
			t.Fatalf("replay signed out while waiting: %+v %v", out.got, out.err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits {
			t.Fatal("the refused replay wrote a file or a file audit")
		}
		again, err := w.commit.Commit(ctx, w.admin, req)
		if err != nil || !again.Repeated || again.FileID != first.FileID {
			t.Fatalf("live session replay: %+v %v", again, err)
		}
	})
	t.Run("before the concurrent replay", func(t *testing.T) {
		w := newWorld(t)
		if req := w.approve(t); req.Revision == "" {
			t.Fatal("approval missing")
		}
		caller := w.signIn(t, w.env.Admin())
		release := make(chan struct{})
		started := make(chan struct{})
		var once sync.Once
		files.SetPortableImportFault(func() error {
			once.Do(func() { close(started) })
			select {
			case <-release:
				return nil
			case <-time.After(5 * time.Second):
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
		case <-time.After(5 * time.Second):
			t.Fatal("the first import did not reach its inserted row")
		}
		go func() {
			imported, err := w.env.Service().ImportPortableOriginal(context.Background(), caller, w.replayOriginal(caller), bytes.NewReader([]byte(originalBody)))
			loserDone <- outcome{imported, err}
		}()
		waitForLock(t, w.pool, "%INSERT INTO portable_document_provenance%")
		commitRevocation := holdSessionRevocation(t, w, caller.SessionID)
		t.Cleanup(func() { _ = commitRevocation() })
		close(release)
		winner := <-winnerDone
		if winner.err != nil || winner.imported.Repeated || winner.imported.File.ID == "" {
			t.Fatalf("live session import: %+v %v", winner.imported, winner.err)
		}
		// The second import lost the provenance race and is now in the
		// replay exit's own transaction, waiting on its session row.
		waitForLock(t, w.pool, "%portable_auth_session%")
		if err := commitRevocation(); err != nil {
			t.Fatal(err)
		}
		loser := <-loserDone
		if !errors.Is(loser.err, portabledocumentapproval.ErrUnavailable) || loser.imported.File.ID != "" {
			t.Fatalf("signed-out concurrent replay: %+v %v", loser.imported, loser.err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
			t.Fatal("the concurrent replay wrote a second file")
		}
	})
}

// A sign-out that arrives while the commit holds the session row lock waits
// until the file commit, and the original is kept. That session is refused
// afterwards, by identity and by a replay; another live session still
// replays.
func TestCommitSessionLockSerializesSignOut(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	caller, cookie := w.signInFor(t, w.env.Admin(), 8*time.Hour, 8*time.Hour)
	finished := make(chan error, 1)
	portabledocumentcommit.SetAuthorizationBarrier(func() {
		go func() {
			finished <- w.ids.Logout(context.Background(), identity.Caller{Principal: caller})
		}()
		waitForLock(t, w.pool, "UPDATE sessions SET%")
		if count(t, w.pool, `SELECT count(*) FROM files`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 0 {
			t.Fatal("the file transaction was visible while sign-out waited")
		}
	})
	t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
	got, err := w.commit.Commit(ctx, caller, req)
	if err != nil || got.Repeated {
		t.Fatalf("commit before the sign-out: %+v %v", got, err)
	}
	portabledocumentcommit.SetAuthorizationBarrier(nil)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sign-out did not finish after the file commit")
	}
	if committedVersion(t, w, w.admin, got.FileID, got.VersionID) != originalBody {
		t.Fatal("the authorized commit did not keep the original bytes")
	}
	if count(t, w.pool, `SELECT count(*) FROM sessions WHERE id = $1 AND revoked_at IS NOT NULL`, string(caller.SessionID)) != 1 {
		t.Fatal("sign-out did not apply after the commit")
	}
	if _, err := w.ids.Recheck(ctx, identity.Presented{SessionToken: cookie}); err == nil {
		t.Fatal("identity still accepts the signed-out session")
	}
	if _, err := w.commit.Commit(ctx, caller, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
		t.Fatalf("signed-out session replay: %v", err)
	}
	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != got.FileID {
		t.Fatalf("live session replay: %+v %v", again, err)
	}
}

// A session live when the commit starts but past its expiry when the final
// transaction decides is refused there, and the write rolls back. The
// decision under the session lock does not reuse the earlier check.
func TestCommitSessionExpiredBeforeTheLockedDecision(t *testing.T) {
	ctx := context.Background()
	for name, lifetimes := range map[string][2]time.Duration{
		"absolute": {time.Hour, 8 * time.Hour},
		"idle":     {8 * time.Hour, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			caller, _ := w.signInFor(t, w.env.Admin(), lifetimes[0], lifetimes[1])
			portabledocumentcommit.SetBeforeWrite(func() error {
				w.env.Advance(2 * time.Hour)
				return nil
			})
			t.Cleanup(func() { portabledocumentcommit.SetBeforeWrite(nil) })
			if _, err := w.commit.Commit(ctx, caller, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
				t.Fatalf("expired before the locked decision: %v", err)
			}
			portabledocumentcommit.SetBeforeWrite(nil)
			assertNoFile(t, w)
			if n := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))); n != 0 {
				t.Fatalf("the refused write left %d stored objects", n)
			}
			if got, err := w.commit.Commit(ctx, w.admin, req); err != nil || got.Repeated {
				t.Fatalf("live session after the refusal: %+v %v", got, err)
			}
		})
	}
}
