package files_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// A commit checks the caller before it reads the upload, and then can wait:
// on the staging scope lock while it looks up the approval, and between
// revalidation and the evidence and scope exclusion. A caller whose role,
// account, API token, or browser session ends during such a wait gets the
// same unavailable response as any unauthorized caller, never a result that
// says whether the approval is absent, unverified, or stale. An authorized
// caller in the same position still gets that state-specific result.

// exitCaller is one way a caller that was authorized when the commit started
// stops being authorized while it waits.
type exitCaller struct {
	name string

	// authorized is true for the control: nothing ends, and the caller
	// gets the state-specific result.
	authorized bool
	caller     func(t *testing.T, w *world) domain.Principal
	end        func(t *testing.T, w *world, caller domain.Principal)
}

func exitCallers() []exitCaller {
	signedIn := func(t *testing.T, w *world) domain.Principal { return w.insertAdmin(t) }
	bearer := func(t *testing.T, w *world) domain.Principal {
		return issueToken(t, w, w.insertAdmin(t), portabledocumentapproval.CommitScope)
	}
	setUser := func(t *testing.T, w *world, caller domain.Principal, query string, args ...any) {
		t.Helper()
		if _, err := w.pool.ExecContext(context.Background(), query, append([]any{string(caller.UserID)}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	return []exitCaller{
		{name: "authorized signed-in control", authorized: true, caller: signedIn, end: func(*testing.T, *world, domain.Principal) {}},
		{name: "authorized bearer control", authorized: true, caller: bearer, end: func(*testing.T, *world, domain.Principal) {}},
		{name: "signed out", caller: signedIn, end: func(t *testing.T, w *world, caller domain.Principal) {
			if err := w.ids.Logout(context.Background(), identity.Caller{Principal: caller}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "session deleted", caller: signedIn, end: func(t *testing.T, w *world, caller domain.Principal) {
			if err := w.ids.DeleteSession(context.Background(), identity.Caller{Principal: w.admin}, caller.SessionID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "session expired", caller: func(t *testing.T, w *world) domain.Principal {
			user := w.insertAdmin(t)
			p, _ := w.signInFor(t, user, time.Hour, 8*time.Hour)
			return p
		}, end: func(_ *testing.T, w *world, _ domain.Principal) {
			w.env.Advance(2 * time.Hour)
		}},
		{name: "administrator role removed", caller: signedIn, end: func(t *testing.T, w *world, caller domain.Principal) {
			setUser(t, w, caller, `UPDATE users SET roles = $2 WHERE id = $1`, `["staff"]`)
		}},
		{name: "account deactivated", caller: signedIn, end: func(t *testing.T, w *world, caller domain.Principal) {
			setUser(t, w, caller, `UPDATE users SET active = 0 WHERE id = $1`)
		}},
		{name: "bearer token revoked", caller: bearer, end: func(t *testing.T, w *world, caller domain.Principal) {
			changeToken(t, w, caller.TokenID, revoke)
		}},
		{name: "bearer token lost files:write", caller: bearer, end: func(t *testing.T, w *world, caller domain.Principal) {
			changeToken(t, w, caller.TokenID, func(row *domain.APIToken) { row.Scopes = `["files:read"]` })
		}},
		{name: "bearer owner role removed", caller: bearer, end: func(t *testing.T, w *world, caller domain.Principal) {
			setUser(t, w, caller, `UPDATE users SET roles = $2 WHERE id = $1`, `["staff"]`)
		}},
	}
}

// assertExit checks the result of a commit whose caller c either stayed
// authorized (the state-specific result) or ended while the commit waited
// (the uniform unavailable response and nothing else).
func assertExit(t *testing.T, w *world, c exitCaller, got portabledocumentcommit.Result, err error, stateful func(error) bool) {
	t.Helper()
	if got != (portabledocumentcommit.Result{}) {
		t.Fatalf("a refused commit returned a result: %+v", got)
	}
	if c.authorized {
		if !stateful(err) {
			t.Fatalf("an authorized caller did not get the state-specific result: %v", err)
		}
	} else {
		var denial portabledocumentapproval.Denial
		if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || stateful(err) || errors.Is(err, portabledocumentapproval.ErrStale) || errors.As(err, &denial) || errors.Is(err, portabledocumentcommit.ErrConflict) {
			t.Fatalf("a caller that ended while the commit waited got %v, not the uniform unavailable response", err)
		}
	}
	assertNoFile(t, w)
}

// commitAfterStagingWait holds the job's evidence and scope exclusion, starts
// the commit, waits until the commit is blocked on that staging lock, ends
// the caller as c says, and then lets the commit go on.
func commitAfterStagingWait(t *testing.T, w *world, c exitCaller, req portabledocumentcommit.Request) (portabledocumentcommit.Result, error) {
	t.Helper()
	caller := c.caller(t, w)
	// The caller is authorized as the commit starts. A failure here would
	// make the ended case pass without exercising the wait.
	if err := w.approval.AuthorizeCaller(context.Background(), caller); err != nil {
		t.Fatalf("the caller is not authorized before the commit: %v", err)
	}
	unlock, err := w.repo.HoldEvidenceAndScope(portableimport.Scope{Owner: w.install, Job: req.JobID}, evidenceRef)
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	t.Cleanup(func() { release.Do(unlock) })
	waiting := make(chan struct{})
	var noted sync.Once
	restore := portableimport.SetLockWaitObserver(func() { noted.Do(func() { close(waiting) }) })
	t.Cleanup(restore)
	type outcome struct {
		got portabledocumentcommit.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		got, err := w.commit.Commit(context.Background(), caller, req)
		done <- outcome{got, err}
	}()
	select {
	case <-waiting:
	case out := <-done:
		t.Fatalf("the commit returned without waiting on the staging lock: %+v %v", out.got, out.err)
	case <-time.After(10 * time.Second):
		t.Fatal("the commit did not reach the staging lock")
	}
	c.end(t, w, caller)
	release.Do(unlock)
	select {
	case out := <-done:
		return out.got, out.err
	case <-time.After(10 * time.Second):
		t.Fatal("the commit did not finish after the staging lock was released")
	}
	return portabledocumentcommit.Result{}, nil
}

// The approval lookup waits on the staging scope lock. When there is no
// approval, or the request names another revision, the caller's authority is
// decided again after that wait.
func TestCommitStateRefusalAfterStagingWaitRechecksCaller(t *testing.T) {
	states := []struct {
		name     string
		approve  bool
		stateful func(error) bool
	}{
		{name: "unverified", stateful: func(err error) bool {
			var denial portabledocumentapproval.Denial
			return errors.As(err, &denial) && denial.Reason == portabledocumentapproval.ReasonUnverified
		}},
		{name: "stale revision", approve: true, stateful: func(err error) bool {
			return errors.Is(err, portabledocumentapproval.ErrStale)
		}},
	}
	for _, state := range states {
		t.Run(state.name, func(t *testing.T) {
			w := newWorld(t)
			req := portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: commitSHA([]byte("other-revision"))}
			if state.approve {
				approved := w.approve(t)
				if approved.Revision == req.Revision {
					t.Fatal("the stale revision is the approved one")
				}
			}
			for _, c := range exitCallers() {
				t.Run(c.name, func(t *testing.T) {
					got, err := commitAfterStagingWait(t, w, c, req)
					assertExit(t, w, c, got, err, state.stateful)
				})
			}
		})
	}
}

// After revalidation, before the evidence and scope exclusion, the evidence
// moves on and the caller ends. The held recheck finds the approval stale,
// and the caller's authority is decided again before that is returned.
func TestCommitStaleAfterRevalidationRechecksCaller(t *testing.T) {
	stale := func(err error) bool { return errors.Is(err, portabledocumentapproval.ErrStale) }
	for _, c := range exitCallers() {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			caller := c.caller(t, w)
			portabledocumentcommit.SetBeforeHold(func() error {
				if err := w.source.RegisterEvidence(context.Background(), w.admin, evidenceAt(w.install, revNext)); err != nil {
					return err
				}
				c.end(t, w, caller)
				return nil
			})
			t.Cleanup(func() { portabledocumentcommit.SetBeforeHold(nil) })
			got, err := w.commit.Commit(context.Background(), caller, req)
			assertExit(t, w, c, got, err, stale)
			busy, err := w.repo.ExclusionBusy(portableimport.Scope{Owner: w.install, Job: "job-1"})
			if err != nil || busy {
				t.Fatalf("the exclusion is still held after the refusal: %v %v", busy, err)
			}
		})
	}
}

// An authorized caller whose commit succeeds is unchanged: the original is
// stored once and the replay returns it, with no extra refusal from the exit
// check.
func TestCommitExitCheckLeavesAuthorizedWriteAndReplay(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	first, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || first.Repeated {
		t.Fatalf("first commit %+v %v", first, err)
	}
	assertCommittedOriginal(t, w, first)
	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
		t.Fatalf("replay %+v %v", again, err)
	}
}
