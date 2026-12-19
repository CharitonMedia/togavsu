package files_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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

// issueToken stores an API token for user through the identity token store
// and returns the principal bearer authentication gives for it: the stored
// token id, the user's roles, and the token's scopes. scopes is stored as
// given, so a test can store an empty list that issuing would refuse.
func issueToken(t *testing.T, w *world, user domain.Principal, scopes ...string) domain.Principal {
	t.Helper()
	ctx := context.Background()
	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	if scopes == nil {
		scopes = []string{}
	}
	encoded, err := json.Marshal(scopes)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	row := domain.APIToken{
		Meta: domain.Meta{ID: id, CreatedAt: now, UpdatedAt: now, CreatedBy: w.admin.UserID}, UserID: user.UserID,
		Name: "synthetic token", TokenHash: hex.EncodeToString(secret), Scopes: string(encoded),
	}
	if err := identity.NewPG(w.pool).Tokens().Insert(ctx, row); err != nil {
		t.Fatal(err)
	}
	p := user
	p.Source = domain.SourceAPIToken
	p.SessionID = ""
	p.TokenID = id
	p.Scopes = scopes
	return p
}

// changeToken updates a stored token through the identity token store, as
// RevokeToken does, in its own committed transaction.
func changeToken(t *testing.T, w *world, id domain.ID, change func(*domain.APIToken)) {
	t.Helper()
	release := holdTokenChange(t, w, id, change)
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

// holdTokenChange updates a stored token through the identity token store
// inside a transaction it leaves open, so the row stays locked by that
// update. The returned function commits it and reports the result.
func holdTokenChange(t *testing.T, w *world, id domain.ID, change func(*domain.APIToken)) func() error {
	t.Helper()
	tokens := identity.NewPG(w.pool).Tokens()
	updated := make(chan error, 1)
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- audit.WithTx(context.Background(), w.pool, func(ctx context.Context) error {
			row, err := tokens.Get(ctx, id)
			if err != nil {
				updated <- err
				return err
			}
			change(&row)
			row.UpdatedAt = time.Now().UTC()
			if err := tokens.Update(ctx, row); err != nil {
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
		t.Fatal("the token update did not run")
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
			return errors.New("the token update did not commit")
		}
	}
}

func revoke(row *domain.APIToken) {
	now := time.Now().UTC()
	row.RevokedAt = &now
}

// An administrator's API token without files:write cannot commit an approved
// original or receive a replay of one, and gets the same unavailable response
// as any unauthorized caller whatever the approval state. A live token with
// files:write commits and replays. A signed-in administrator is unchanged.
// Every token is a real row in the token store.
func TestCommitBearerTokenNeedsFilesWrite(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	insufficient := map[string]domain.Principal{
		"no scopes":   issueToken(t, w, w.admin),
		"read only":   issueToken(t, w, w.admin, "files:read"),
		"other write": issueToken(t, w, w.admin, "files:read", "files:share", "notes:write"),
	}
	refused := func(stage string, req portabledocumentcommit.Request) {
		t.Helper()
		for name, p := range insufficient {
			got, err := w.commit.Commit(ctx, p, req)
			if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) {
				t.Errorf("%s, %s: %v", stage, name, err)
			}
			if got != (portabledocumentcommit.Result{}) {
				t.Errorf("%s, %s: a refused caller received %+v", stage, name, got)
			}
		}
	}
	refused("before approval", portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: commitSHA([]byte("missing"))})

	req := w.approve(t)
	stale := req
	stale.Revision = commitSHA([]byte("other-revision"))
	audits := count(t, w.pool, `SELECT count(*) FROM audit_log`)
	refused("approved", req)
	refused("stale revision", stale)
	for name, p := range insufficient {
		if _, err := w.approval.Revalidate(ctx, p, approvalFrom(w, req)); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
			t.Errorf("revalidate, %s: %v", name, err)
		}
		if _, err := w.approval.AuthorizeCaller(ctx, p); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
			t.Errorf("authorize caller, %s: %v", name, err)
		}
	}
	assertNoFile(t, w)
	if count(t, w.pool, `SELECT count(*) FROM audit_log`) != audits {
		t.Fatal("a refused token recorded an audit row")
	}

	writer := issueToken(t, w, w.admin, "files:read", "files:write")
	first, err := w.commit.Commit(ctx, writer, req)
	if err != nil || first.Repeated {
		t.Fatalf("token with files:write: %+v %v", first, err)
	}
	// The file audit records the token as the source of the write.
	session := w.admin
	w.admin = writer
	assertCommittedOriginal(t, w, first)
	w.admin = session

	filesBefore := count(t, w.pool, `SELECT count(*) FROM files`)
	audits = count(t, w.pool, `SELECT count(*) FROM audit_log`)
	refused("stored replay", req)
	if count(t, w.pool, `SELECT count(*) FROM files`) != filesBefore || count(t, w.pool, `SELECT count(*) FROM audit_log`) != audits {
		t.Fatal("a refused replay wrote a file or an audit row")
	}
	for name, p := range map[string]domain.Principal{"token with files:write": writer, "session": w.admin} {
		again, err := w.commit.Commit(ctx, p, req)
		if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
			t.Fatalf("%s replay: %+v %v", name, again, err)
		}
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != filesBefore {
		t.Fatal("an authorized replay wrote another file")
	}
}

