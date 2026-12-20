package files

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// loseCommitReplyOnce makes the next COMMIT that succeeds report a lost
// reply, as a broken connection after PostgreSQL committed would. lookup, when
// not nil, replaces the reconciliation lookup's result.
func loseCommitReplyOnce(t *testing.T, lookup error) *bool {
	t.Helper()
	lost := false
	commitReplyFault = func(err error) error {
		if err == nil && !lost {
			lost = true
			return errors.New("synthetic: the commit reply was lost")
		}
		return err
	}
	if lookup != nil {
		reconcileFault = func() error { return lookup }
	}
	t.Cleanup(func() { commitReplyFault, reconcileFault = nil, nil })
	return &lost
}

// SaveVersion settles its own COMMIT as create does. A lost reply whose
// lookup fails keeps the new bytes, sends no notice, and says the version may
// be stored; it is. A lost reply whose lookup finds the version reports it
// saved and notifies once. Synthetic bytes only.
func TestPGSaveVersionTellsLostReplyFromRollback(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f, err := e.svc.Create(ctx, e.staff, NewFile{Name: "Base.txt", MatterID: e.open}, strings.NewReader("synthetic"), 9)
	if err != nil {
		t.Fatal(err)
	}
	versions := func() int {
		var n int
		if err := e.pool.QueryRowContext(ctx, `SELECT count(*) FROM file_versions WHERE file_id = $1`, string(f.ID)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before, notices := e.objects(), len(e.versions)

	lost := loseCommitReplyOnce(t, errors.New("synthetic: the lookup failed"))
	_, err = e.svc.SaveVersion(ctx, e.staff, f.ID, strings.NewReader("synthetic v2"), 12, SaveOptions{})
	commitReplyFault, reconcileFault = nil, nil
	if !*lost || !errors.Is(err, ErrCommitUnknown) {
		t.Fatalf("unknown outcome: lost=%t %v", *lost, err)
	}
	if versions() != 2 || e.objects() != before+1 || len(e.versions) != notices {
		t.Fatalf("unknown outcome deleted bytes or notified: versions=%d objects=%d (was %d) notices=%d", versions(), e.objects(), before, len(e.versions))
	}

	lost = loseCommitReplyOnce(t, nil)
	saved, err := e.svc.SaveVersion(ctx, e.staff, f.ID, strings.NewReader("synthetic v3"), 12, SaveOptions{})
	commitReplyFault = nil
	if !*lost || err != nil || saved.Number != 3 {
		t.Fatalf("reconciled commit: lost=%t %+v %v", *lost, saved, err)
	}
	if versions() != 3 || e.objects() != before+2 || len(e.versions) != notices+1 {
		t.Fatalf("reconciled commit: versions=%d objects=%d notices=%d", versions(), e.objects(), len(e.versions))
	}
}

// The portable history import keeps every staged original when its own
// COMMIT reply is lost and cannot be reconciled, and a retry of the same
// source replays the stored history without staging the bytes again. A
// certain rollback still removes every staged original. The dataset ID has
// inner spaces, as an administrator may confirm one. Synthetic bytes only.
func TestPGPortableHistoryKeepsOriginalsOnUnknownCommit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	bodies := map[string]string{"ver-1": "synthetic history one", "ver-2": "synthetic history two"}
	in := PortableHistory{
		Name: "History.pdf", MatterID: e.open, InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "Firm Export",
		SourceFileID: "file-h", ArchiveSHA256: shaHex([]byte("synthetic archive")),
		Versions: []PortableHistoryVersion{
			{MediaType: "application/pdf", Size: int64(len(bodies["ver-1"])), SHA256: shaHex([]byte(bodies["ver-1"])), SourceVersionID: "ver-1", SourceVersionNumber: 1},
			{MediaType: "application/pdf", Size: int64(len(bodies["ver-2"])), SHA256: shaHex([]byte(bodies["ver-2"])), SourceVersionID: "ver-2", SourceVersionNumber: 2},
		},
	}
	open := func(id string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(bodies[id])), nil }
	provenance := func() int {
		var n int
		if err := e.pool.QueryRowContext(ctx, `SELECT count(*) FROM portable_document_provenance WHERE source_file_id = 'file-h'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before, notices := e.objects(), len(e.versions)

	failed := in
	failed.SourceFileID = "file-rolled-back"
	portableImportFault = func() error { return errors.New("synthetic: the history body failed") }
	_, err := e.svc.ImportPortableHistory(ctx, e.staff, failed, open)
	portableImportFault = nil
	if err == nil || errors.Is(err, ErrCommitUnknown) || e.objects() != before {
		t.Fatalf("certain rollback: objects=%d (was %d) %v", e.objects(), before, err)
	}

	lost := loseCommitReplyOnce(t, errors.New("synthetic: the lookup failed"))
	_, err = e.svc.ImportPortableHistory(ctx, e.staff, in, open)
	commitReplyFault, reconcileFault = nil, nil
	if !*lost || !errors.Is(err, ErrCommitUnknown) {
		t.Fatalf("unknown outcome: lost=%t %v", *lost, err)
	}
	if provenance() != 1 || e.objects() != before+2 || len(e.versions) != notices {
		t.Fatalf("unknown outcome: provenance=%d objects=%d (was %d) notices=%d", provenance(), e.objects(), before, len(e.versions))
	}
	again, err := e.svc.ImportPortableHistory(ctx, e.staff, in, open)
	if err != nil || !again.Repeated || len(again.Versions) != 2 || e.objects() != before+2 || provenance() != 1 {
		t.Fatalf("retry after an unknown outcome: %+v %v objects=%d", again, err, e.objects())
	}
}
