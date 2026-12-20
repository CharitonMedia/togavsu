package portableimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOverlapHoldBlocksPreviousCoreEvidenceWriter(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	scope := Scope{Owner: repo.InstallationID(), Job: "overlap-job"}
	assoc := stagedAssociation(t, repo, scope)
	peer, err := OpenRepositoryWithInstallationID(repo.root, repo.key, "previous-install")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := repo.HoldOverlapEvidenceAndScope(scope, assoc.EvidenceReference, peer)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(unlock)
	defer release()

	waiting := make(chan struct{}, 1)
	restore := SetLockWaitObserver(func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	})
	defer restore()
	written := make(chan error, 1)
	go func() {
		written <- peer.SaveEvidence(ctx, Evidence{
			FirmID: peer.InstallationID(), Reference: assoc.EvidenceReference, Revision: "rev-2",
			Namespace: assoc.Namespace, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID,
		})
	}()
	select {
	case <-waiting:
	case err := <-written:
		t.Fatalf("previous core wrote without waiting for the commit: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("previous core did not reach the evidence lock")
	}
	release()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("previous core could not publish after the commit released its locks")
	}
}

func TestRegisterNewerAuditedEvidenceOnOlderVolume(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	evidence := Evidence{
		FirmID: repo.InstallationID(), Reference: "restore-evidence", Revision: "rev-a",
		Namespace: "legacy", SourceSystem: "export", DatasetID: "dataset",
		Payload: []byte("original evidence"),
	}
	if err := repo.SaveEvidence(ctx, evidence); err != nil {
		t.Fatal(err)
	}
	newer := evidence
	newer.Revision = "rev-b"
	newer.Payload = []byte("newer evidence")
	if err := repo.RestoreEvidencePointer(ctx, newer, evidence.Revision, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveEvidenceWithAudit(ctx, newer, func(_ bool, previous string) error {
		if previous != evidence.Revision {
			t.Fatalf("previous revision = %q, want %q", previous, evidence.Revision)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if current, ok, err := repo.CurrentEvidenceRevision(ctx, newer.FirmID, newer.Reference); err != nil || !ok || current != newer.Revision {
		t.Fatalf("current revision = %q, found %t: %v", current, ok, err)
	}
	replacement := newStagingRepo(t)
	evidence.FirmID, newer.FirmID = replacement.InstallationID(), replacement.InstallationID()
	if err := replacement.SaveEvidence(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := replacement.RestoreEvidencePointer(ctx, evidence, newer.Revision, false); err != nil {
		t.Fatal(err)
	}
	if current, ok, err := replacement.CurrentEvidenceRevision(ctx, evidence.FirmID, evidence.Reference); err != nil || !ok || current != evidence.Revision {
		t.Fatalf("restored revision = %q, found %t: %v", current, ok, err)
	}
}

func TestRestoreVerifiedEvidenceWithMatchingInstallMarker(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	current := Evidence{FirmID: testScope().Owner, Reference: "ref-1", Revision: "rev-1",
		Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "verified-dataset"}
	if err := repo.SaveEvidence(ctx, current); err != nil {
		t.Fatal(err)
	}
	next := current
	next.Revision = "rev-2"
	if err := repo.writeInstalling(next.FirmID, next.Reference, next.Revision, current.Revision); err != nil {
		t.Fatal(err)
	}
	active := func(string) (bool, error) { return false, nil }
	unrelated := next
	unrelated.Revision = "rev-3"
	if err := repo.RestoreEvidenceFromHistory(ctx, unrelated, current.Revision, true, active); !errors.Is(err, ErrAssociationConflict) {
		t.Fatalf("restoring unrelated evidence with an active marker: %v", err)
	}
	if err := repo.RestoreEvidenceFromHistory(ctx, next, current.Revision, true, active); err != nil {
		t.Fatalf("restoring the verified revision with its saved marker: %v", err)
	}
	if revision, ok, err := repo.CurrentEvidenceRevision(ctx, next.FirmID, next.Reference); err != nil || !ok || revision != next.Revision {
		t.Fatalf("restored pointer = %q, found %t: %v", revision, ok, err)
	}
	if err := repo.writeInstalling(next.FirmID, next.Reference, next.Revision, current.Revision); err != nil {
		t.Fatal(err)
	}
	// The retained snapshot predates marker removal, but the database has
	// already published both the retained current revision and its successor.
	if err := repo.RestoreEvidenceFromHistory(ctx, unrelated, next.Revision, true, active); err != nil {
		t.Fatalf("advance past the marker for the already-published current revision: %v", err)
	}
	if revision, ok, err := repo.CurrentEvidenceRevision(ctx, next.FirmID, next.Reference); err != nil || !ok || revision != unrelated.Revision {
		t.Fatalf("successor pointer = %q, found %t: %v", revision, ok, err)
	}
}

func TestCancelRequiresInactiveUnauditedApproval(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	seal := ContactApproval{
		FirmID: scope.Owner, JobID: scope.Job, Revision: assoc.ArchiveDigest, ArchiveDigest: assoc.ArchiveDigest,
		ProfileID: assoc.ProfileID, Namespace: assoc.Namespace, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID,
		EvidenceReference: assoc.EvidenceReference, EvidenceRevision: assoc.EvidenceRevision, AdministratorID: assoc.AdministratorID,
		OperationID: "approval-operation", IntentAuditID: "approval-intent", OutcomeAuditID: "approval-outcome",
		FormatVersion: "1", SchemaSHA256: assoc.ArchiveDigest, TableVersion: "1",
		Contacts: []ApprovedContact{{SourceID: "c1", ProjectionSHA256: assoc.ArchiveDigest, Disposition: "inserted", ExportIDs: []string{"export-1"}}},
	}
	if err := repo.writeContactPending(scope, seal); err != nil {
		t.Fatal(err)
	}
	if err := repo.CancelWithApprovalHistory(ctx, scope, func(context.Context, string, string) (bool, error) {
		return false, nil
	}, nil); !errors.Is(err, ErrApprovalAuditPending) {
		t.Fatalf("cancellation removed an active pending approval: %v", err)
	}
	if err := repo.publishContactPending(scope, seal); err != nil {
		t.Fatal(err)
	}
	if err := repo.CancelWithApprovalHistory(ctx, scope, func(context.Context, string, string) (bool, error) {
		return false, nil
	}, nil); !errors.Is(err, ErrApprovalAuditPending) {
		t.Fatalf("cancellation with an active approval intent: %v", err)
	}
	if err := writeStamp(repo.scopePath(scope), fileContactApprovalAudited, "audited", repo.clock()); err != nil {
		t.Fatal(err)
	}
	if err := repo.CancelWithApprovalHistory(ctx, scope, func(context.Context, string, string) (bool, error) {
		return false, nil
	}, nil); !errors.Is(err, ErrApprovalAuditPending) {
		t.Fatalf("cancellation trusted a stamp without an active outcome: %v", err)
	}
	dir := repo.scopePath(scope)
	if err := writeStamp(dir, fileCancelled, stateCancelled, repo.clock()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, filePublished)); err != nil {
		t.Fatal(err)
	}
	if err := repo.CancelWithApprovalHistory(ctx, scope, func(context.Context, string, string) (bool, error) {
		t.Fatal("attempted to verify a seal without its snapshot")
		return false, nil
	}, func(context.Context) (bool, error) { return true, nil }); err != nil {
		t.Fatalf("cancellation retry with all approval intents closed: %v", err)
	}
	if _, err := repo.Resume(ctx, scope); !errors.Is(err, ErrCancelled) {
		t.Fatalf("resume after cancellation: %v", err)
	}
}

func TestRecoveredPublicationSyncsBeforeOutcome(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	var phases []string
	phase := func(name string, _ Association) error {
		phases = append(phases, name)
		return nil
	}
	if _, err := repo.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, phase, nil, nil); err != nil {
		t.Fatal(err)
	}
	previous := persistDir
	t.Cleanup(func() { persistDir = previous })
	scopeDir := repo.scopePath(scope)
	persistDir = func(dir string) error {
		if dir == scopeDir {
			return errors.New("sync stopped")
		}
		return previous(dir)
	}
	phases = nil
	_, err := repo.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, phase, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "sync stopped") || len(phases) != 0 {
		t.Fatalf("err %v phases %v", err, phases)
	}
	if _, ok, err := repo.Association(context.Background(), scope); err == nil || ok || !strings.Contains(err.Error(), "sync stopped") {
		t.Fatalf("association ok %v err %v", ok, err)
	}
	persistDir = previous
	phases = nil
	if _, err := repo.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, phase, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(phases) != 1 || phases[0] != AssociationPhaseOutcome {
		t.Fatalf("phases %v", phases)
	}
	if _, ok, err := repo.Association(context.Background(), scope); err != nil || !ok {
		t.Fatalf("association ok %v err %v", ok, err)
	}
}

func TestTornPendingOperationIsReplaced(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	pending := filepath.Join(repo.scopePath(scope), fileBindingPending)
	if err := os.WriteFile(pending, []byte("torn-pending-operation"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := durableWrite
	t.Cleanup(func() { durableWrite = previous })
	durableWrite = func(path string, data []byte) error {
		if strings.Contains(filepath.Base(path), fileBindingPending) {
			return errors.New("disk full")
		}
		return previous(path, data)
	}
	if _, err := repo.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, func(string, Association) error {
		t.Fatal("audit ran before a durable pending file")
		return nil
	}, nil, nil); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatal(err)
	}
	if _, err := os.Stat(pending); !os.IsNotExist(err) {
		t.Fatal("partial pending file remained", err)
	}
	if _, err := os.Stat(pending + stampPartialExt); !os.IsNotExist(err) {
		t.Fatal("partial temp file remained", err)
	}
	durableWrite = previous
	if err := os.WriteFile(pending, []byte("torn-pending-operation"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, func(string, Association) error { return nil }, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, ok, err := repo.Association(context.Background(), scope)
	if err != nil || !ok || got.OperationID != assoc.OperationID || got.EvidenceRevision != assoc.EvidenceRevision {
		t.Fatalf("association %+v ok %v err %v", got, ok, err)
	}
	raw, err := os.ReadFile(filepath.Join(repo.scopePath(scope), fileBinding))
	if err != nil || bytes.Contains(raw, []byte("torn-pending-operation")) {
		t.Fatal("published file kept the torn bytes")
	}
}

func TestInterruptedPendingRetriesAfterReopen(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	previous := durableWrite
	t.Cleanup(func() { durableWrite = previous })
	durableWrite = func(path string, data []byte) error {
		if strings.Contains(filepath.Base(path), fileBindingPending) {
			return errors.New("disk full")
		}
		return previous(path, data)
	}
	if _, err := repo.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, func(string, Association) error {
		t.Fatal("intent was recorded before the pending file was installed")
		return nil
	}, nil, nil); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatal(err)
	}
	durableWrite = previous
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, func(string, Association) error { return nil }, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, ok, err := reopened.Association(context.Background(), scope)
	if err != nil || !ok || got.OperationID != assoc.OperationID {
		t.Fatalf("association %+v ok %v err %v", got, ok, err)
	}
}

func TestStalePendingAllowsTheCurrentRevision(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	previous := beforeAssociationPublish
	t.Cleanup(func() { beforeAssociationPublish = previous })
	beforeAssociationPublish = func() error { return errors.New("publish stopped") }
	if _, err := repo.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, func(string, Association) error { return nil }, nil, nil); err == nil || !strings.Contains(err.Error(), "publish stopped") {
		t.Fatal(err)
	}
	beforeAssociationPublish = previous
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	next := Evidence{
		FirmID: scope.Owner, Reference: assoc.EvidenceReference, Revision: "rev-2",
		Namespace: assoc.Namespace, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID,
	}
	if err := reopened.SaveEvidence(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	var phases []string
	phase := func(name string, got Association) error {
		phases = append(phases, name+":"+got.EvidenceRevision)
		return nil
	}
	if _, err := reopened.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, assoc.EvidenceRevision, assoc, phase, nil, nil); !errors.Is(err, ErrEvidenceNotCurrent) {
		t.Fatal(err)
	}
	if len(phases) != 1 || phases[0] != AssociationPhaseAbandoned+":"+assoc.EvidenceRevision {
		t.Fatalf("stale pending phases %v", phases)
	}
	assoc.EvidenceRevision = next.Revision
	assoc.OperationID = "operation-2"
	assoc.IntentAuditID = "intent-2"
	assoc.OutcomeAuditID = "outcome-2"
	if _, err := reopened.ConfirmBinding(context.Background(), scope, assoc.EvidenceReference, next.Revision, assoc, phase, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, ok, err := reopened.Association(context.Background(), scope)
	if err != nil || !ok || got.EvidenceRevision != next.Revision || got.OperationID != "operation-2" {
		t.Fatalf("association %+v ok %v err %v", got, ok, err)
	}
}

func TestTruncatedUnpublishedEvidenceRecoversAndCorruptProfileFailsClosed(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	evidence := Evidence{
		FirmID: scope.Owner, Reference: "evidence-1", Revision: "rev-1",
		Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "verified-dataset",
	}
	interrupted := errors.New("evidence installation interrupted before publication")
	previous := beforeEvidenceCurrent
	t.Cleanup(func() { beforeEvidenceCurrent = previous })
	beforeEvidenceCurrent = func() error { return interrupted }
	if err := repo.SaveEvidence(context.Background(), evidence); !errors.Is(err, interrupted) {
		t.Fatalf("interrupted installation returned %v", err)
	}
	beforeEvidenceCurrent = previous
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.SaveEvidence(context.Background(), evidence); err != nil {
		t.Fatal(err)
	}
	current, ok, err := reopened.CurrentEvidenceRevision(context.Background(), evidence.FirmID, evidence.Reference)
	if err != nil || !ok || current != evidence.Revision {
		t.Fatalf("current %s ok %v err %v", current, ok, err)
	}
	revision := filepath.Join(repo.evidenceDir(evidence.FirmID, evidence.Reference), idHash(evidence.Revision))
	brokenRevision := []byte("torn-evidence-revision")
	if err := os.WriteFile(revision, brokenRevision, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reopened.SaveEvidence(context.Background(), evidence); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("damaged revision returned %v", err)
	}
	if gotRevision, err := os.ReadFile(revision); err != nil || !bytes.Equal(gotRevision, brokenRevision) {
		t.Fatal("damaged evidence revision was replaced", err)
	}
	profile := Profile{FirmID: scope.Owner, ID: "profile-1", Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "verified-dataset"}
	profilePath := repo.profilePath(profile.FirmID, profile.ID)
	previousRename := beforeSealRename
	t.Cleanup(func() { beforeSealRename = previousRename })
	beforeSealRename = func(path string) error {
		if path == profilePath {
			return errors.New("profile rename stopped")
		}
		return nil
	}
	if err := repo.SaveProfile(context.Background(), profile); err == nil || !strings.Contains(err.Error(), "profile rename stopped") {
		t.Fatal(err)
	}
	if _, err := os.Stat(profilePath); !os.IsNotExist(err) {
		t.Fatal("interrupted profile install left a final file", err)
	}
	beforeSealRename = previousRename
	if err := repo.SaveProfile(context.Background(), profile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte("torn-profile"), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err = OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	other := profile
	other.Namespace = "other.namespace"
	if err := reopened.SaveProfile(context.Background(), other); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("replacement profile returned %v, want corruption error", err)
	}
	profileBytes, err := os.ReadFile(profilePath)
	if err != nil || !bytes.Equal(profileBytes, []byte("torn-profile")) {
		t.Fatalf("registration changed the corrupt profile: %v", err)
	}
}

func TestRegistrationCannotReplaceCorruptCurrentEvidence(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	evidence, ok, err := repo.Evidence(ctx, scope.Owner, assoc.EvidenceReference, assoc.EvidenceRevision)
	if err != nil || !ok {
		t.Fatalf("read evidence: %v, found %v", err, ok)
	}
	path := filepath.Join(repo.evidenceDir(evidence.FirmID, evidence.Reference), idHash(evidence.Revision))
	broken := []byte("torn current revision")
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	evidence.DatasetID = "different-dataset"
	if err := reopened.SaveEvidence(ctx, evidence); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("replacement returned %v, want corruption error", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, broken) {
		t.Fatalf("registration changed the current revision: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := reopened.SaveEvidence(ctx, evidence); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("recreating current evidence returned %v, want corruption error", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registration recreated the missing current revision: %v", err)
	}
}

func TestRegistrationCannotRecreateMissingSupersededEvidence(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	first := Evidence{
		FirmID: testScope().Owner, Reference: "evidence", Revision: "rev-1",
		Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "verified-dataset",
	}
	for _, revision := range []string{"rev-1", "rev-2", "rev-3"} {
		evidence := first
		evidence.Revision = revision
		if err := repo.SaveEvidence(ctx, evidence); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	for _, revision := range []string{"rev-1", "rev-2"} {
		path := filepath.Join(repo.evidenceDir(first.FirmID, first.Reference), idHash(revision))
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		replacement := first
		replacement.Revision, replacement.DatasetID = revision, "replacement-dataset"
		if err := reopened.SaveEvidence(ctx, replacement); !errors.Is(err, ErrEvidenceNotCurrent) {
			t.Fatalf("recreating %s returned %v, want superseded error", revision, err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("registration recreated %s: %v", revision, err)
		}
	}
	current, ok, err := reopened.CurrentEvidenceRevision(ctx, first.FirmID, first.Reference)
	if err != nil || !ok || current != "rev-3" {
		t.Fatalf("current = %q, found %v, err %v", current, ok, err)
	}
}

func TestPendingBindingCannotBeSupersededByAnotherEvidenceReference(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	scope := testScope()
	first := stagedAssociation(t, repo, scope)
	interrupted := errors.New("intent interrupted")
	if _, err := repo.ConfirmBinding(ctx, scope, first.EvidenceReference, first.EvidenceRevision, first,
		func(string, Association) error { return interrupted }, nil, nil); !errors.Is(err, interrupted) {
		t.Fatalf("first confirmation: %v", err)
	}

	other := first
	other.EvidenceReference, other.EvidenceRevision = "evidence-2", "rev-2"
	other.OperationID, other.IntentAuditID, other.OutcomeAuditID = "operation-2", "intent-2", "outcome-2"
	if err := repo.SaveEvidence(ctx, Evidence{
		FirmID: scope.Owner, Reference: other.EvidenceReference, Revision: other.EvidenceRevision,
		Namespace: other.Namespace, SourceSystem: other.SourceSystem, DatasetID: other.DatasetID,
	}); err != nil {
		t.Fatal(err)
	}
	record := func(string, Association) error { return nil }
	if _, err := repo.ConfirmBinding(ctx, scope, other.EvidenceReference, other.EvidenceRevision, other, record, nil, nil); !errors.Is(err, ErrAssociationConflict) {
		t.Fatalf("confirmation with unrelated evidence: %v", err)
	}
	got, err := repo.ConfirmBinding(ctx, scope, first.EvidenceReference, first.EvidenceRevision, first, record, nil, nil)
	if err != nil || got != first {
		t.Fatalf("recovered original confirmation %+v: %v", got, err)
	}
}

func TestRegistrationRetriesSyncExistingAncestorEntries(t *testing.T) {
	ctx := context.Background()
	profile := Profile{FirmID: "firm", ID: "profile", Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "verified-dataset"}
	evidence := Evidence{
		FirmID: profile.FirmID, Reference: "evidence", Revision: "rev-1",
		Namespace: profile.Namespace, SourceSystem: "verified-system", DatasetID: "verified-dataset",
	}
	for _, tc := range []struct {
		name   string
		save   func(*Repository) error
		read   func(*Repository) error
		target func(*Repository) string
	}{
		{
			name: "shallow-profile",
			save: func(repo *Repository) error { return repo.SaveProfile(ctx, profile) },
			read: func(repo *Repository) error {
				got, ok, err := repo.Profile(ctx, profile.FirmID, profile.ID)
				if err != nil || !ok || got != profile {
					return errors.New("profile was not readable after the ancestor sync")
				}
				return nil
			},
			target: func(repo *Repository) string {
				return filepath.Join(repo.root, dirProfiles)
			},
		},
		{
			name: "nested-evidence",
			save: func(repo *Repository) error { return repo.SaveEvidence(ctx, evidence) },
			read: func(repo *Repository) error {
				got, ok, err := repo.Evidence(ctx, evidence.FirmID, evidence.Reference, evidence.Revision)
				if err != nil || !ok || got.Revision != evidence.Revision {
					return errors.New("evidence was not readable after the ancestor sync")
				}
				return nil
			},
			target: func(repo *Repository) string {
				return filepath.Join(repo.root, dirEvidence, idHash(evidence.FirmID))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newStagingRepo(t)
			syncFailure := errors.New("ancestor sync failed")
			previous := persistDir
			t.Cleanup(func() { persistDir = previous })
			persistDir = func(dir string) error {
				if dir == tc.target(repo) {
					return syncFailure
				}
				return previous(dir)
			}
			if err := tc.save(repo); !errors.Is(err, syncFailure) {
				t.Fatalf("first install returned %v, want ancestor sync failure", err)
			}
			reopened, err := OpenRepository(repo.root, stagingKey(7))
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.save(reopened); !errors.Is(err, syncFailure) {
				t.Fatalf("reopened install returned %v, want ancestor sync failure", err)
			}
			persistDir = previous
			if err := tc.save(reopened); err != nil {
				t.Fatalf("registration did not recover after the ancestor sync: %v", err)
			}
			if err := tc.read(reopened); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCleanupWaitsForTheEvidenceInstallLock(t *testing.T) {
	dir := t.TempDir()
	key := stagingKey(7)
	writer, err := OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	cleaner, err := OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	scope := testScope()
	first := Evidence{
		FirmID: scope.Owner, Reference: "evidence-1", Revision: "rev-1",
		Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "verified-dataset",
	}
	if err := writer.SaveEvidence(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	abandoned := filepath.Join(writer.evidenceDir(first.FirmID, first.Reference), "abandoned"+stampPartialExt)
	if err := os.WriteFile(abandoned, []byte("abandoned-sealed-temp"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(abandoned, old, old); err != nil {
		t.Fatal(err)
	}
	next := first
	next.Revision = "rev-2"
	held := make(chan struct{})
	release := make(chan struct{})
	var holdOnce sync.Once
	var releaseOnce sync.Once
	previous := beforeSealRename
	t.Cleanup(func() {
		beforeSealRename = previous
		releaseOnce.Do(func() { close(release) })
	})
	beforeSealRename = func(path string) error {
		if filepath.Base(path) != fileCurrent {
			return nil
		}
		holdOnce.Do(func() { close(held) })
		<-release
		return nil
	}
	saved := make(chan error, 1)
	go func() {
		saved <- writer.SaveEvidence(context.Background(), next)
	}()
	<-held
	cleaned := make(chan CleanupResult, 1)
	cleanErr := make(chan error, 1)
	go func() {
		// The cutoff is newer than the in-progress temporary file. Cleanup may
		// remove it only after the install releases the evidence-reference lock.
		result, err := cleaner.Cleanup(context.Background(), time.Now())
		cleaned <- result
		cleanErr <- err
	}()
	select {
	case err := <-cleanErr:
		t.Fatalf("cleanup removed an install temp without the evidence lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	result := <-cleaned
	if err := <-cleanErr; err != nil {
		t.Fatal(err)
	}
	if result.RemovedPartials < 1 {
		t.Fatalf("abandoned temp was not collected: %+v", result)
	}
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatal("abandoned temp remained", err)
	}
	current, ok, err := cleaner.CurrentEvidenceRevision(context.Background(), scope.Owner, first.Reference)
	if err != nil || !ok || current != next.Revision {
		t.Fatalf("current %s ok %v err %v", current, ok, err)
	}
	revision := filepath.Join(writer.evidenceDir(first.FirmID, first.Reference), idHash(next.Revision))
	if _, err := os.Stat(revision); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupReclaimsAbandonedPartialFiles(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	assoc := stagedAssociation(t, repo, scope)
	old := time.Now().Add(-2 * time.Hour)
	fresh := time.Now()
	scopePartial := filepath.Join(repo.scopePath(scope), "binding.pending"+stampPartialExt)
	evidenceDir := repo.evidenceDir(scope.Owner, assoc.EvidenceReference)
	evidencePartial := filepath.Join(evidenceDir, "current"+stampPartialExt)
	freshPartial := filepath.Join(evidenceDir, "installing"+stampPartialExt)
	for _, path := range []string{scopePartial, evidencePartial, freshPartial} {
		if err := os.WriteFile(path, []byte("abandoned-sealed-temp"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(scopePartial, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(evidencePartial, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshPartial, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	revision := filepath.Join(evidenceDir, idHash(assoc.EvidenceRevision))
	if _, err := os.Stat(revision); err != nil {
		t.Fatal(err)
	}
	result, err := repo.Cleanup(context.Background(), time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedPartials < 2 {
		t.Fatalf("removed %d", result.RemovedPartials)
	}
	if _, err := os.Stat(scopePartial); !os.IsNotExist(err) {
		t.Fatal("old scope temp remained", err)
	}
	if _, err := os.Stat(evidencePartial); !os.IsNotExist(err) {
		t.Fatal("old evidence temp remained", err)
	}
	if _, err := os.Stat(freshPartial); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(revision); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo.scopePath(scope), filePublished)); err != nil {
		t.Fatal(err)
	}
}

func TestEvidenceAcknowledgmentRecoversFromInterruptedTemporaryWrite(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	evidence := Evidence{
		FirmID: testScope().Owner, Reference: "evidence", Revision: "rev-1",
		Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "verified-dataset",
	}
	path := ackPath(repo.evidenceDir(evidence.FirmID, evidence.Reference), evidence.Revision)
	stopped := errors.New("acknowledgment write interrupted")
	previous := durableWrite
	t.Cleanup(func() { durableWrite = previous })
	durableWrite = func(name string, data []byte) error {
		if name == path || name == path+stampPartialExt {
			if err := previous(name, []byte("partial acknowledgment")); err != nil {
				return err
			}
			return stopped
		}
		return previous(name, data)
	}
	if err := repo.SaveEvidence(ctx, evidence); !errors.Is(err, stopped) {
		t.Fatalf("registration returned %v, want interrupted write", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted write left a final acknowledgment: %v", err)
	}
	durableWrite = previous
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.SaveEvidence(ctx, evidence); err != nil {
		t.Fatalf("registration could not resume: %v", err)
	}
	if current, ok, err := reopened.CurrentEvidenceRevision(ctx, evidence.FirmID, evidence.Reference); err != nil || !ok || current != evidence.Revision {
		t.Fatalf("current %q found %v: %v", current, ok, err)
	}
}

func TestAcknowledgedRevisionStaysImmutableAfterSupersession(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	first := Evidence{
		FirmID: "firm", Reference: "evidence-1", Revision: "rev-a",
		Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "dataset-a",
	}
	if err := repo.SaveEvidence(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Revision = "rev-b"
	second.DatasetID = "dataset-b"
	if err := repo.SaveEvidence(ctx, second); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(reopened.evidenceDir(first.FirmID, first.Reference), idHash(first.Revision))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	replaced := first
	replaced.DatasetID = "dataset-replaced"
	if err := reopened.SaveEvidence(ctx, replaced); err == nil {
		t.Fatal("missing acknowledged revision was replaced")
	}
	current, ok, err := reopened.CurrentEvidenceRevision(ctx, first.FirmID, first.Reference)
	if err != nil || !ok || current != second.Revision {
		t.Fatalf("current %s ok %v err %v", current, ok, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("registration recreated the acknowledged revision", err)
	}
	if err := reopened.SaveEvidence(ctx, first); err == nil {
		t.Fatal("original acknowledged bytes were recreated")
	}
	current, ok, err = reopened.CurrentEvidenceRevision(ctx, first.FirmID, first.Reference)
	if err != nil || !ok || current != second.Revision {
		t.Fatalf("current after second refusal %s ok %v err %v", current, ok, err)
	}
	ack := ackPath(reopened.evidenceDir(first.FirmID, first.Reference), first.Revision)
	torn := []byte("torn-acknowledgment")
	if err := os.WriteFile(ack, torn, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reopened.SaveEvidence(ctx, first); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corrupt acknowledgment returned %v", err)
	}
	if got, err := os.ReadFile(ack); err != nil || !bytes.Equal(got, torn) {
		t.Fatal("torn acknowledgment was replaced", err)
	}
	current, ok, err = reopened.CurrentEvidenceRevision(ctx, first.FirmID, first.Reference)
	if err != nil || !ok || current != second.Revision {
		t.Fatalf("current after corrupt history %s ok %v err %v", current, ok, err)
	}
}

func stagedAssociation(t *testing.T, repo *Repository, scope Scope) Association {
	t.Helper()
	preview, raw := stageMarker(t, repo, scope)
	sum := sha256.Sum256(raw)
	assoc := Association{
		ArchiveDigest: hex.EncodeToString(sum[:]), FirmID: scope.Owner, JobID: scope.Job,
		ProfileID: "profile-1", Namespace: "synthetic.namespace", SourceSystem: preview.ClaimedSourceSystem,
		DatasetID: preview.ClaimedSourceDatasetID, EvidenceReference: "evidence-1", EvidenceRevision: "rev-1",
		AdministratorID: "admin-1", OperationID: "operation-1", IntentAuditID: "intent-1", OutcomeAuditID: "outcome-1",
	}
	if preview.ContentDigest == "" {
		t.Fatal("missing preview")
	}
	evidence := Evidence{
		FirmID: scope.Owner, Reference: assoc.EvidenceReference, Revision: assoc.EvidenceRevision,
		Namespace: assoc.Namespace, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID,
	}
	if err := repo.SaveEvidence(context.Background(), evidence); err != nil {
		t.Fatal(err)
	}
	return assoc
}
