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

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
)

// A signed-in caller's commit request starts only while the browser session
// it authenticated with is live under identity's own rule, and once started it
// is allowed to finish. These tests use real session rows written through the
// identity session store, end them through identity's sign-out and session
// deletion, and ask identity whether each cookie still authenticates, so the
// request-start decision and identity are held to one rule.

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

// signOutMidRequest signs caller out through identity from inside a running
// commit request. Sign-out must not wait for that request: the commit does not
// lock or read the session row after the request started. A sign-out that
// waits is reported, and the request is let go so the test does not hang.
func signOutMidRequest(t *testing.T, w *world, caller domain.Principal) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- w.ids.Logout(context.Background(), identity.Caller{Principal: caller})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("sign-out waited for the running commit")
	}
}

// A session signed out after the request was authorized does not stop that
// request on any exit that can return a file: the first write commits, the
// stored replay returns the stored file, and the replay after losing a
// concurrent insert returns the winner's file. A request that starts after the
// sign-out is refused.
func TestCommitSessionEndedMidRequestFinishes(t *testing.T) {
	ctx := context.Background()
	t.Run("before the first write", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		caller, cookie := w.signInFor(t, w.env.Admin(), 8*time.Hour, 8*time.Hour)
		portabledocumentcommit.SetBeforeWrite(func() error {
			signOutMidRequest(t, w, caller)
			return nil
		})
		t.Cleanup(func() { portabledocumentcommit.SetBeforeWrite(nil) })
		got, err := w.commit.Commit(ctx, caller, req)
		portabledocumentcommit.SetBeforeWrite(nil)
		if err != nil || got.Repeated {
			t.Fatalf("commit authorized at its start: %+v %v", got, err)
		}
		assertCommittedOriginal(t, w, got)
		if _, err := w.ids.Recheck(ctx, identity.Presented{SessionToken: cookie}); err == nil {
			t.Fatal("identity still accepts the signed-out session")
		}
		if again, err := w.commit.Commit(ctx, caller, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || again != (portabledocumentcommit.Result{}) {
			t.Fatalf("a new request after sign-out: %+v %v", again, err)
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
		portabledocumentcommit.SetAuthorizationBarrier(func() { signOutMidRequest(t, w, caller) })
		t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
		got, err := w.commit.Commit(ctx, caller, req)
		portabledocumentcommit.SetAuthorizationBarrier(nil)
		if err != nil || !got.Repeated || got.FileID != first.FileID || got.VersionID != first.VersionID {
			t.Fatalf("replay authorized at its start: %+v %v", got, err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits {
			t.Fatal("the replay wrote a file or a file audit")
		}
		if again, err := w.commit.Commit(ctx, caller, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || again != (portabledocumentcommit.Result{}) {
			t.Fatalf("a new request after sign-out: %+v %v", again, err)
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
		signOutMidRequest(t, w, caller)
		close(release)
		winner := <-winnerDone
		if winner.err != nil || winner.imported.Repeated || winner.imported.File.ID == "" {
			t.Fatalf("live session import: %+v %v", winner.imported, winner.err)
		}
		loser := <-loserDone
		if loser.err != nil || !loser.imported.Repeated || loser.imported.File.ID != winner.imported.File.ID {
			t.Fatalf("concurrent replay authorized at its start: %+v %v", loser.imported, loser.err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
			t.Fatal("the concurrent replay wrote a second file")
		}
	})
}

// A sign-out that arrives while the commit's file transaction is open does not
// wait for it: the commit holds no lock on the session row. The request,
// authorized at its start, still commits and keeps the original. That session
// is refused afterwards, by identity and by a new request; another live
// session still replays.
func TestCommitSignOutDoesNotWaitForTheCommit(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	caller, cookie := w.signInFor(t, w.env.Admin(), 8*time.Hour, 8*time.Hour)
	portabledocumentcommit.SetAuthorizationBarrier(func() {
		signOutMidRequest(t, w, caller)
		if count(t, w.pool, `SELECT count(*) FROM files`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 0 {
			t.Error("the file transaction was visible before it committed")
		}
	})
	t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
	got, err := w.commit.Commit(ctx, caller, req)
	portabledocumentcommit.SetAuthorizationBarrier(nil)
	if err != nil || got.Repeated {
		t.Fatalf("commit authorized at its start: %+v %v", got, err)
	}
	if committedVersion(t, w, w.admin, got.FileID, got.VersionID) != originalBody {
		t.Fatal("the authorized commit did not keep the original bytes")
	}
	if count(t, w.pool, `SELECT count(*) FROM sessions WHERE id = $1 AND revoked_at IS NOT NULL`, string(caller.SessionID)) != 1 {
		t.Fatal("sign-out did not apply")
	}
	if _, err := w.ids.Recheck(ctx, identity.Presented{SessionToken: cookie}); err == nil {
		t.Fatal("identity still accepts the signed-out session")
	}
	if _, err := w.commit.Commit(ctx, caller, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
		t.Fatalf("signed-out session on a new request: %v", err)
	}
	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != got.FileID {
		t.Fatalf("live session replay: %+v %v", again, err)
	}
}

// A session live when the request starts but past its expiry before the file
// transaction still commits: the decision made at the start holds for the
// request. A new request with that session is refused and writes nothing.
func TestCommitSessionExpiredMidRequestFinishes(t *testing.T) {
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
			got, err := w.commit.Commit(ctx, caller, req)
			portabledocumentcommit.SetBeforeWrite(nil)
			if err != nil || got.Repeated {
				t.Fatalf("commit authorized at its start: %+v %v", got, err)
			}
			assertCommittedOriginal(t, w, got)
			stored := count(t, w.pool, `SELECT count(*) FROM files`)
			if again, err := w.commit.Commit(ctx, caller, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || again != (portabledocumentcommit.Result{}) {
				t.Fatalf("a new request with the expired session: %+v %v", again, err)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != stored {
				t.Fatal("the refused request wrote a file")
			}
		})
	}
}