// The commit decides from the stored token, not from the principal the
// request authenticated with. A token that is revoked, has lost files:write,
// is bound to another user or to a module, does not exist, or is not named
// is refused with the uniform unavailable response before anything is
// written, on the first write and on a stored replay. A live token and a
// session still commit and replay.
func TestCommitDecidesFromTheStoredToken(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	other := w.insertAdmin(t)
	missing, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	stale := map[string]func() domain.Principal{
		"revoked": func() domain.Principal {
			p := issueToken(t, w, w.admin, "files:write")
			changeToken(t, w, p.TokenID, revoke)
			return p
		},
		"scope removed": func() domain.Principal {
			p := issueToken(t, w, w.admin, "files:write")
			changeToken(t, w, p.TokenID, func(row *domain.APIToken) { row.Scopes = `["files:read"]` })
			return p
		},
		"scopes emptied": func() domain.Principal {
			p := issueToken(t, w, w.admin, "files:write")
			changeToken(t, w, p.TokenID, func(row *domain.APIToken) { row.Scopes = `[]` })
			return p
		},
		"another user's token": func() domain.Principal {
			p := issueToken(t, w, other, "files:write")
			p.UserID, p.Roles = w.admin.UserID, w.admin.Roles
			return p
		},
		"module token": func() domain.Principal {
			p := issueToken(t, w, w.admin, "files:write")
			if _, err := w.pool.ExecContext(ctx, `UPDATE api_tokens SET module_id = 'synthetic-module' WHERE id = $1`, string(p.TokenID)); err != nil {
				t.Fatal(err)
			}
			return p
		},
		"no such token": func() domain.Principal {
			p := issueToken(t, w, w.admin, "files:write")
			p.TokenID = missing
			return p
		},
		"no token id": func() domain.Principal {
			p := issueToken(t, w, w.admin, "files:write")
			p.TokenID = ""
			return p
		},
	}
	callers := map[string]domain.Principal{}
	for name, build := range stale {
		callers[name] = build()
	}
	refused := func(stage string, req portabledocumentcommit.Request) {
		t.Helper()
		stored := count(t, w.pool, `SELECT count(*) FROM files`)
		audits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
		for name, p := range callers {
			got, err := w.commit.Commit(ctx, p, req)
			if !errors.Is(err, portabledocumentapproval.ErrUnavailable) || got != (portabledocumentcommit.Result{}) {
				t.Errorf("%s, %s: %+v %v", stage, name, got, err)
			}
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != audits {
			t.Fatalf("%s: a stale token wrote a file or a file audit", stage)
		}
	}
	req := w.approve(t)
	refused("first write", req)
	assertNoFile(t, w)
	if n := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))); n != 0 {
		t.Fatalf("a stale token left %d stored objects", n)
	}
	live := issueToken(t, w, w.admin, "files:write")
	first, err := w.commit.Commit(ctx, live, req)
	if err != nil || first.Repeated {
		t.Fatalf("live token: %+v %v", first, err)
	}
	refused("stored replay", req)
	for name, p := range map[string]domain.Principal{"live token": live, "session": w.admin} {
		again, err := w.commit.Commit(ctx, p, req)
		if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
			t.Fatalf("%s replay: %+v %v", name, again, err)
		}
	}
}

// changeTokenMidRequest makes change through the token store, in its own
// committed transaction, from inside a running commit request. The change
// must not wait for that request: the commit does not lock or read the token
// row after the request started. A change that waits is reported, and the
// request is let go so the test does not hang.
func changeTokenMidRequest(t *testing.T, w *world, id domain.ID, change func(*domain.APIToken)) {
	t.Helper()
	tokens := identity.NewPG(w.pool).Tokens()
	done := make(chan error, 1)
	go func() {
		row, err := tokens.Get(context.Background(), id)
		if err != nil {
			done <- err
			return
		}
		change(&row)
		row.UpdatedAt = time.Now().UTC()
		done <- tokens.Update(context.Background(), row)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the token change waited for the running commit")
	}
}

