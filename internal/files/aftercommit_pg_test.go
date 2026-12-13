package files

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
)

// objects counts the stored objects on the local disk backend.
func (e *env) objects() int {
	e.t.Helper()
	n := 0
	err := filepath.WalkDir(e.root+"/local", func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			n++
		}
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// A Create inside an enclosing transaction (the core's Idempotency-Key transaction for
// createPleading) holds Doc Tender's version callback until that transaction commits,
// and a rollback leaves no row, no callback and no stored object.
func TestPGAfterCommitHoldsCreateUntilTheEnclosingCommit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	before := e.objects()

	// The enclosing transaction fails after Create.
	inner, finish := AfterCommit(ctx)
	failed := errors.New("synthetic failure after create")
	err := audit.WithTx(inner, e.pool, func(ctx context.Context) error {
		if _, err := e.svc.Create(ctx, e.staff, NewFile{Name: "Rolled back.docx", MatterID: e.open, Source: "editor", How: "editor"}, strings.NewReader("synthetic"), 9); err != nil {
			return err
		}
		if len(e.versions) != 0 {
			t.Fatal("the version callback ran before the enclosing transaction committed")
		}
		return failed
	})
	finish(err)
	if !errors.Is(err, failed) {
		t.Fatalf("enclosing transaction: %v", err)
	}
	if len(e.versions) != 0 || e.objects() != before {
		t.Fatalf("after a rollback: %d callbacks, %d objects (was %d)", len(e.versions), e.objects(), before)
	}
	var rows int
	if err := e.pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM files WHERE name = 'Rolled back.docx'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rolled back file rows = %d (%v)", rows, err)
	}

	// The enclosing transaction commits: the callback runs once, after the commit.
	inner, finish = AfterCommit(ctx)
	var f FileView
	err = audit.WithTx(inner, e.pool, func(ctx context.Context) error {
		var err error
		f, err = e.svc.Create(ctx, e.staff, NewFile{Name: "Committed.docx", MatterID: e.open, Source: "editor", How: "editor"}, strings.NewReader("synthetic"), 9)
		if err == nil && len(e.versions) != 0 {
			t.Fatal("the version callback ran before the enclosing transaction committed")
		}
		return err
	})
	finish(err)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.versions) != 1 || e.versions[0].FileID != f.ID || len(e.versionErrs) != 0 {
		t.Fatalf("after the commit: callbacks %+v, errors %v", e.versions, e.versionErrs)
	}
	if e.objects() != before+1 {
		t.Fatalf("after the commit: %d objects, want %d", e.objects(), before+1)
	}
}
