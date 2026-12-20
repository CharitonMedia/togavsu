package portableimport

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A writer that holds HoldEvidenceAndScope reads the staged archive, the
// association, the current evidence revision, and the acknowledged evidence
// record without another lock. A newer evidence revision shows as a current
// revision that no longer matches the association. Cancellation waits for the
// hold, and the next held read reports it. Synthetic records only.
func TestReadHeldImportSeesCurrentEvidenceAndWaitsForCancel(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	raw := markerArchiveBytes(t, repo, scope)
	if _, err := repo.ConfirmBinding(ctx, scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, func(string, Association) error { return nil }, nil, nil); err != nil {
		t.Fatal(err)
	}

	unhold, err := repo.HoldEvidenceAndScope(scope, assoc.EvidenceReference)
	if err != nil {
		t.Fatal(err)
	}
	held, err := repo.ReadHeldImport(scope, assoc.EvidenceReference)
	unhold()
	if err != nil || held.Cancelled || !held.AssociationOK || !held.CurrentOK || !held.EvidenceOK {
		t.Fatalf("held %+v %v", held, err)
	}
	if held.CurrentRevision != assoc.EvidenceRevision || held.Association.EvidenceRevision != assoc.EvidenceRevision ||
		held.Evidence.DatasetID != assoc.DatasetID || held.SnapshotDigest != assoc.ArchiveDigest || !bytes.Equal(held.Snapshot, raw) {
		t.Fatalf("held view %+v", held)
	}

	next := Evidence{
		FirmID: scope.Owner, Reference: assoc.EvidenceReference, Revision: "rev-2",
		Namespace: assoc.Namespace, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID,
	}
	if err := repo.SaveEvidence(ctx, next); err != nil {
		t.Fatal(err)
	}
	unhold, err = repo.HoldEvidenceAndScope(scope, assoc.EvidenceReference)
	if err != nil {
		t.Fatal(err)
	}
	held, err = repo.ReadHeldImport(scope, assoc.EvidenceReference)
	if err != nil || held.CurrentRevision != "rev-2" || held.Association.EvidenceRevision != assoc.EvidenceRevision {
		unhold()
		t.Fatalf("superseded evidence %+v %v", held, err)
	}

	cancelled := make(chan error, 1)
	go func() { cancelled <- repo.Cancel(ctx, scope) }()
	select {
	case err := <-cancelled:
		unhold()
		t.Fatalf("cancellation did not wait for the hold: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	unhold()
	if err := <-cancelled; err != nil {
		t.Fatal(err)
	}
	unhold, err = repo.HoldEvidenceAndScope(scope, assoc.EvidenceReference)
	if err != nil {
		t.Fatal(err)
	}
	held, err = repo.ReadHeldImport(scope, assoc.EvidenceReference)
	unhold()
	if err != nil || !held.Cancelled || held.Snapshot != nil || held.AssociationOK {
		t.Fatalf("after cancel %+v %v", held, err)
	}
}

// An evidence record whose stored bytes no longer authenticate is not
// evidence: the held read fails closed instead of reporting it intact.
func TestReadHeldImportRefusesDamagedEvidence(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	if _, err := repo.ConfirmBinding(ctx, scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, func(string, Association) error { return nil }, nil, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo.evidenceDir(scope.Owner, assoc.EvidenceReference), idHash(assoc.EvidenceRevision))
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)-1] ^= 0xff
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	unhold, err := repo.HoldEvidenceAndScope(scope, assoc.EvidenceReference)
	if err != nil {
		t.Fatal(err)
	}
	defer unhold()
	held, err := repo.ReadHeldImport(scope, assoc.EvidenceReference)
	if err == nil && held.EvidenceOK {
		t.Fatalf("damaged evidence read as intact: %+v", held)
	}
	if _, err := repo.ReadHeldImport(scope, "other-reference"); err == nil {
		t.Fatal("a held read for another evidence reference was accepted")
	}
}

// markerArchiveBytes is the archive stagedAssociation staged for scope.
func markerArchiveBytes(t *testing.T, repo *Repository, scope Scope) []byte {
	t.Helper()
	snapshot, _, err := repo.OpenSnapshot(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