// A token revoked, or stripped of files:write, after the request was
// authorized does not stop that request: the first write commits, and a stored
// replay returns the stored file. A request that starts after the change is
// refused with the uniform unavailable response and writes nothing.
func TestCommitTokenChangedMidRequestFinishes(t *testing.T) {
	ctx := context.Background()
	changes := map[string]func(*domain.APIToken){
		"revoked":       revoke,
		"scope removed": func(row *domain.APIToken) { row.Scopes = `["files:read"]` },
	}
	for name, change := range changes {
		t.Run(name+" before the first write", func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			caller := issueToken(t, w, w.admin, "files:read", "files:write")
			portabledocumentcommit.SetBeforeWrite(func() error {
				changeTokenMidRequest(t, w, caller.TokenID, change)
				return nil
			})
			t.Cleanup(func() { portabledocumentcommit.SetBeforeWrite(nil) })
			got, err := w.commit.Commit(ctx, caller, req)
			portabledocumentcommit.SetBeforeWrite(nil)
			if err != nil || got.Repeated {
				t.Fatalf("commit authorized at its start: %+v %v", got, err)
			}
			if committedVersion(t, w, w.admin, got.FileID, got.VersionID) != originalBody {
				t.Fatal("the authorized commit did not keep the original bytes")
			}
			stored := count(t, w.pool, `SELECT count(*) FROM files`)
			audits := count(t, w.pool, `SELECT count(*) FROM audit_log`)
			if again, err := w.commit.Commit(ctx, caller, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || again != (portabledocumentcommit.Result{}) {
				t.Fatalf("a new request after the change: %+v %v", again, err)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM audit_log`) != audits {
				t.Fatal("the refused request wrote a file or an audit row")
			}
		})
		t.Run(name+" before a stored replay", func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			first, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil {
				t.Fatal(err)
			}
			caller := issueToken(t, w, w.admin, "files:read", "files:write")
			stored := count(t, w.pool, `SELECT count(*) FROM files`)
			fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
			portabledocumentcommit.SetAuthorizationBarrier(func() {
				changeTokenMidRequest(t, w, caller.TokenID, change)
			})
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
				t.Fatalf("a new request after the change: %+v %v", again, err)
			}
			again, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil || !again.Repeated || again.FileID != first.FileID {
				t.Fatalf("session replay: %+v %v", again, err)
			}
		})
	}
	t.Run("revoked before the concurrent replay", func(t *testing.T) {
		w := newWorld(t)
		if req := w.approve(t); req.Revision == "" {
			t.Fatal("approval missing")
		}
		caller := issueToken(t, w, w.admin, "files:write")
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
		sessionDone := make(chan outcome, 1)
		tokenDone := make(chan outcome, 1)
		go func() {
			imported, err := w.env.Service().ImportPortableOriginal(context.Background(), w.admin, w.replayOriginal(w.admin), bytes.NewReader([]byte(originalBody)))
			sessionDone <- outcome{imported, err}
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("the first import did not reach its inserted row")
		}
		go func() {
			imported, err := w.env.Service().ImportPortableOriginal(context.Background(), caller, w.replayOriginal(caller), bytes.NewReader([]byte(originalBody)))
			tokenDone <- outcome{imported, err}
		}()
		waitForLock(t, w.pool, "%INSERT INTO portable_document_provenance%")
		changeToken(t, w, caller.TokenID, revoke)
		close(release)
		session := <-sessionDone
		if session.err != nil || session.imported.Repeated || session.imported.File.ID == "" {
			t.Fatalf("session import: %+v %v", session.imported, session.err)
		}
		loser := <-tokenDone
		if loser.err != nil || !loser.imported.Repeated || loser.imported.File.ID != session.imported.File.ID {
			t.Fatalf("concurrent replay authorized at its start: %+v %v", loser.imported, loser.err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
			t.Fatal("the concurrent replay wrote a second file")
		}
	})
}

// A revocation that arrives while the commit's file transaction is open does
// not wait for it: the commit holds no lock on the token row. The request,
// authorized at its start, still commits and keeps the original. The token is
// refused on the next request; a session still replays.
func TestCommitTokenRevocationDoesNotWaitForTheCommit(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	caller := issueToken(t, w, w.admin, "files:write")
	portabledocumentcommit.SetAuthorizationBarrier(func() {
		changeTokenMidRequest(t, w, caller.TokenID, revoke)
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
	if count(t, w.pool, `SELECT count(*) FROM api_tokens WHERE id = $1 AND revoked_at IS NOT NULL`, string(caller.TokenID)) != 1 {
		t.Fatal("the revocation did not apply")
	}
	if _, err := w.commit.Commit(ctx, caller, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
		t.Fatalf("revoked token on a new request: %v", err)
	}
	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != got.FileID {
		t.Fatalf("session replay: %+v %v", again, err)
	}
}
