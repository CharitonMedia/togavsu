package files_test

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
)

func bearer(p domain.Principal, scopes ...string) domain.Principal {
	p.Source = domain.SourceAPIToken
	p.Scopes = scopes
	return p
}

// An administrator's API token without files:write cannot commit an approved
// original or receive a replay of one, and gets the same unavailable response
// as any unauthorized caller whatever the approval state. A token with
// files:write commits and replays. A signed-in administrator is unchanged.
func TestCommitBearerTokenNeedsFilesWrite(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	insufficient := map[string]domain.Principal{
		"no scopes":   bearer(w.admin),
		"read only":   bearer(w.admin, "files:read"),
		"other write": bearer(w.admin, "files:read", "files:share", "notes:write"),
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
		if err := w.approval.AuthorizeCommit(ctx, p, w.admin.UserID, string(w.env.OpenMatter()), string(w.folder)); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
			t.Errorf("authorize commit, %s: %v", name, err)
		}
	}
	assertNoFile(t, w)
	if count(t, w.pool, `SELECT count(*) FROM audit_log`) != audits {
		t.Fatal("a refused token recorded an audit row")
	}

	writer := bearer(w.admin, "files:read", "files:write")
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
