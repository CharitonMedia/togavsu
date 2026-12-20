package files

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// An ordinary upload keeps its behavior. Cancelled after the body finished
// and before COMMIT, it rolls back for certain: no row, no stored object, no
// notice, and not reported as unknown. A commit whose reply is lost and
// cannot be reconciled keeps its bytes, sends no notice, and says the file
// may be stored. The next upload commits and notifies once.
func TestPGCreateTellsRollbackFromUnknownCommit(t *testing.T) {
	e := newEnv(t)
	before := e.objects()
	upload := func(ctx context.Context, name string) (FileView, error) {
		return e.svc.Create(ctx, e.staff, NewFile{Name: name, MatterID: e.open}, strings.NewReader("synthetic"), 9)
	}
	rows := func(name string) int {
		var n int
		if err := e.pool.QueryRowContext(context.Background(), `SELECT count(*) FROM files WHERE name = $1`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	notices := func() int {
		e.versionMu.Lock()
		defer e.versionMu.Unlock()
		return len(e.versions)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	commitBoundaryFault = cancel
	t.Cleanup(func() { commitBoundaryFault = nil })
	_, err := upload(ctx, "Cancelled.txt")
	commitBoundaryFault = nil
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrCommitUnknown) {
		t.Fatalf("cancelled before COMMIT: %v", err)
	}
	if rows("Cancelled.txt") != 0 || e.objects() != before || notices() != 0 {
		t.Fatalf("a rollback before COMMIT left rows=%d objects=%d (was %d) notices=%d", rows("Cancelled.txt"), e.objects(), before, notices())
	}

	lost := false
	commitReplyFault = func(err error) error {
		if err == nil && !lost {
			lost = true
			return errors.New("synthetic: the commit reply was lost")
		}
		return err
	}
	reconcileFault = func() error { return errors.New("synthetic: the lookup failed") }
	t.Cleanup(func() { commitReplyFault, reconcileFault = nil, nil })
	_, err = upload(context.Background(), "Unknown.txt")
	commitReplyFault, reconcileFault = nil, nil
	if !lost || !errors.Is(err, ErrCommitUnknown) {
		t.Fatalf("unknown outcome: lost=%t %v", lost, err)
	}
	if rows("Unknown.txt") != 1 || e.objects() != before+1 || notices() != 0 {
		t.Fatalf("unknown outcome: rows=%d objects=%d notices=%d", rows("Unknown.txt"), e.objects(), notices())
	}

	f, err := upload(context.Background(), "Normal.txt")
	if err != nil {
		t.Fatal(err)
	}
	e.versionMu.Lock()
	got := append([]VersionCreated(nil), e.versions...)
	errs := len(e.versionErrs)
	e.versionMu.Unlock()
	if len(got) != 1 || got[0].FileID != f.ID || errs != 0 || e.objects() != before+2 {
		t.Fatalf("normal upload: notices %+v errors=%d objects=%d", got, errs, e.objects())
	}
}
