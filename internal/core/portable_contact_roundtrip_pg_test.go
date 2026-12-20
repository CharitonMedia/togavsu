package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portablecommit"
	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestContactsZIPUsesEstablishedDatabaseIdentity(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	const path = "/api/v1/contacts?format=zip"
	const downloads = `SELECT count(*) FROM core.audit_log WHERE entity = 'contact_export' AND field = 'download_zip'`
	var id string
	if err := f.app.Pool.QueryRowContext(ctx, `SELECT installation_id FROM core.portable_installation_identity WHERE singleton`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	want := portabledata.ContactsArchiveSource{System: "togavsu", DatasetID: id}
	for range 2 {
		response := f.admin.raw(http.MethodGet, path, nil)
		if response.code != http.StatusOK {
			t.Fatalf("download status %d: %s", response.code, response.body)
		}
		reader := strings.NewReader(response.body)
		archive, err := zip.NewReader(reader, reader.Size())
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := archive.Open("manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		var got portabledata.ContactsArchiveSource
		decodeErr := json.NewDecoder(manifest).Decode(&got)
		if err := manifest.Close(); err != nil {
			t.Fatal(err)
		}
		if decodeErr != nil || got != want {
			t.Fatalf("download source %+v, %v, want %+v", got, decodeErr, want)
		}
	}
	if got := f.count(downloads); got != 2 {
		t.Fatalf("successful download audits: got %d, want 2", got)
	}
	for _, state := range []struct {
		name                              string
		provisional, registrationRecovery bool
	}{
		{name: "provisional", provisional: true},
		{name: "registration recovery", registrationRecovery: true},
	} {
		t.Run(state.name, func(t *testing.T) {
			if _, err := f.app.Pool.ExecContext(ctx, `UPDATE core.portable_installation_identity
				SET provisional = $1, registration_recovery = $2 WHERE singleton`, state.provisional, state.registrationRecovery); err != nil {
				t.Fatal(err)
			}
			response := f.admin.raw(http.MethodGet, path, nil)
			if response.code != http.StatusConflict {
				t.Fatalf("download status %d, want conflict", response.code)
			}
			if got := f.count(downloads); got != 2 {
				t.Fatalf("rejected download recorded an audit: got %d, want 2", got)
			}
		})
	}
}

const (
	roundTripExportID     = "exp-contact-round-trip"
	roundTripSSN          = "900-70-0001"
	roundTripPerson       = "Marigold Quill Keene"
	roundTripOrg          = "Quill Harbor Cooperative"
	roundTripFuture       = "Future Dated Person"
	roundTripEnded        = "Ended History Person"
	roundTripRetired      = "Retired Field Person"
	roundTripFrom         = "2020-01-15"
	roundTripFutureFrom   = "2099-06-01"
	roundTripFutureEmail  = "future.person@example.test"
	roundTripEndedEmail   = "old.history@example.test"
	roundTripRetiredValue = "kept-after-retire"
	roundTripOldStreet    = "1 Old Road"
)

func TestCancelRetainedApprovalWithActiveAbandonment(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	job := stageCommitArchive(t, f.admin)
	confirmCommitEvidence(t, f.admin, job)
	path := dashboard.PortableReviewPath + "/" + job
	page := f.admin.must(http.StatusOK, "GET", path, nil)
	// Model a retained published seal alongside the restored database's
	// abandonment of the same operation.
	super := f.superuser()
	if _, err := super.ExecContext(ctx, `CREATE FUNCTION core.test_restore_abandoned_approval() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN NEW.field := 'approval_abandoned'; RETURN NEW; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := super.ExecContext(ctx, `CREATE TRIGGER test_restore_abandoned_approval BEFORE INSERT ON core.audit_log FOR EACH ROW
		WHEN (NEW.entity = 'portable_contact_approval' AND NEW.field = 'approval_published')
		EXECUTE FUNCTION core.test_restore_abandoned_approval()`); err != nil {
		t.Fatal(err)
	}
	approveAllContacts(t, f.admin, job, page.body)
	repo := f.app.PortableStaging()
	scope := portableimport.Scope{Owner: repo.InstallationID(), Job: job}
	seal, found, err := repo.ContactApproval(ctx, scope)
	if err != nil || !found {
		t.Fatalf("fixture did not retain an approval seal: %v", err)
	}
	outcome, err := f.app.Audit.Get(ctx, domain.ID(seal.OutcomeAuditID))
	if err != nil || outcome.Field != "approval_abandoned" {
		t.Fatalf("fixture did not record an active abandonment: %v", err)
	}
	cancel := f.admin.do("POST", path+"/cancel", url.Values{"csrf": {f.admin.csrf}}, "X-CSRF-Token", "")
	if cancel.code != http.StatusSeeOther || !strings.Contains(cancel.loc, url.QueryEscape("Review cancelled.")) {
		t.Fatalf("cancel with an active abandonment outcome: %d %s", cancel.code, cancel.loc)
	}
	if _, err := repo.Resume(ctx, scope); !errors.Is(err, portableimport.ErrCancelled) {
		t.Fatalf("abandoned upload remained available: %v", err)
	}
}

func TestRestoredEvidenceIntentRequiresExactRetry(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	actor := roundTripAdmin(f.adminID)
	evidence := portableimport.Evidence{
		FirmID: f.app.PortableStaging().InstallationID(), Reference: reviewEvidenceRef, Revision: reviewRevision,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset, Payload: []byte(reviewEvidenceSecret),
	}
	entity := portablesource.EvidenceRegistrationAuditEntityID(evidence.FirmID, evidence.Reference)
	successor := evidence
	successor.Revision = reviewRevisionNext
	olderIntent, err := portablesource.EvidenceIntentAuditID(string(entity), "", successor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Audit.Record(ctx, actor, audit.Change{
		ID: olderIntent, Entity: "portable_import_evidence", EntityID: entity, Field: "registration_intent", New: successor.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	intent, err := portablesource.EvidenceIntentAuditID(string(entity), "", evidence)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a restored database containing the intent, with no local
	// publication files or installation marker for this evidence.
	if _, err := f.app.Audit.Record(ctx, actor, audit.Change{
		ID: intent, Entity: "portable_import_evidence", EntityID: entity, Field: "registration_intent", New: evidence.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	alias, err := portableimport.NewInstallationID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `INSERT INTO portable_installation_alias (installation_id) VALUES ($1)`, alias); err != nil {
		t.Fatal(err)
	}
	olderRepo, err := f.app.PortableStaging().WithInstallationID(alias)
	if err != nil {
		t.Fatal(err)
	}
	olderEvidence, outgoingEvidence := evidence, successor
	olderEvidence.FirmID, outgoingEvidence.FirmID = alias, alias
	aliasEntity := portablesource.EvidenceRegistrationAuditEntityID(alias, evidence.Reference)
	aliasIntent, err := portablesource.EvidenceIntentAuditID(string(aliasEntity), "", olderEvidence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Audit.Record(ctx, actor, audit.Change{
		ID: aliasIntent, Entity: "portable_import_evidence", EntityID: aliasEntity, Field: "registration_intent", New: evidence.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	if err := olderRepo.SaveEvidence(ctx, olderEvidence); err != nil {
		t.Fatal(err)
	}
	interrupted := errors.New("outgoing publication stopped before its audit outcome")
	if err := olderRepo.SaveEvidenceWithAudit(ctx, outgoingEvidence, func(published bool, _ string) error {
		if published {
			return interrupted
		}
		return nil
	}); !errors.Is(err, interrupted) {
		t.Fatalf("fixture did not leave an interrupted outgoing publication: %v", err)
	}
	outgoingID, err := portablesource.EvidenceIntentAuditID(string(aliasEntity), evidence.Revision, outgoingEvidence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Audit.Record(ctx, actor, audit.Change{
		ID: outgoingID, Entity: "portable_import_evidence", EntityID: aliasEntity, Field: "registration_intent",
		Old: evidence.Revision, New: outgoingEvidence.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id) VALUES ($1)`, outgoingID); err != nil {
		t.Fatal(err)
	}
	changed := evidence
	changed.Payload = []byte("different evidence")
	for _, attempt := range []portableimport.Evidence{successor, changed} {
		if err := f.app.PortableSource().RegisterEvidence(ctx, actor, attempt); !errors.Is(err, portablesource.ErrConflict) {
			t.Fatalf("interrupted registration allowed a different submission: %v", err)
		}
	}
	if err := f.app.PortableSource().RegisterEvidence(ctx, actor, evidence); err != nil {
		t.Fatalf("exact retry of restored evidence intent: %v", err)
	}
	if current, ok, err := olderRepo.CurrentEvidenceRevision(ctx, alias, evidence.Reference); err != nil || !ok || current != evidence.Revision {
		t.Fatalf("exact retry left the older alias at %q: %v", current, err)
	}
	if err := f.app.PortableSource().RegisterEvidence(ctx, actor, successor); err != nil {
		t.Fatalf("successor after resolving the intent: %v", err)
	}
}

func TestRestorePublishedEvidenceOverInterruptedOutgoing(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	actor := roundTripAdmin(f.adminID)
	repo := f.app.PortableStaging()
	evidence := portableimport.Evidence{
		FirmID: repo.InstallationID(), Reference: reviewEvidenceRef, Revision: reviewRevision,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset, Payload: []byte(reviewEvidenceSecret),
	}
	source := f.app.PortableSource()
	if err := source.RegisterEvidence(ctx, actor, evidence); err != nil {
		t.Fatal(err)
	}
	outgoing := evidence
	outgoing.Revision = reviewRevisionNext
	entity := portablesource.EvidenceRegistrationAuditEntityID(evidence.FirmID, evidence.Reference)
	intent, err := portablesource.EvidenceIntentAuditID(string(entity), evidence.Revision, outgoing)
	if err != nil {
		t.Fatal(err)
	}
	interrupted := errors.New("outgoing publication stopped before its audit outcome")
	if err := repo.SaveEvidenceWithAudit(ctx, outgoing, func(published bool, previous string) error {
		if published {
			return interrupted
		}
		_, err := f.app.Audit.Record(ctx, actor, audit.Change{
			ID: intent, Entity: "portable_import_evidence", EntityID: entity, Field: "registration_intent",
			Old: previous, New: outgoing.Revision,
		})
		return err
	}); !errors.Is(err, interrupted) {
		t.Fatalf("fixture did not leave an interrupted outgoing publication: %v", err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id) VALUES ($1)`, intent); err != nil {
		t.Fatal(err)
	}
	if err := source.RegisterEvidence(ctx, actor, evidence); err != nil {
		t.Fatalf("restored publication could not be used: %v", err)
	}
	if current, ok, err := repo.CurrentEvidenceRevision(ctx, evidence.FirmID, evidence.Reference); err != nil || !ok || current != evidence.Revision {
		t.Fatalf("restored publication left the pointer at %q: %v", current, err)
	}
	altered := outgoing
	altered.Payload = []byte("different outgoing evidence")
	if err := source.RegisterEvidence(ctx, actor, altered); err == nil {
		t.Fatal("an interrupted outgoing registration accepted different bytes")
	}
	if err := source.RegisterEvidence(ctx, actor, outgoing); err != nil {
		t.Fatalf("exact retry of the interrupted outgoing registration: %v", err)
	}
	if current, ok, err := repo.CurrentEvidenceRevision(ctx, evidence.FirmID, evidence.Reference); err != nil || !ok || current != outgoing.Revision {
		t.Fatalf("retry left the evidence pointer at %q: %v", current, err)
	}
}

func TestRestoredProfileIntentRequiresExactRetry(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	actor := roundTripAdmin(f.adminID)
	profile := portableimport.Profile{
		FirmID: f.app.PortableStaging().InstallationID(), ID: reviewProfileID,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
	}
	entity, _, err := portablesource.ProfileRegistrationAuditIDs(profile)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := portablesource.ProfileRegistrationIntentAuditID(profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Audit.Record(ctx, actor, audit.Change{
		ID: intent, Entity: "portable_import_profile", EntityID: entity,
		Field: "registration_intent", New: profile.Namespace,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `DELETE FROM portable_installation_identity`); err != nil {
		t.Fatal(err)
	}
	if _, err := openDatabasePortableStaging(ctx, f.app.Pool, t.TempDir(), f.cfg.Key); err == nil || !strings.Contains(err.Error(), "no recoverable installation identity") {
		t.Fatalf("fresh-volume restore ignored the unresolved profile registration: %v", err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `INSERT INTO portable_installation_identity (installation_id) VALUES ($1)`, profile.FirmID); err != nil {
		t.Fatal(err)
	}
	changed := profile
	changed.DatasetID = "different-dataset"
	if err := f.app.PortableSource().RegisterProfile(ctx, actor, changed); !errors.Is(err, portablesource.ErrConflict) {
		t.Fatalf("interrupted profile accepted different coordinates: %v", err)
	}
	if err := f.app.PortableSource().RegisterProfile(ctx, actor, profile); err != nil {
		t.Fatalf("exact retry of the interrupted profile: %v", err)
	}
}

func TestPortableLegacyRegistrationBeforeFirstUpload(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	actor := roundTripAdmin(f.adminID)
	legacy := f.app.PortableStaging().InstallationID()
	profile := portableimport.Profile{FirmID: legacy, ID: reviewProfileID, Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset}
	if err := f.app.PortableSource().RegisterProfile(ctx, actor, profile); err != nil {
		t.Fatal(err)
	}
	evidence := portableimport.Evidence{
		FirmID: legacy, Reference: reviewEvidenceRef, Revision: reviewRevision,
		Namespace: profile.Namespace, SourceSystem: profile.SourceSystem, DatasetID: profile.DatasetID, Payload: []byte(reviewEvidenceSecret),
	}
	if err := f.app.PortableSource().RegisterEvidence(ctx, actor, evidence); err != nil {
		t.Fatal(err)
	}
	root, err := portableStagingPath(f.cfg.DataDir, f.cfg.Key)
	if err != nil {
		t.Fatal(err)
	}
	unrelatedVolume, err := portableimport.NewInstallationID()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "install-id"), []byte(unrelatedVolume+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `DELETE FROM portable_installation_identity`); err != nil {
		t.Fatal(err)
	}
	if _, err := openDatabasePortableStaging(ctx, f.app.Pool, f.cfg.DataDir, f.cfg.Key); err != nil {
		t.Fatal(err)
	}
	// The backup can capture the pending recovery before the operator
	// supplies proof. The audit must suffice even with a fresh volume.
	if err := f.app.openPortableRuntime(ctx, f.app.Store, t.TempDir(), f.cfg.Key); err != nil {
		t.Fatal(err)
	}
	reopened := f.app.PortableStaging()
	source := f.app.PortableSource()
	approval := f.app.PortableApproval()
	documentApproval := f.app.PortableDocumentApproval()
	profile.FirmID = reopened.InstallationID()
	unrelated := profile
	unrelated.ID = "unrelated-profile"
	if err := source.RegisterProfile(ctx, actor, unrelated); !errors.Is(err, errLegacyRegistrationProof) {
		t.Fatalf("unverified registration was accepted: %v", err)
	}
	if err := source.RegisterProfile(ctx, actor, profile); !errors.Is(err, errLegacyRegistrationProof) {
		t.Fatalf("an unrelated volume authorized the original registration: %v", err)
	}
	// Opening the correct legacy volume records this alias at startup.
	if _, err := f.app.Pool.ExecContext(ctx, `INSERT INTO portable_installation_alias (installation_id)
		VALUES ($1) ON CONFLICT DO NOTHING`, legacy); err != nil {
		t.Fatal(err)
	}
	conflicting := profile
	conflicting.FirmID = unrelatedVolume
	conflictEntity, conflictID, err := portablesource.ProfileRegistrationAuditIDs(conflicting)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Audit.Record(ctx, actor, audit.Change{
		ID: conflictID, Entity: "portable_import_profile", EntityID: conflictEntity, Field: "registration_published", New: profile.Namespace,
	}); err != nil {
		t.Fatal(err)
	}
	if err := source.RegisterProfile(ctx, actor, profile); !errors.Is(err, portablesource.ErrConflict) {
		t.Fatalf("ambiguous legacy proof selected a namespace: %v", err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id) VALUES ($1)`, conflictID); err != nil {
		t.Fatal(err)
	}
	retained := f.app.portableOwner().portableOverlap
	if retained == nil || retained.repo().InstallationID() != unrelatedVolume || reopened.InstallationID() == unrelatedVolume || reopened.InstallationID() == legacy {
		t.Fatal("fixture did not open three distinct namespaces")
	}
	retainedJob, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	retainedScope := portableimport.Scope{Owner: unrelatedVolume, Job: retainedJob}
	archive := syntheticArchive(t)
	if _, err := retained.repo().Stage(ctx, retainedScope, bytes.NewReader(archive), int64(len(archive))); err != nil {
		t.Fatal(err)
	}
	if err := retained.recordTransition(ctx, actor, retainedJob, "staged"); err != nil {
		t.Fatal(err)
	}
	assertRetainedJobReachable := func() {
		t.Helper()
		routed := (&portableReviewAdmin{app: f.app}).forJob(ctx, actor, retainedJob)
		if scope, ok := routed.ownedScope(ctx, actor, retainedJob); !ok || scope != retainedScope || !routed.installOwned(scope) {
			t.Fatalf("retained upload did not route to its namespace: %+v, found %t", scope, ok)
		}
	}
	assertRetainedJobReachable()
	if err := source.RegisterProfile(ctx, actor, profile); err != nil {
		t.Fatalf("original profile did not reconnect its namespace: %v", err)
	}
	var adopted string
	if err := f.app.Pool.QueryRowContext(ctx, `SELECT installation_id FROM portable_installation_identity WHERE singleton`).Scan(&adopted); err != nil || adopted != legacy {
		t.Fatalf("verified legacy namespace was not adopted: %q, %v", adopted, err)
	}
	if got := f.app.PortableStaging().InstallationID(); got != legacy {
		t.Fatalf("running staging still uses %q after adopting %q", got, legacy)
	}
	assertRetainedJobReachable()
	if f.app.PortableSource() == source || f.app.PortableApproval() == approval || f.app.PortableDocumentApproval() == documentApproval {
		t.Fatal("running portable services still use the temporary namespace")
	}
	unrelated.FirmID = legacy
	if err := f.app.PortableSource().RegisterProfile(ctx, actor, unrelated); err != nil {
		t.Fatalf("verified installation cannot register a new profile: %v", err)
	}
	evidence.FirmID = reopened.InstallationID()
	if err := source.RegisterEvidence(ctx, actor, evidence); err != nil {
		t.Fatalf("resubmit evidence from an upload's temporary namespace: %v", err)
	}
	verifiedRepo, err := reopened.WithInstallationID(legacy)
	if err != nil {
		t.Fatal(err)
	}
	saved, found, err := verifiedRepo.Evidence(ctx, legacy, evidence.Reference, evidence.Revision)
	if err != nil || !found || !bytes.Equal(saved.Payload, evidence.Payload) {
		t.Fatalf("the verified namespace is missing previously published evidence: %t, %v", found, err)
	}
	job, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	if err := (&portableReviewAdmin{app: f.app}).recordTransition(ctx, actor, job, "staged"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Audit.Record(ctx, actor, audit.Change{
		Entity: "portable_import_binding", EntityID: domain.ID(job), Field: "source_association_intent",
		New: "outcome=intent firm=" + legacy + " job=" + job + " profile=" + unrelated.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `DELETE FROM portable_installation_identity`); err != nil {
		t.Fatal(err)
	}
	if err := f.app.openPortableRuntime(ctx, f.app.Store, t.TempDir(), f.cfg.Key); err != nil {
		t.Fatalf("database-only restore with an association intent: %v", err)
	}
	unrelated.FirmID = f.app.PortableStaging().InstallationID()
	if unrelated.FirmID == legacy {
		t.Fatal("an association intent alone adopted the legacy identity")
	}
	if err := f.app.PortableSource().RegisterProfile(ctx, actor, unrelated); err != nil {
		t.Fatalf("registration proof after database-only restore: %v", err)
	}
}

// TestPortableContactRoundTrip creates contacts on a synthetic source install
// through the practice service, exports them with the canonical writer, and
// sends those bytes through destination staging, source confirmation, approval,
// and an explicit administrator commit on a clean PostgreSQL install.
func TestPortableContactRoundTrip(t *testing.T) {
	// newFin names its database from the test name. Each install gets its own
	// database so the destination setup does not drop the source.
	sourceURL := testkit.AppRole(t, testkit.NewDatabase(t, "cs", "round-trip/source/"+t.Name()))
	destURL := testkit.AppRole(t, testkit.NewDatabase(t, "cd", "round-trip/dest/"+t.Name()))
	source := newFin(t, func(c *Config) {
		c.NoBackground = true
		c.DatabaseURL = sourceURL
	})
	dest := newFin(t, func(c *Config) {
		c.NoBackground = true
		c.DatabaseURL = destURL
	})
	ctx := context.Background()
	if source.app.PortableStaging().InstallationID() == dest.app.PortableStaging().InstallationID() {
		t.Fatal("unrelated databases share an installation identity")
	}
	wantInstallID := dest.app.PortableStaging().InstallationID()
	clearIdentity := func() {
		t.Helper()
		if _, err := dest.app.Pool.ExecContext(ctx, `DELETE FROM portable_installation_identity`); err != nil {
			t.Fatal(err)
		}
	}
	openStaging := func(dataDir, want string) {
		t.Helper()
		reopened, err := openDatabasePortableStaging(ctx, dest.app.Pool, dataDir, dest.cfg.Key)
		if err != nil {
			t.Fatal(err)
		}
		if reopened.InstallationID() != want {
			t.Fatal("portable staging opened under the wrong installation identity")
		}
		if _, err := openPortableSource(reopened, dest.app.Audit, dest.app.Users); err != nil {
			t.Fatal(err)
		}
	}
	// A database with no prior imports keeps its identity on a fresh volume.
	openStaging(t.TempDir(), wantInstallID)
	sourceAdmin := roundTripAdmin(source.adminID)
	created := createRoundTripContacts(t, ctx, source.app.Practice, sourceAdmin)
	for _, saved := range created {
		if saved.row.FullName == roundTripOrg && saved.row.SSNEINCiphertext != "" {
			t.Fatal("organization fixture stored an identifier")
		}
	}

	var refused bytes.Buffer
	staffID := str(t, source.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	staff := domain.Principal{UserID: domain.ID(staffID), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	err := source.app.Practice.WritePortableContacts(ctx, staff, roundTripExport(), &refused)
	var denied *domain.APIError
	if err == nil || refused.Len() != 0 || !errors.As(err, &denied) || denied.Code != domain.CodeForbidden {
		t.Fatalf("staff export err=%v bytes=%d", err, refused.Len())
	}

	var archive bytes.Buffer
	if err := source.app.Practice.WritePortableContacts(ctx, sourceAdmin, roundTripExport(), &archive); err != nil {
		t.Fatal(err)
	}
	if archive.Len() == 0 || !bytes.Contains(archive.Bytes(), []byte(reviewSystem)) || !bytes.Contains(archive.Bytes(), []byte(reviewDataset)) {
		t.Fatalf("export was %d bytes and did not carry the source dataset", archive.Len())
	}
	raw := archive.Bytes()
	for _, kept := range []string{roundTripFutureEmail, roundTripEndedEmail, roundTripOldStreet, roundTripRetiredValue} {
		if !bytes.Contains(raw, []byte(kept)) {
			t.Fatalf("export omitted retained detail %s", kept)
		}
	}
	if source.count(`SELECT count(*) FROM audit_log WHERE entity = 'contact_export' AND field = 'portable_contacts' AND new_value = '5'`) != 1 {
		t.Fatal("source export was not audited")
	}
	if source.count(`SELECT count(*) FROM contacts`) != 5 {
		t.Fatal("export changed the source contacts")
	}

	contacts := func() int { return dest.count(`SELECT count(*) FROM contacts`) }
	provenance := func() int { return dest.count(`SELECT count(*) FROM portable_contact_provenance`) }
	matters := func() int { return dest.count(`SELECT count(*) FROM matters`) }
	users := func() int { return dest.count(`SELECT count(*) FROM users`) }
	audits := func() int {
		return dest.count(`SELECT count(*) FROM audit_log WHERE entity = 'portable_contact_commit'`)
	}
	if contacts() != 0 || provenance() != 0 || audits() != 0 {
		t.Fatalf("destination was not clean: contacts=%d provenance=%d audits=%d", contacts(), provenance(), audits())
	}
	beforeMatters, beforeUsers := matters(), users()
	unchanged := func() {
		t.Helper()
		if contacts() != 0 || provenance() != 0 || audits() != 0 || matters() != beforeMatters || users() != beforeUsers {
			t.Fatalf("writes changed contacts=%d provenance=%d audits=%d matters=%d users=%d", contacts(), provenance(), audits(), matters(), users())
		}
	}

	damaged := append([]byte(nil), archive.Bytes()...)
	damaged[len(damaged)/2] ^= 0xff
	rejected := postArchive(t, dest.admin, damaged)
	if rejected.code != http.StatusSeeOther || !strings.Contains(rejected.loc, url.QueryEscape(dashboard.PortableReviewRejected)) {
		t.Fatalf("tampered archive: %d %s", rejected.code, rejected.loc)
	}
	if strings.Contains(rejected.loc, roundTripSSN) || strings.Contains(rejected.body, roundTripSSN) {
		t.Fatal("tampered archive response included the identifier")
	}
	unchanged()

	repo := dest.app.PortableStaging()
	legacyPath := filepath.Join(dest.cfg.DataDir, portableImportDir, "install-id")
	if err := os.WriteFile(legacyPath, []byte(wantInstallID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clearIdentity()
	replacement, err := Open(ctx, dest.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replacement.Close() })
	if replacement.PortableStaging().InstallationID() == wantInstallID {
		t.Fatal("a legacy volume without ownership evidence supplied the replacement identity")
	}
	damagedVolume := t.TempDir()
	if _, err := openPortableStaging(damagedVolume, dest.cfg.Key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(damagedVolume, portableImportDir, "install-id"), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	openStaging(damagedVolume, replacement.PortableStaging().InstallationID())
	originalHandler := dest.handler.Load()
	replacementHandler := replacement.Handler()
	dest.handler.Store(&replacementHandler)
	if rejected := postArchive(t, dest.admin, damaged); rejected.code != http.StatusSeeOther ||
		!strings.Contains(rejected.loc, url.QueryEscape(dashboard.PortableReviewRejected)) {
		t.Fatalf("replacement accepted a damaged upload: %d %s", rejected.code, rejected.loc)
	}
	var replacementProvisional bool
	if err := dest.app.Pool.QueryRowContext(ctx, `SELECT provisional FROM portable_installation_identity WHERE singleton`).Scan(&replacementProvisional); err != nil || !replacementProvisional {
		t.Fatalf("a rejected upload finalized the replacement identity: %v", err)
	}
	overlapJob, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	// The earlier core publishes and audits uploads without checking the new singleton.
	if _, err := repo.Stage(ctx, portableimport.Scope{Owner: wantInstallID, Job: overlapJob}, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	oldReview := &portableReviewAdmin{app: dest.app}
	if err := oldReview.recordTransition(ctx, roundTripAdmin(dest.adminID), overlapJob, "staged"); err != nil {
		t.Fatal(err)
	}
	// The previous core can publish evidence before it confirms the upload.
	// A replacement that finds the staged upload already has identity proof.
	stagedEvidence := portableimport.Evidence{
		FirmID: wantInstallID, Reference: "cutover-unconfirmed-evidence", Revision: reviewRevision,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset, Payload: []byte(reviewEvidenceSecret),
	}
	if err := dest.app.PortableSource().RegisterEvidence(ctx, roundTripAdmin(dest.adminID), stagedEvidence); err != nil {
		t.Fatal(err)
	}
	restartedOverlap, err := Open(ctx, dest.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restartedOverlap.Close() })
	if got := restartedOverlap.PortableStaging().InstallationID(); got != wantInstallID {
		t.Fatalf("restart adopted %q instead of the audited upload identity %q", got, wantInstallID)
	}
	newProfile := portableimport.Profile{
		FirmID: wantInstallID, ID: "cutover-restart-profile", Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
	}
	if err := restartedOverlap.PortableSource().RegisterProfile(ctx, roundTripAdmin(dest.adminID), newProfile); err != nil {
		t.Fatalf("verified identity could not register a new profile after restart: %v", err)
	}
	const overlapReference = "cutover-overlap-evidence"
	overlapIntake := sourceIntakeForm()
	overlapIntake.Set("evidence_reference", overlapReference)
	confirmCommitEvidenceWithIntake(t, dest.admin, overlapJob, overlapIntake)
	// A backup can contain the verified association before the first
	// contact commit. Recover that namespace even without the old volume.
	clearIdentity()
	openStaging(t.TempDir(), wantInstallID)
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_installation_identity
		SET installation_id = $1, legacy_candidate = $2, provisional = TRUE`,
		replacement.PortableStaging().InstallationID(), wantInstallID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(replacement.PortableStaging().InstallationID()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recoveredOverlap, err := openPortableOverlap(ctx, replacement, replacement.Store, dest.cfg.DataDir, dest.cfg.Key)
	if err != nil || recoveredOverlap == nil {
		t.Fatalf("open recorded overlap after install-id changed: %v", err)
	}
	actor := roundTripAdmin(dest.adminID)
	overlapScope, ok := recoveredOverlap.ownedScope(ctx, actor, overlapJob)
	if !ok || overlapScope.Owner != wantInstallID || !recoveredOverlap.installOwned(overlapScope) {
		t.Fatal("recorded namespace did not recover the owned encrypted upload")
	}
	extraNamespace, err := portableimport.NewInstallationID()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(extraNamespace+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	extraOverlap, err := openPortableOverlap(ctx, replacement, replacement.Store, dest.cfg.DataDir, dest.cfg.Key)
	if err != nil || extraOverlap == nil || extraOverlap.repo().InstallationID() != extraNamespace {
		t.Fatalf("open the additional volume namespace: %v", err)
	}
	extraProfile := portableimport.Profile{FirmID: extraNamespace, ID: "third-volume-profile", Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset}
	if err := extraOverlap.source().RegisterProfile(ctx, actor, extraProfile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(wantInstallID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	extraProfile.FirmID = replacement.PortableStaging().InstallationID()
	extraProfile.DatasetID = "changed-dataset"
	if err := replacement.PortableSource().RegisterProfile(ctx, actor, extraProfile); !errors.Is(err, portablesource.ErrConflict) {
		t.Fatalf("the previously accepted namespace disappeared with its identity file: %v", err)
	}
	overlapPage := dest.admin.must(http.StatusOK, "GET", dashboard.PortableReviewPath+"/"+overlapJob, nil)
	overlapApproval := approveAllContacts(t, dest.admin, overlapJob, overlapPage.body)
	selection, err := recoveredOverlap.approvalSelection(ctx, actor, overlapScope)
	if err != nil {
		t.Fatal(err)
	}
	stored, found, err := recoveredOverlap.repo().ContactApproval(ctx, overlapScope)
	if err != nil || !found || stored.Revision != overlapApproval {
		t.Fatalf("load overlap approval for a service call: %v", err)
	}
	selection.Revision = stored.Revision
	for _, contact := range stored.Contacts {
		selection.SourceIDs = append(selection.SourceIDs, contact.SourceID)
	}
	replacement.backups.portableAuditReady.Store(false)
	if _, err := recoveredOverlap.approval().Revalidate(ctx, actor, selection); err == nil {
		t.Fatal("approval revalidated while restore audit classification was pending")
	}
	replacement.backups.portableAuditReady.Store(true)
	newJob := stageRoundTrip(t, dest.admin, archive.Bytes())
	conflictingProfile := sourceIntakeForm()
	conflictingProfile.Set("csrf", dest.admin.csrf)
	conflictingProfile.Set("dataset_id", "different-dataset")
	conflictingProfile.Set("evidence_reference", "different-reference")
	conflict := dest.admin.do("POST", sourcePath(newJob), conflictingProfile, "X-CSRF-Token", "")
	if conflict.code != http.StatusSeeOther || !strings.Contains(conflict.loc, url.QueryEscape(dashboard.PortableSourceConflict)) {
		t.Fatalf("conflicting profile accepted across namespaces: %d %s", conflict.code, conflict.loc)
	}
	newEvidence := sourceIntakeForm()
	newEvidence.Set("csrf", dest.admin.csrf)
	newEvidence.Set("evidence_reference", overlapReference)
	newEvidence.Set("evidence_revision", reviewRevisionNext)
	newEvidence.Set("evidence_payload", reviewNewerEvidence)
	registeredNew := dest.admin.do("POST", sourcePath(newJob), newEvidence, "X-CSRF-Token", "")
	if registeredNew.code != http.StatusSeeOther || !strings.Contains(registeredNew.loc, url.QueryEscape("Independent evidence saved.")) {
		t.Fatalf("replacement evidence registration: %d %s", registeredNew.code, registeredNew.loc)
	}
	if current, ok, err := repo.CurrentEvidenceRevision(ctx, wantInstallID, overlapReference); err != nil || !ok || current != reviewRevisionNext {
		t.Fatalf("previous core still sees superseded evidence: %q %v", current, err)
	}
	if _, err := recoveredOverlap.approval().Revalidate(ctx, actor, selection); !errors.Is(err, portableapproval.ErrStale) {
		t.Fatalf("direct approval revalidation did not reject superseded evidence: %v", err)
	}
	if _, err := recoveredOverlap.approval().Approve(ctx, actor, selection); !errors.Is(err, portableapproval.ErrStale) {
		t.Fatalf("direct approval did not reject superseded evidence: %v", err)
	}
	if _, err := recoveredOverlap.commit().Commit(ctx, actor, selection); !errors.Is(err, portableapproval.ErrStale) {
		t.Fatalf("direct commit did not reject superseded evidence: %v", err)
	}
	replayJob := stageRoundTrip(t, dest.admin, raw)
	replayEvidence := sourceIntakeForm()
	replayEvidence.Set("csrf", dest.admin.csrf)
	replayEvidence.Set("evidence_reference", overlapReference)
	replayed := dest.admin.do("POST", sourcePath(replayJob), replayEvidence, "X-CSRF-Token", "")
	if replayed.code != http.StatusSeeOther || !strings.Contains(replayed.loc, url.QueryEscape(dashboard.PortableSourceStale)) {
		t.Fatalf("superseded revision was accepted in the replacement namespace: %d %s", replayed.code, replayed.loc)
	}
	staleOverlap := dest.admin.do("POST", dashboard.PortableReviewPath+"/"+overlapJob+"/contacts/commit", commitFields(dest.admin.csrf, overlapApproval), "X-CSRF-Token", "")
	if staleOverlap.code != http.StatusSeeOther || !strings.Contains(staleOverlap.loc, url.QueryEscape("The stored contact approval is no longer current.")) {
		t.Fatalf("superseded overlap approval: %d %s", staleOverlap.code, staleOverlap.loc)
	}
	for _, step := range []struct{ path, notice string }{
		{reviewPath(newJob), "Evidence review recorded."},
		{confirmPath(newJob), "Source evidence confirmed."},
	} {
		response := dest.admin.do("POST", step.path, sourceRevisionForm(dest.admin.csrf, reviewRevisionNext), "X-CSRF-Token", "")
		if response.code != http.StatusSeeOther || !strings.Contains(response.loc, url.QueryEscape(step.notice)) {
			t.Fatalf("newer overlap evidence could not be used: %d %s", response.code, response.loc)
		}
	}
	primaryReview := (&portableReviewAdmin{app: replacement}).forJob(ctx, actor, newJob)
	newScope, ok := primaryReview.ownedScope(ctx, actor, newJob)
	if !ok {
		t.Fatal("current preview is unavailable to its owner")
	}
	newSelection, err := primaryReview.approvalSelection(ctx, actor, newScope)
	if err != nil {
		t.Fatal(err)
	}
	currentOffer, err := primaryReview.approval().Offer(ctx, actor, newSelection)
	if err != nil || !currentOffer.Current || len(currentOffer.SourceIDs) == 0 {
		t.Fatalf("current approval preview unavailable: %v", err)
	}
	previousSource, err := openPortableSource(repo, dest.app.Audit, dest.app.Users)
	if err != nil {
		t.Fatal(err)
	}
	if err := previousSource.RegisterEvidence(ctx, actor, portableimport.Evidence{
		FirmID: wantInstallID, Reference: overlapReference, Revision: "legacy-rev-3", Namespace: reviewNamespace,
		SourceSystem: reviewSystem, DatasetID: reviewDataset, Payload: []byte("Newer evidence from the previous core"),
	}); err != nil {
		t.Fatal(err)
	}
	staleOffer, err := primaryReview.approval().Offer(ctx, actor, newSelection)
	if err != nil || staleOffer.Current || len(staleOffer.Shown) != 0 {
		t.Fatalf("direct preview used evidence superseded by the previous core: %v", err)
	}
	newSelection.SourceIDs = currentOffer.SourceIDs
	if _, err := primaryReview.approval().Revision(ctx, actor, newSelection); !errors.Is(err, portableapproval.ErrStale) {
		t.Fatalf("direct revision used evidence superseded by the previous core: %v", err)
	}
	unchanged()
	dest.handler.Store(originalHandler)
	// Simulate a backup that does not contain the replacement's later job.
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		SELECT id FROM audit_log WHERE entity = 'portable_import_stage' AND entity_id = $1`, newJob); err != nil {
		t.Fatal(err)
	}
	clearIdentity()
	openStaging(dest.cfg.DataDir, wantInstallID)

	cancelledJob := stageRoundTrip(t, dest.admin, archive.Bytes())
	cancelledScope := portableimport.Scope{Owner: wantInstallID, Job: cancelledJob}
	if err := repo.Cancel(ctx, cancelledScope); err != nil {
		t.Fatal(err)
	}
	clearIdentity()
	openStaging(dest.cfg.DataDir, wantInstallID)
	if _, err := repo.Resume(ctx, cancelledScope); !errors.Is(err, portableimport.ErrCancelled) {
		t.Fatalf("legacy cancellation was lost: %v", err)
	}
	auditCancelledJob := stageRoundTrip(t, dest.admin, archive.Bytes())
	auditCancelledReview := &portableReviewAdmin{app: dest.app}
	if err := auditCancelledReview.recordTransition(ctx, actor, auditCancelledJob, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Resume(ctx, portableimport.Scope{Owner: wantInstallID, Job: auditCancelledJob}); err != nil {
		t.Fatalf("the retained volume must still have the cancelled preview: %v", err)
	}
	if _, owned := auditCancelledReview.ownedScope(ctx, actor, auditCancelledJob); owned {
		t.Fatal("database cancellation allowed reuse of the retained preview")
	}

	expiredJob := stageRoundTrip(t, dest.admin, archive.Bytes())
	intake := sourceIntakeForm()
	intake.Set("csrf", dest.admin.csrf)
	registered := dest.admin.do("POST", sourcePath(expiredJob), intake, "X-CSRF-Token", "")
	if registered.code != http.StatusSeeOther || !strings.Contains(registered.loc, url.QueryEscape("Independent evidence saved.")) {
		t.Fatalf("evidence registration: %d %s", registered.code, registered.loc)
	}
	// An established identity from a restored database outranks older local
	// staging. Only an identity recorded as provisional may be reconciled.
	const restoredIdentity = "restored-staging"
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_installation_identity SET installation_id = $1`, restoredIdentity); err != nil {
		t.Fatal(err)
	}
	openStaging(dest.cfg.DataDir, restoredIdentity)

	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_installation_identity SET legacy_candidate = $1, provisional = TRUE`, wantInstallID); err != nil {
		t.Fatal(err)
	}
	openStaging(dest.cfg.DataDir, wantInstallID)
	if result, err := repo.Cleanup(ctx, time.Now().Add(time.Hour)); err != nil || result.RemovedJobs < 1 {
		t.Fatalf("cleanup did not expire the staged preview: %+v %v", result, err)
	}
	// The profile and evidence were published before the source-intake
	// outcome. Model that interrupted intake after its preview expired.
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		SELECT id FROM audit_log WHERE entity = 'portable_import_stage' AND entity_id = $1 AND field = 'source_intake'`, expiredJob); err != nil {
		t.Fatal(err)
	}
	if found, err := hasAuditedStaging(ctx, repo, expiredJob, true); err != nil || !found {
		t.Fatalf("expired intake lost its retained upload lock: %v", err)
	}
	clearIdentity()
	openStaging(dest.cfg.DataDir, wantInstallID)
	if _, err := repo.Resume(ctx, portableimport.Scope{Owner: wantInstallID, Job: expiredJob}); !errors.Is(err, portableimport.ErrNotPublished) {
		t.Fatalf("expired preview was still published: %v", err)
	}
	if _, ok, err := repo.Profile(ctx, wantInstallID, reviewProfileID); err != nil || !ok {
		t.Fatalf("expired staging lost its registered profile: %v", err)
	}
	if revision, ok, err := repo.CurrentEvidenceRevision(ctx, wantInstallID, reviewEvidenceRef); err != nil || !ok || revision != reviewRevision {
		t.Fatalf("expired staging lost its evidence revision: %v", err)
	}

	// Even a database with its own staged-job audit history cannot adopt a
	// different firm's local identity, even after a failed lookup creates a
	// regular scope lock on that volume.
	unrelatedJob, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	unrelatedReview := &portableReviewAdmin{app: source.app}
	if err := unrelatedReview.recordTransition(ctx, sourceAdmin, unrelatedJob, "staged"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Resume(ctx, portableimport.Scope{Owner: wantInstallID, Job: unrelatedJob}); !errors.Is(err, portableimport.ErrNotPublished) {
		t.Fatalf("unrelated audit matched a published preview: %v", err)
	}
	if _, err := source.app.Pool.ExecContext(ctx, `DELETE FROM portable_installation_identity`); err != nil {
		t.Fatal(err)
	}
	unrelated, err := openDatabasePortableStaging(ctx, source.app.Pool, dest.cfg.DataDir, source.cfg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if unrelated.InstallationID() == wantInstallID {
		t.Fatal("an unrelated database adopted the legacy volume identity")
	}
	// Restore preserves the outgoing audit log, including the expired upload's
	// intake and staging rows. Those rows must not prove ownership of its volume.
	for _, entity := range []string{"portable_import_stage", "portable_import_evidence", "portable_import_profile"} {
		outgoing, err := dest.app.Audit.Rows(ctx, audit.RowQuery{Entity: entity})
		if err != nil || len(outgoing) == 0 {
			t.Fatalf("read outgoing %s audit: %v", entity, err)
		}
		for _, row := range outgoing {
			added, err := (&backups{app: source.app}).recoverAuditRow(ctx, row)
			if err != nil || !added {
				t.Fatalf("preserve outgoing %s audit: %v", entity, err)
			}
			if _, err := source.app.Audit.Get(ctx, row.ID); err != nil {
				t.Fatalf("outgoing audit disappeared from history: %v", err)
			}
		}
	}
	restarted, err := openDatabasePortableStaging(ctx, source.app.Pool, dest.cfg.DataDir, source.cfg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.InstallationID() != unrelated.InstallationID() {
		t.Fatal("audit recovery allowed an unrelated database to adopt the outgoing volume")
	}
	// An unrelated journal with only restore events cannot invalidate the
	// authoritative rows in a newer backup.
	legacyRestore := &backups{app: source.app, uploads: t.TempDir()}
	// An earlier upgrade may have persisted the former global marker before
	// the previous Core restored this database.
	if _, err := source.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		VALUES ('legacy-portable-audit-classified') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	legacyStart, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	// The old process stopped replaying before it inserted the start row.
	if err := legacyRestore.keepRestoreRow(ctx, domain.AuditEntry{
		Meta: domain.Meta{ID: legacyStart}, Entity: "restore", EntityID: "older-backup", Field: "started", NewValue: "backup older-backup",
	}); err != nil {
		t.Fatal(err)
	}
	// A later countdown can refuse the same backup before writing its start.
	if err := legacyRestore.recordRestore(ctx, sourceAdmin, "older-backup", "did_not_start", "countdown authorization revoked"); err != nil {
		t.Fatal(err)
	}
	if err := legacyRestore.classifyLegacyPortableAudit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, active := unrelatedReview.stagedActor(ctx, unrelatedJob); !active {
		t.Fatal("an unrelated legacy journal invalidated staging from the backup")
	}
	// When a portable row occurs before the journal-only start and is also
	// present in the database, it could have been copied by interrupted replay.
	stageAudit, err := source.app.Audit.Rows(ctx, audit.RowQuery{Entity: "portable_import_stage", EntityID: domain.ID(unrelatedJob)})
	if err != nil || len(stageAudit) != 1 {
		t.Fatalf("get staged audit for partial replay fixture: %v", err)
	}
	if err := legacyRestore.keepRestoreRow(ctx, stageAudit[0]); err != nil {
		t.Fatal(err)
	}
	partialStart, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyRestore.keepRestoreRow(ctx, domain.AuditEntry{
		Meta: domain.Meta{ID: partialStart}, Entity: "restore", EntityID: "partial-replay", Field: "started",
	}); err != nil {
		t.Fatal(err)
	}
	if err := legacyRestore.classifyLegacyPortableAudit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, active := unrelatedReview.stagedActor(ctx, unrelatedJob); active {
		t.Fatal("legacy copied staging still authorized an upload")
	}
	freshJob, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	if err := unrelatedReview.recordTransition(ctx, sourceAdmin, freshJob, "staged"); err != nil {
		t.Fatal(err)
	}
	if err := legacyRestore.classifyLegacyPortableAudit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, active := unrelatedReview.stagedActor(ctx, freshJob); !active {
		t.Fatal("rechecking the already classified start invalidated fresh staging")
	}
	if err := legacyRestore.recordRestore(ctx, sourceAdmin, "drain-fixture", "schedule_requested", "backup drain fixture"); err != nil {
		t.Fatal(err)
	}
	laterJob, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	laterAudit, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.app.Pool.ExecContext(ctx, `INSERT INTO core.audit_log
		(id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason)
		SELECT $1, created_at + 1, created_at + 1, actor_id, actor_id, role, source, 'portable_import_stage', $2, 'state', '', 'staged', ''
		FROM core.audit_log WHERE entity = 'restore' AND entity_id = 'drain-fixture' AND field = 'schedule_requested'`, laterAudit, laterJob); err != nil {
		t.Fatal(err)
	}
	for _, fromModernSnapshot := range []bool{true, false} {
		drainStart, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := source.app.Pool.ExecContext(ctx, `INSERT INTO core.audit_log
			(id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason)
			SELECT $1, created_at - 1, created_at - 1, created_by, actor_id, role, source, 'restore', 'drained-backup', 'started', '', '', ''
			FROM core.audit_log WHERE id = $2`, drainStart, laterAudit); err != nil {
			t.Fatal(err)
		}
		drainJournal := &backups{app: source.app, uploads: t.TempDir()}
		for _, id := range []domain.ID{drainStart, laterAudit} {
			if fromModernSnapshot && id == laterAudit {
				if err := drainJournal.appendRestoreLine(ctx, []byte(restoreSnapshotBoundary)); err != nil {
					t.Fatal(err)
				}
			}
			row, err := source.app.Audit.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if err := drainJournal.keepRestoreRow(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		if !fromModernSnapshot {
			// A later refused admission must not hide the earlier drain.
			for i, phase := range []string{"schedule_requested", "started", "did_not_start"} {
				id, err := domain.NewID()
				if err != nil {
					t.Fatal(err)
				}
				row := domain.AuditEntry{
					Meta: domain.Meta{ID: id, CreatedAt: time.Now().Add(time.Duration(i) * time.Second)}, ActorID: sourceAdmin.UserID,
					Entity: "restore", EntityID: "refused-backup", Field: phase,
				}
				if err := drainJournal.keepRestoreRow(ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			if err := drainJournal.appendRestoreLine(ctx, []byte(restoreSnapshotBoundary)); err != nil {
				t.Fatal(err)
			}
		}
		newStart, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		if err := drainJournal.keepRestoreRow(ctx, domain.AuditEntry{
			Meta: domain.Meta{ID: newStart}, Entity: "restore", EntityID: "modern-backup", Field: "started", OldValue: classifiedRestoreStart,
		}); err != nil {
			t.Fatal(err)
		}
		if err := drainJournal.classifyLegacyPortableAudit(ctx); err != nil {
			t.Fatal(err)
		}
		if _, active := unrelatedReview.stagedActor(ctx, laterJob); active != fromModernSnapshot {
			t.Fatalf("staging active=%t, captured in the modern snapshot=%t", active, fromModernSnapshot)
		}
	}
	if err := legacyRestore.recordRestore(ctx, sourceAdmin, "unavailable-journal", "started", "backup unavailable-journal"); err != nil {
		t.Fatal(err)
	}
	missingDrainJob, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	if err := unrelatedReview.recordTransition(ctx, sourceAdmin, missingDrainJob, "staged"); err != nil {
		t.Fatal(err)
	}
	withoutJournal := &backups{app: source.app, uploads: t.TempDir()}
	if err := withoutJournal.classifyLegacyPortableAudit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, active := unrelatedReview.stagedActor(ctx, missingDrainJob); active {
		t.Fatal("a missing legacy journal let a shutdown upload retain staging authority")
	}
	job := stageRoundTrip(t, dest.admin, archive.Bytes())
	unchanged()
	confirmCommitEvidence(t, dest.admin, job)
	unchanged()
	page := dest.admin.must(http.StatusOK, "GET", dashboard.PortableReviewPath+"/"+job, nil)
	if strings.Contains(page.body, roundTripSSN) || strings.Contains(page.body, roundTripRetiredValue) || strings.Contains(page.body, roundTripEndedEmail) {
		t.Fatal("review page included a retained secret or channel")
	}
	if !strings.Contains(page.body, roundTripPerson) || !strings.Contains(page.body, roundTripFuture) {
		t.Fatal("review page omitted an eligible contact")
	}
	if strings.Contains(page.body, roundTripEnded) || strings.Contains(page.body, roundTripRetired) {
		t.Fatal("review page offered a contact whose retained detail cannot be committed")
	}
	if !strings.Contains(page.body, "Contacts with source fields this importer cannot map: <strong>2</strong>") {
		t.Fatal("review page did not count the two contacts excluded for unmapped fields")
	}
	if strings.Contains(page.body, `id="commit-approved-contacts"`) {
		t.Fatal("commit was offered before approval")
	}
	revision := approveAllContacts(t, dest.admin, job, page.body)
	unchanged()

	commitPath := dashboard.PortableReviewPath + "/" + job + "/contacts/commit"
	stale := dest.admin.do("POST", commitPath, commitFields(dest.admin.csrf, strings.Repeat("ab", 32)), "X-CSRF-Token", "")
	if stale.code != http.StatusSeeOther || !strings.Contains(stale.loc, url.QueryEscape("The stored contact approval is no longer current.")) {
		t.Fatalf("stale commit: %d %s", stale.code, stale.loc)
	}
	unchanged()

	first := dest.admin.do("POST", commitPath, commitFields(dest.admin.csrf, revision), "X-CSRF-Token", "")
	if first.code != http.StatusSeeOther || !strings.Contains(first.loc, url.QueryEscape("Approved new contacts were committed.")) {
		t.Fatalf("commit: %d %s", first.code, first.loc)
	}
	if strings.Contains(first.loc, roundTripSSN) || strings.Contains(first.loc, roundTripPerson) || strings.Contains(first.body, roundTripSSN) {
		t.Fatal("commit response included contact data")
	}
	if contacts() != 3 || provenance() != 3 || audits() != 1 || matters() != beforeMatters || users() != beforeUsers {
		t.Fatalf("after commit contacts=%d provenance=%d audits=%d matters=%d users=%d", contacts(), provenance(), audits(), matters(), users())
	}
	for _, name := range []string{roundTripEnded, roundTripRetired} {
		if dest.count(`SELECT count(*) FROM contacts WHERE full_name = $1`, name) != 0 {
			t.Fatalf("refused contact %s was written", name)
		}
	}

	destAdmin := roundTripAdmin(dest.adminID)
	for _, want := range created {
		got := destinationContact(t, ctx, dest.app.Practice, destAdmin, want.row.FullName)
		if got.row.ID == "" || got.row.ID == want.row.ID {
			t.Fatalf("destination id %s for %s", got.row.ID, want.row.FullName)
		}
		assertRoundTripContact(t, want, got, domain.ID(dest.adminID))
		assertRoundTripProvenance(t, dest, want.row, got.row.ID)
	}

	// A carried reservation can retain a different historical installation ID.
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_contact_provenance SET installation_id = $1 WHERE source_id = $2`, "carried-install", string(created[0].row.ID)); err != nil {
		t.Fatal(err)
	}
	again := dest.admin.do("POST", commitPath, commitFields(dest.admin.csrf, revision), "X-CSRF-Token", "")
	if again.code != http.StatusSeeOther || !strings.Contains(again.loc, url.QueryEscape("Those approved contacts were already committed.")) {
		t.Fatalf("replay: %d %s", again.code, again.loc)
	}
	if contacts() != 3 || provenance() != 3 || audits() != 1 || matters() != beforeMatters || users() != beforeUsers {
		t.Fatalf("replay wrote contacts=%d provenance=%d audits=%d", contacts(), provenance(), audits())
	}

	// A database restore can start with a fresh core data volume. The current
	// database retains its identity, and an older backup can recover it from provenance.
	openStaging(t.TempDir(), wantInstallID)
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_contact_provenance
		SELECT (jsonb_populate_record(p, jsonb_build_object('installation_id', $1::text, 'contact_id', ''))).*
		FROM portable_contact_provenance p LIMIT 1`, "other-install"); err == nil || !strings.Contains(err.Error(), "portable_contact_provenance_dataset_source") {
		t.Fatalf("duplicate source ID under another namespace was not refused: %v", err)
	}
	// An older core left serving after a failed cutover can still reserve an unseen source ID.
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_contact_provenance
		SELECT (jsonb_populate_record(p, jsonb_build_object('installation_id', 'other-install', 'source_id', 'unseen-source', 'contact_id', ''))).*
		FROM portable_contact_provenance p LIMIT 1`); err != nil {
		t.Fatalf("an older writer could not reserve a new source ID: %v", err)
	}
	openStaging(t.TempDir(), wantInstallID)
	// A confirmed association, unlike carried provenance alone, can
	// reconcile a provisional identity on a fresh staging volume.
	const provisionalRestore = "provisional-restore"
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_installation_identity SET installation_id = $1, provisional = TRUE`, provisionalRestore); err != nil {
		t.Fatal(err)
	}
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_contact_provenance SET installation_id = $1`, wantInstallID); err != nil {
		t.Fatal(err)
	}
	openStaging(t.TempDir(), wantInstallID)
	var retainedProvisional bool
	if err := dest.app.Pool.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM portable_installation_alias WHERE installation_id = $1)`, provisionalRestore).Scan(&retainedProvisional); err != nil || !retainedProvisional {
		t.Fatalf("startup discarded the reconciled namespace: %v", err)
	}

	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_contact_provenance SET installation_id = $1 WHERE source_id = 'unseen-source'`, "other-install"); err != nil {
		t.Fatal(err)
	}
	clearIdentity()
	if _, err := openDatabasePortableStaging(ctx, dest.app.Pool, t.TempDir(), dest.cfg.Key); err == nil || !strings.Contains(err.Error(), "multiple legacy installation identities") {
		t.Fatalf("ambiguous legacy backup established an identity: %v", err)
	}
	const legacyID = "install-1"
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_contact_provenance SET installation_id = $1`, legacyID); err != nil {
		t.Fatal(err)
	}
	clearIdentity()
	openStaging(t.TempDir(), legacyID)

	var confirmedAlternative string
	if err := dest.app.Pool.QueryRowContext(ctx, `SELECT legacy_candidate FROM portable_installation_identity WHERE singleton`).Scan(&confirmedAlternative); err != nil {
		t.Fatal(err)
	}
	if confirmedAlternative != wantInstallID {
		t.Fatal("provenance bootstrap lost the separately confirmed installation namespace")
	}

	// Isolate the next legacy backup fixture from the earlier associations.
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		SELECT id FROM audit_log WHERE entity = 'portable_import_binding'
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	clearIdentity()
	openStaging(t.TempDir(), legacyID)

	// The migration established the identity from provenance. This volume
	// belongs to an old core that has yet to acknowledge its first upload.
	lateCfg := dest.cfg
	lateCfg.DataDir = t.TempDir()
	lateRepo, err := openPortableStaging(lateCfg.DataDir, lateCfg.Key)
	if err != nil {
		t.Fatal(err)
	}
	lateReplacement, err := Open(ctx, lateCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lateReplacement.Close() })
	if lateReplacement.PortableStaging().InstallationID() != legacyID {
		t.Fatal("opening the old volume replaced the restored provenance identity")
	}
	const oldOnlyRef = "previous-core-evidence"
	legacyEvidence := portableimport.Evidence{
		FirmID: lateRepo.InstallationID(), Reference: oldOnlyRef, Revision: reviewRevision,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
		Payload: []byte(reviewEvidenceSecret),
	}
	oldSource, err := openPortableSource(lateRepo, dest.app.Audit, dest.app.Users)
	if err != nil {
		t.Fatal(err)
	}
	if err := oldSource.RegisterEvidence(ctx, roundTripAdmin(dest.adminID), legacyEvidence); err != nil {
		t.Fatal(err)
	}
	lateHandler := lateReplacement.Handler()
	dest.handler.Store(&lateHandler)
	lateJob, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lateRepo.Stage(ctx, portableimport.Scope{Owner: lateRepo.InstallationID(), Job: lateJob}, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	lateReviewPath := dashboard.PortableReviewPath + "/" + lateJob
	unpublished := dest.admin.must(http.StatusOK, "GET", lateReviewPath, nil)
	if !strings.Contains(unpublished.body, dashboard.PortableReviewUnavailable) {
		t.Fatal("the replacement exposed a preview without a staged audit")
	}
	if err := oldReview.recordTransition(ctx, roundTripAdmin(dest.adminID), lateJob, "staged"); err != nil {
		t.Fatal(err)
	}
	var remembered string
	if err := dest.app.Pool.QueryRowContext(ctx, `SELECT legacy_candidate FROM portable_installation_identity WHERE singleton`).Scan(&remembered); err != nil {
		t.Fatal(err)
	}
	if remembered != lateRepo.InstallationID() {
		t.Fatal("startup did not retain the namespace needed by backups before the first review")
	}
	published := dest.admin.must(http.StatusOK, "GET", lateReviewPath, nil)
	if !strings.Contains(published.body, "Review status") || !strings.Contains(published.body, lateJob) {
		t.Fatal("the replacement did not discover the late legacy upload")
	}
	lateEvidence := sourceIntakeForm()
	lateEvidence.Set("csrf", dest.admin.csrf)
	lateEvidence.Set("evidence_reference", "late-overlap-evidence")
	saved := dest.admin.do("POST", sourcePath(lateJob), lateEvidence, "X-CSRF-Token", "")
	if saved.code != http.StatusSeeOther || !strings.Contains(saved.loc, url.QueryEscape("Independent evidence saved.")) {
		t.Fatalf("legacy evidence registration: %d %s", saved.code, saved.loc)
	}
	replacementJob := stageRoundTrip(t, dest.admin, raw)
	lateEvidence.Set("evidence_revision", reviewRevisionNext)
	lateEvidence.Set("evidence_payload", reviewNewerEvidence)
	saved = dest.admin.do("POST", sourcePath(replacementJob), lateEvidence, "X-CSRF-Token", "")
	if saved.code != http.StatusSeeOther || !strings.Contains(saved.loc, url.QueryEscape("Independent evidence saved.")) {
		t.Fatalf("replacement evidence registration: %d %s", saved.code, saved.loc)
	}
	unaudited := legacyEvidence
	unaudited.FirmID = legacyID
	unaudited.Reference = "retained-evidence-without-audit"
	if err := lateReplacement.PortableStaging().SaveEvidence(ctx, unaudited); err != nil {
		t.Fatal(err)
	}
	freshAdmin := &portableReviewAdmin{app: lateReplacement}
	if err := freshAdmin.checkSourceEvidence(ctx, reviewProfileID, unaudited.Reference, unaudited.Revision); err == nil {
		t.Fatal("retained evidence without a database publication was accepted")
	}
	// A retained volume can contain a reference that was never registered
	// in the restored database. Its pointer cannot veto an audited commit.
	const foreignRef = "unrelated-volume-evidence"
	foreignEvidence := legacyEvidence
	foreignEvidence.Reference = foreignRef
	foreignEvidence.Revision = reviewRevisionNext
	if err := lateRepo.SaveEvidence(ctx, foreignEvidence); err != nil {
		t.Fatal(err)
	}
	foreignJob := stageRoundTrip(t, dest.admin, raw)
	foreignIntake := sourceIntakeForm()
	foreignIntake.Set("csrf", dest.admin.csrf)
	foreignIntake.Set("evidence_reference", foreignRef)
	foreignIntake.Set("profile_id", "profile-cutover-conflict")
	saved = dest.admin.do("POST", sourcePath(foreignJob), foreignIntake, "X-CSRF-Token", "")
	if saved.code != http.StatusSeeOther || !strings.Contains(saved.loc, url.QueryEscape("Independent evidence saved.")) {
		t.Fatalf("register evidence with an unrelated peer pointer: %d %s", saved.code, saved.loc)
	}
	release, err := lateReplacement.PortableStaging().HoldOverlapEvidenceAndScope(
		portableimport.Scope{Owner: legacyID, Job: foreignJob}, foreignRef, lateRepo,
	)
	if err != nil {
		t.Fatal(err)
	}
	guardErr := (&portableReviewAdmin{app: lateReplacement}).checkHeldCommitEvidence(ctx, "profile-cutover-conflict", foreignRef, reviewRevision)
	release()
	if guardErr != nil {
		t.Fatalf("unregistered peer evidence blocked commit: %v", guardErr)
	}
	if err := oldSource.RegisterProfile(ctx, roundTripAdmin(dest.adminID), portableimport.Profile{
		FirmID: lateRepo.InstallationID(), ID: "profile-cutover-conflict", Namespace: reviewNamespace,
		SourceSystem: reviewSystem, DatasetID: "other-dataset",
	}); err != nil {
		t.Fatal(err)
	}
	if err := freshAdmin.checkSourceEvidence(ctx, "profile-cutover-conflict", foreignRef, reviewRevision); err == nil {
		t.Fatal("the previous core published a conflicting profile that could still be used")
	}
	stalePage := dest.admin.must(http.StatusOK, "GET", lateReviewPath, nil)
	if !strings.Contains(stalePage.body, "Save newer evidence revision") || strings.Contains(stalePage.body, reviewEvidenceSecret) {
		t.Fatal("the stale legacy preview did not offer to refresh its evidence")
	}
	refresh := url.Values{"csrf": {dest.admin.csrf}, "evidence_revision": {reviewRevisionNext}, "evidence_payload": {reviewNewerEvidence}}
	refreshed := dest.admin.do("POST", sourcePath(lateJob), refresh, "X-CSRF-Token", "")
	if refreshed.code != http.StatusSeeOther || !strings.Contains(refreshed.loc, url.QueryEscape("Independent evidence saved.")) {
		t.Fatalf("refresh legacy evidence: %d %s", refreshed.code, refreshed.loc)
	}
	refreshedPage := dest.admin.must(http.StatusOK, "GET", lateReviewPath, nil)
	if !strings.Contains(refreshedPage.body, reviewNewerEvidence) || !strings.Contains(refreshedPage.body, "Record evidence review") {
		t.Fatal("the refreshed evidence was unavailable for review")
	}

	// After restore the database retains the evidence audit, and the fresh
	// volume contains neither the old evidence files nor a usable legacy ID.
	restoredCfg := lateCfg
	restoredCfg.DataDir = t.TempDir()
	if _, err := openPortableStaging(restoredCfg.DataDir, restoredCfg.Key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restoredCfg.DataDir, portableImportDir, "install-id"), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(ctx, restoredCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	if err := restored.PortableSource().RegisterProfile(ctx, actor, portableimport.Profile{
		FirmID: restored.PortableStaging().InstallationID(), ID: reviewProfileID, Namespace: reviewNamespace,
		SourceSystem: reviewSystem, DatasetID: "different-dataset",
	}); !errors.Is(err, portablesource.ErrConflict) {
		t.Fatalf("direct registration replaced the restored profile: %v", err)
	}
	restoredHandler := restored.Handler()
	dest.handler.Store(&restoredHandler)
	restoredJob := stageRoundTrip(t, dest.admin, raw)
	lateEvidence.Set("evidence_revision", reviewRevision)
	lateEvidence.Set("evidence_payload", reviewEvidenceSecret)
	oldRevision := dest.admin.do("POST", sourcePath(restoredJob), lateEvidence, "X-CSRF-Token", "")
	if oldRevision.code != http.StatusSeeOther || !strings.Contains(oldRevision.loc, url.QueryEscape(dashboard.PortableSourceStale)) {
		t.Fatalf("restore accepted superseded evidence: %d %s", oldRevision.code, oldRevision.loc)
	}
	lateEvidence.Set("evidence_reference", oldOnlyRef)
	lateEvidence.Set("evidence_payload", reviewNewerEvidence)
	changedRevision := dest.admin.do("POST", sourcePath(restoredJob), lateEvidence, "X-CSRF-Token", "")
	if changedRevision.code != http.StatusSeeOther || !strings.Contains(changedRevision.loc, url.QueryEscape(dashboard.PortableSourceStale)) {
		t.Fatalf("restore accepted modified bytes for a current revision: %d %s", changedRevision.code, changedRevision.loc)
	}
	directEvidence := legacyEvidence
	directEvidence.FirmID = restored.PortableStaging().InstallationID()
	directEvidence.Reference = oldOnlyRef
	if err := restored.PortableSource().RegisterEvidence(ctx, actor, directEvidence); err != nil {
		t.Fatalf("register the original evidence through the restored service: %v", err)
	}
	peer := (&portableReviewAdmin{app: restored}).overlapPeer()
	if peer == nil {
		t.Fatal("restored service lost the recorded evidence namespace")
	}
	if mirrored, ok, err := peer.Evidence(ctx, peer.InstallationID(), oldOnlyRef, directEvidence.Revision); err != nil || !ok || !bytes.Equal(mirrored.Payload, directEvidence.Payload) {
		t.Fatalf("direct registration did not restore peer evidence: %v", err)
	}
	lateEvidence.Set("evidence_payload", reviewEvidenceSecret)
	sameRevision := dest.admin.do("POST", sourcePath(restoredJob), lateEvidence, "X-CSRF-Token", "")
	if sameRevision.code != http.StatusSeeOther || !strings.Contains(sameRevision.loc, url.QueryEscape("Independent evidence saved.")) {
		t.Fatalf("restore rejected the original evidence bytes: %d %s", sameRevision.code, sameRevision.loc)
	}

	retainedEvidence := directEvidence
	retainedEvidence.Reference = "restore-retained-evidence"
	retainedJob := stageRoundTrip(t, dest.admin, raw)
	retainedIntake := sourceIntakeForm()
	retainedIntake.Set("evidence_reference", retainedEvidence.Reference)
	confirmCommitEvidenceWithIntake(t, dest.admin, retainedJob, retainedIntake)
	retainedPath := dashboard.PortableReviewPath + "/" + retainedJob
	retainedPage := dest.admin.must(http.StatusOK, "GET", retainedPath, nil)
	retainedApproval := approveAllContacts(t, dest.admin, retainedJob, retainedPage.body)
	outgoingEvidence := retainedEvidence
	outgoingEvidence.Revision = reviewRevisionNext
	if err := restored.PortableSource().RegisterEvidence(ctx, actor, outgoingEvidence); err != nil {
		t.Fatal(err)
	}
	retainedEvidenceEntity := portablesource.EvidenceRegistrationAuditEntityID(retainedEvidence.FirmID, retainedEvidence.Reference)
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		SELECT id FROM audit_log WHERE entity_id = $1 AND new_value = $2`,
		retainedEvidenceEntity, outgoingEvidence.Revision); err != nil {
		t.Fatal(err)
	}
	restoredReview := &portableReviewAdmin{app: restored.portableOwner()}
	if stale, err := restoredReview.evidenceStale(ctx, retainedEvidence.FirmID, sourceIntake{
		reference: retainedEvidence.Reference, revision: retainedEvidence.Revision,
	}); err != nil || stale {
		t.Fatalf("the retained pointer hid the backup's evidence: %v", err)
	}
	resumed := dest.admin.must(http.StatusOK, "GET", retainedPath, nil)
	if !strings.Contains(resumed.body, retainedApproval) {
		t.Fatal("the retained pointer hid the restored contact approval")
	}
	if current, ok, err := restored.PortableStaging().CurrentEvidenceRevision(ctx, retainedEvidence.FirmID, retainedEvidence.Reference); err != nil || !ok || current != retainedEvidence.Revision {
		t.Fatalf("restored evidence pointer = %q: %v", current, err)
	}
	retainedScope := portableimport.Scope{Owner: retainedEvidence.FirmID, Job: retainedJob}
	retainedSelection, err := restoredReview.approvalSelection(ctx, actor, retainedScope)
	if err != nil {
		t.Fatal(err)
	}
	retainedSelection.Revision = retainedApproval
	if err := restoredReview.recordTransition(ctx, actor, retainedJob, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.PortableApproval().Revalidate(ctx, actor, retainedSelection); !errors.Is(err, portableapproval.ErrUnavailable) {
		t.Fatalf("direct approval revalidated a cancelled upload: %v", err)
	}
	sourceService := restored.PortableSource()
	if _, err := sourceService.Recall(ctx, actor, retainedScope.Owner, retainedJob); !errors.Is(err, portablesource.ErrUnavailable) {
		t.Fatalf("direct source lookup recalled a cancelled upload: %v", err)
	}
	if _, err := sourceService.Confirm(ctx, actor, portablesource.Confirmation{
		FirmID: retainedScope.Owner, JobID: retainedJob, ProfileID: retainedSelection.ProfileID,
		EvidenceReference: retainedEvidence.Reference, EvidenceRevision: retainedEvidence.Revision,
	}); !errors.Is(err, portablesource.ErrUnavailable) {
		t.Fatalf("direct source confirmation accepted a cancelled upload: %v", err)
	}
	retainedDigest, err := restored.PortableStaging().PublishedDigest(ctx, retainedScope)
	if err != nil {
		t.Fatal(err)
	}
	payloadDigest := sha256.Sum256(retainedEvidence.Payload)
	if err := sourceService.RecordEvidenceReview(ctx, actor, portablesource.EvidenceReview{
		FirmID: retainedScope.Owner, JobID: retainedJob, ProfileID: retainedSelection.ProfileID,
		Reference: retainedEvidence.Reference, Revision: retainedEvidence.Revision,
		Namespace: retainedEvidence.Namespace, SourceSystem: retainedEvidence.SourceSystem, DatasetID: retainedEvidence.DatasetID,
		ArchiveSHA256: retainedDigest, PayloadSHA256: hex.EncodeToString(payloadDigest[:]),
	}); !errors.Is(err, portablesource.ErrUnavailable) {
		t.Fatalf("direct evidence review accepted a cancelled upload: %v", err)
	}
	if err := restored.PortableSource().RegisterEvidence(ctx, actor, outgoingEvidence); err != nil {
		t.Fatalf("reattest the historical evidence on the retained volume: %v", err)
	}
	if current, ok, err := restored.PortableStaging().CurrentEvidenceRevision(ctx, retainedEvidence.FirmID, retainedEvidence.Reference); err != nil || !ok || current != outgoingEvidence.Revision {
		t.Fatalf("newer backup evidence pointer = %q: %v", current, err)
	}

	// The encrypted staging volume can retain files written after the
	// backup. Simulate the recovery classification at each audit boundary.
	const retryProfile = "restore-retry-profile"
	const retryReference = "restore-retry-evidence"
	retryJob := stageRoundTrip(t, dest.admin, raw)
	retryForm := sourceIntakeForm()
	retryForm.Set("csrf", dest.admin.csrf)
	retryForm.Set("profile_id", retryProfile)
	retryForm.Set("evidence_reference", retryReference)
	postRetry := func(path string, form url.Values, notice string) {
		t.Helper()
		response := dest.admin.do("POST", path, form, "X-CSRF-Token", "")
		if response.code != http.StatusSeeOther || !strings.Contains(response.loc, url.QueryEscape(notice)) {
			t.Fatalf("restore retry at %s: %d %s", path, response.code, response.loc)
		}
	}
	postRetry(sourcePath(retryJob), retryForm, "Independent evidence saved.")
	retryProfileEntity, _, err := portablesource.ProfileRegistrationAuditIDs(portableimport.Profile{
		FirmID: legacyID, ID: retryProfile, Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
	})
	if err != nil {
		t.Fatal(err)
	}
	retryEvidenceEntity := portablesource.EvidenceRegistrationAuditEntityID(legacyID, retryReference)
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		SELECT id FROM audit_log WHERE entity_id IN ($1, $2)`, retryProfileEntity, retryEvidenceEntity); err != nil {
		t.Fatal(err)
	}
	retryPath := dashboard.PortableReviewPath + "/" + retryJob
	beforeRetry := dest.admin.must(http.StatusOK, "GET", retryPath, nil)
	if !strings.Contains(beforeRetry.body, "Save independent evidence") || strings.Contains(beforeRetry.body, "Record evidence review") {
		t.Fatal("restored registration did not offer a fresh intake")
	}
	postRetry(sourcePath(retryJob), retryForm, "Independent evidence saved.")
	revisionForm := sourceRevisionForm(dest.admin.csrf, reviewRevision)
	reviewsBefore, err := dest.app.Audit.Rows(ctx, audit.RowQuery{Entity: "portable_import_evidence_review"})
	if err != nil {
		t.Fatal(err)
	}
	previousReviews := make(map[domain.ID]bool)
	for _, row := range reviewsBefore {
		previousReviews[row.ID] = true
	}
	postRetry(reviewPath(retryJob), revisionForm, "Evidence review recorded.")
	reviewsAfter, err := dest.app.Audit.Rows(ctx, audit.RowQuery{Entity: "portable_import_evidence_review"})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range reviewsAfter {
		if !previousReviews[row.ID] {
			if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id) VALUES ($1)`, row.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	beforeReview := dest.admin.must(http.StatusOK, "GET", retryPath, nil)
	if !strings.Contains(beforeReview.body, "Record evidence review") || strings.Contains(beforeReview.body, "Confirm source evidence") {
		t.Fatal("a historical review hid the action to review the evidence again")
	}
	postRetry(confirmPath(retryJob), revisionForm, dashboard.PortableSourceUnavailable)
	postRetry(reviewPath(retryJob), revisionForm, "Evidence review recorded.")
	postRetry(confirmPath(retryJob), revisionForm, "Source evidence confirmed.")
	retryScope := portableimport.Scope{Owner: legacyID, Job: retryJob}
	approvedPage := dest.admin.must(http.StatusOK, "GET", retryPath, nil)
	approveAllContacts(t, dest.admin, retryJob, approvedPage.body)
	previousApproval, found, err := restored.PortableStaging().ContactApproval(ctx, retryScope)
	if err != nil || !found {
		t.Fatalf("the approval fixture is unavailable: %v", err)
	}
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		VALUES ($1)`, previousApproval.OutcomeAuditID); err != nil {
		t.Fatal(err)
	}
	oldSelection, err := restoredReview.approvalSelection(ctx, actor, retryScope)
	if err != nil {
		t.Fatal(err)
	}
	oldSelection.Revision = previousApproval.Revision
	for _, contact := range previousApproval.Contacts {
		oldSelection.SourceIDs = append(oldSelection.SourceIDs, contact.SourceID)
	}
	if _, err := restored.PortableApproval().Revalidate(ctx, actor, oldSelection); !errors.Is(err, portableapproval.ErrStale) {
		t.Fatalf("the restored intent regained its historical approval: %v", err)
	}
	var closed bool
	if err := dest.app.Pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_log
		WHERE entity = 'portable_import_audit' AND field = 'approval_restore_closed'
		AND entity_id = $1 AND new_value = $2)`, previousApproval.IntentAuditID, previousApproval.OutcomeAuditID).Scan(&closed); err != nil || !closed {
		t.Fatalf("the restored approval intent was not closed: %v", err)
	}
	restoredApproval := dest.admin.must(http.StatusOK, "GET", retryPath, nil)
	if strings.Contains(restoredApproval.body, `id="commit-approved-contacts"`) {
		t.Fatal("a historical approval offered contact commit")
	}
	approveAllContacts(t, dest.admin, retryJob, restoredApproval.body)
	freshApproval, found, err := restored.PortableStaging().ContactApproval(ctx, retryScope)
	if err != nil || !found || freshApproval.OperationID == previousApproval.OperationID {
		t.Fatalf("explicit approval did not replace the historical seal: %v", err)
	}
	binding, found, err := restored.PortableStaging().Association(ctx, retryScope)
	if err != nil || !found {
		t.Fatalf("restored test binding unavailable: %v", err)
	}
	if _, err := dest.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		VALUES ($1), ($2)`, binding.IntentAuditID, binding.OutcomeAuditID); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.PortableSource().Recall(ctx, roundTripAdmin(dest.adminID), legacyID, retryJob); err == nil {
		t.Fatal("a retained binding with no active intent was recovered by a passive lookup")
	}
	offer, err := restored.PortableApproval().Offer(ctx, roundTripAdmin(dest.adminID), portableapproval.Selection{
		FirmID: legacyID, JobID: retryJob, ProfileID: retryProfile, EvidenceReference: retryReference, EvidenceRevision: reviewRevision,
	})
	if err == nil && offer.Current {
		t.Fatal("an outgoing binding authorized an approval after restore")
	}

	postRetry(confirmPath(retryJob), revisionForm, "Source evidence confirmed.")
	reconfirmed, found, err := restored.PortableStaging().Association(ctx, retryScope)
	if err != nil || !found || reconfirmed.OperationID == binding.OperationID {
		t.Fatalf("explicit confirmation did not create a new binding: %v", err)
	}

	// Re-upload a file whose contacts are present in the restored database.
	// Declining the warning leaves those contacts alone. An explicit override
	// creates additional contacts once, even if the POST is retried.
	dupJob := stageRoundTrip(t, dest.admin, raw)
	dupIntake := sourceIntakeForm()
	dupIntake.Set("evidence_reference", oldOnlyRef)
	confirmCommitEvidenceWithIntake(t, dest.admin, dupJob, dupIntake)
	dupPath := dashboard.PortableReviewPath + "/" + dupJob
	dupPage := dest.admin.must(http.StatusOK, "GET", dupPath, nil)
	dupRevision := approveAllContacts(t, dest.admin, dupJob, dupPage.body)
	warning := dest.admin.must(http.StatusOK, "GET", dupPath, nil)
	for _, text := range []string{"already imported", "Stop and reconsider", "Import duplicates anyway", "data-confirm="} {
		if !strings.Contains(warning.body, text) {
			t.Fatalf("repeat import warning omitted %q", text)
		}
	}
	beforeDuplicate := contacts()
	dupForm := commitFields(dest.admin.csrf, dupRevision)
	blocked := dest.admin.do("POST", dupPath+"/contacts/commit", dupForm, "X-CSRF-Token", "")
	if blocked.code != http.StatusSeeOther || !strings.Contains(blocked.loc, url.QueryEscape(dashboard.PortableContactCommitDuplicateDecision)) || contacts() != beforeDuplicate {
		t.Fatalf("an unconfirmed duplicate commit wrote contacts: %d %s", blocked.code, blocked.loc)
	}
	dupForm.Set("intent", "commit_duplicates")
	dupForm.Set("duplicate_snapshot", "stale-confirmation")
	staleDuplicates := dest.admin.do("POST", dupPath+"/contacts/commit", dupForm, "X-CSRF-Token", "")
	if staleDuplicates.code != http.StatusSeeOther || !strings.Contains(staleDuplicates.loc, url.QueryEscape(dashboard.PortableContactCommitDuplicateDecision)) || contacts() != beforeDuplicate {
		t.Fatalf("a changed duplicate confirmation wrote contacts: %d %s", staleDuplicates.code, staleDuplicates.loc)
	}
	dupForm.Set("duplicate_snapshot", hiddenInput(t, warning.body, "duplicate_snapshot"))
	var originalID, originalHash string
	if err := dest.app.Pool.QueryRowContext(ctx, `SELECT p.contact_id, p.projection_sha256
		FROM portable_contact_provenance p JOIN contacts c ON c.id = p.contact_id WHERE c.full_name = $1`,
		roundTripPerson).Scan(&originalID, &originalHash); err != nil {
		t.Fatal(err)
	}
	expectConflict := func() {
		t.Helper()
		response := dest.admin.do("POST", dupPath+"/contacts/commit", dupForm, "X-CSRF-Token", "")
		if response.code != http.StatusSeeOther || !strings.Contains(response.loc, url.QueryEscape(dashboard.PortableContactCommitConflict)) || contacts() != beforeDuplicate {
			t.Fatalf("the duplicate override accepted conflicting contact facts: %d %s", response.code, response.loc)
		}
	}
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_contact_provenance
		SET projection_sha256 = $1 WHERE contact_id = $2`, strings.Repeat("0", 64), originalID); err != nil {
		t.Fatal(err)
	}
	expectConflict()
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_contact_provenance
		SET projection_sha256 = $1 WHERE contact_id = $2`, originalHash, originalID); err != nil {
		t.Fatal(err)
	}
	editedName := "Edited after import"
	if _, err := restored.Practice.PatchContact(ctx, roundTripAdmin(dest.adminID), domain.ID(originalID), practice.ContactPatch{FullName: &editedName}); err != nil {
		t.Fatal(err)
	}
	expectConflict()
	originalName := roundTripPerson
	if _, err := restored.Practice.PatchContact(ctx, roundTripAdmin(dest.adminID), domain.ID(originalID), practice.ContactPatch{FullName: &originalName}); err != nil {
		t.Fatal(err)
	}
	copied := dest.admin.do("POST", dupPath+"/contacts/commit", dupForm, "X-CSRF-Token", "")
	if copied.code != http.StatusSeeOther || !strings.Contains(copied.loc, url.QueryEscape(dashboard.PortableContactCommitNotice)) || contacts() != beforeDuplicate*2 {
		t.Fatalf("the explicit duplicate commit did not create copies: %d %s", copied.code, copied.loc)
	}
	retried := dest.admin.do("POST", dupPath+"/contacts/commit", dupForm, "X-CSRF-Token", "")
	if retried.code != http.StatusSeeOther || !strings.Contains(retried.loc, url.QueryEscape(dashboard.PortableContactCommitRepeatedNotice)) || contacts() != beforeDuplicate*2 {
		t.Fatalf("retrying a confirmed duplicate commit was not idempotent: %d %s", retried.code, retried.loc)
	}
	review := (&portableReviewAdmin{app: restored}).forJob(ctx, actor, dupJob)
	dupScope, ok := review.ownedScope(ctx, actor, dupJob)
	if !ok {
		t.Fatal("duplicate upload is unavailable to its owner")
	}
	dupSelection, err := review.approvalSelection(ctx, actor, dupScope)
	if err != nil {
		t.Fatal(err)
	}
	dupSeal, found, err := review.repo().ContactApproval(ctx, dupScope)
	if err != nil || !found {
		t.Fatalf("read the duplicate approval: %v", err)
	}
	dupSelection.Revision = dupSeal.Revision
	for _, row := range dupSeal.Contacts {
		dupSelection.SourceIDs = append(dupSelection.SourceIDs, row.SourceID)
	}
	nonOwner, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := review.commit().Commit(ctx, roundTripAdmin(string(nonOwner)), dupSelection); !errors.Is(err, portablecommit.ErrUnavailable) {
		t.Fatalf("direct commit did not reject a non-owner: %v", err)
	}
	direct, err := review.commit().Commit(ctx, actor, dupSelection)
	if err != nil || !direct.Repeated || len(direct.Contacts) != len(dupSelection.SourceIDs) {
		t.Fatalf("direct replay of the duplicate upload: %+v %v", direct, err)
	}
	for _, row := range direct.Contacts {
		var copyID domain.ID
		if err := dest.app.Pool.QueryRowContext(ctx, `SELECT contact_id FROM portable_contact_duplicate
			WHERE job_id = $1 AND source_id = $2`, dupJob, row.SourceID).Scan(&copyID); err != nil || row.ContactID != copyID {
			t.Fatalf("direct replay did not return its duplicate receipt: %v", err)
		}
	}
	// Model recovery of only some of this upload's duplicate receipts. A
	// confirmation for the one missing copy cannot authorize more copies.
	if len(dupSelection.SourceIDs) < 2 {
		t.Fatal("the duplicate receipt fixture needs at least two contacts")
	}
	if _, err := dest.app.Pool.ExecContext(ctx, `DELETE FROM portable_contact_duplicate
		WHERE job_id = $1 AND source_id = $2`, dupJob, dupSelection.SourceIDs[0]); err != nil {
		t.Fatal(err)
	}
	status, err := review.commit().PriorImports(ctx, actor, dupSelection)
	if err != nil || status.Duplicates != 1 || status.HasNew {
		t.Fatalf("partial duplicate receipts classified incorrectly: %+v, %v", status, err)
	}
	if _, err := dest.app.Pool.ExecContext(ctx, `DELETE FROM portable_contact_duplicate WHERE job_id = $1`, dupJob); err != nil {
		t.Fatal(err)
	}
	if _, err := review.commit().CommitWithDuplicateDecision(ctx, actor, dupSelection, portablecommit.CreateDuplicates, status.Snapshot); !errors.Is(err, portablecommit.ErrDuplicateDecision) || contacts() != beforeDuplicate*2 {
		t.Fatalf("a confirmation authorized more duplicates than shown: %v", err)
	}
	if _, err := restored.Practice.PatchContact(ctx, actor, domain.ID(originalID), practice.ContactPatch{FullName: &editedName}); err != nil {
		t.Fatal(err)
	}
	const newName = "New mixed-import contact"
	if _, err := source.app.Practice.CreateContact(ctx, sourceAdmin, practice.ContactInput{Kind: practice.KindPerson, FullName: newName}); err != nil {
		t.Fatal(err)
	}
	mixedExport := roundTripExport()
	mixedExport.ExportID = "exp-mixed-contacts"
	var mixedArchive bytes.Buffer
	if err := source.app.Practice.WritePortableContacts(ctx, sourceAdmin, mixedExport, &mixedArchive); err != nil {
		t.Fatal(err)
	}
	mixedJob := stageRoundTrip(t, dest.admin, mixedArchive.Bytes())
	confirmCommitEvidenceWithIntake(t, dest.admin, mixedJob, dupIntake)
	mixedPath := dashboard.PortableReviewPath + "/" + mixedJob
	mixedPage := dest.admin.must(http.StatusOK, "GET", mixedPath, nil)
	mixedRevision := approveAllContacts(t, dest.admin, mixedJob, mixedPage.body)
	mixedWarning := dest.admin.must(http.StatusOK, "GET", mixedPath, nil)
	if !strings.Contains(mixedWarning.body, "Import new contacts only") {
		t.Fatal("a mixed upload did not offer to import only new contacts")
	}
	newOnly := commitFields(dest.admin.csrf, mixedRevision)
	newOnly.Set("intent", "commit_new_only")
	mixedCommit := dest.admin.do("POST", mixedPath+"/contacts/commit", newOnly, "X-CSRF-Token", "")
	if mixedCommit.code != http.StatusSeeOther || !strings.Contains(mixedCommit.loc, url.QueryEscape(dashboard.PortableContactCommitNotice)) || contacts() != beforeDuplicate*2+1 {
		t.Fatalf("new-only commit did not write exactly one contact: %d %s", mixedCommit.code, mixedCommit.loc)
	}
	var retainedName string
	if err := dest.app.Pool.QueryRowContext(ctx, `SELECT full_name FROM contacts WHERE id = $1`, originalID).Scan(&retainedName); err != nil || retainedName != editedName {
		t.Fatalf("new-only commit changed the existing contact to %q: %v", retainedName, err)
	}
	afterMixed := dest.admin.must(http.StatusOK, "GET", mixedPath, nil)
	if strings.Contains(afterMixed.body, "Import new contacts only") {
		t.Fatal("a completed mixed upload still offered to import new contacts")
	}

	// Use a separate established namespace after the legacy adoption fixture.
	if _, err := dest.app.Pool.ExecContext(ctx, `UPDATE portable_installation_identity SET installation_id = $1`, restoredIdentity); err != nil {
		t.Fatal(err)
	}
	reconciledJob := stageRoundTrip(t, dest.admin, raw)
	reconciled := dest.admin.must(http.StatusOK, "GET", dashboard.PortableReviewPath+"/"+reconciledJob, nil)
	if !strings.Contains(reconciled.body, "Review status") {
		t.Fatal("running core could not reopen an upload under the reconciled database identity")
	}
}

type roundTripSaved struct {
	row       domain.Contact
	emails    []domain.ContactEmail
	phones    []domain.ContactPhone
	addresses []domain.ContactAddress
	tags      []domain.ContactTag
}

func createRoundTripContacts(t *testing.T, ctx context.Context, svc *practice.Service, admin domain.Principal) []roundTripSaved {
	t.Helper()
	person, err := svc.CreateContact(ctx, admin, practice.ContactInput{
		Kind: practice.KindPerson, Prefix: "Ms", GivenName: "Marigold", MiddleName: "Quill", FamilyName: "Keene",
		Suffix: "III", FullName: roundTripPerson, PreferredName: "Mari", AlsoKnownAs: "M. Keene",
		DateOfBirth: "1984-04-12", SSNEIN: roundTripSSN, Source: "synthetic-intake",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddEmail(ctx, admin, person.ID, "work", "marigold.keene@example.test", roundTripFrom, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPhone(ctx, admin, person.ID, "mobile", "+16605550194", roundTripFrom, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddAddress(ctx, admin, domain.ContactAddress{
		ContactID: person.ID, Label: "work", Primary: true, Line1: "18 Quill Lane", Line2: "Suite 2",
		City: "Kirksville", Region: "MO", PostalCode: "63501", Country: "US", EffectiveFrom: roundTripFrom,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddContactTag(ctx, admin, person.ID, "synthetic-intake"); err != nil {
		t.Fatal(err)
	}
	org, err := svc.CreateContact(ctx, admin, practice.ContactInput{
		Kind: practice.KindOrganization, FullName: roundTripOrg, EntityType: "cooperative",
		FormationState: "MO", FormationDate: "2014-06-01", Archived: true, Source: "synthetic-intake",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddEmail(ctx, admin, org.ID, "main", "desk@quill-harbor.test", roundTripFrom, true); err != nil {
		t.Fatal(err)
	}
	future, err := svc.CreateContact(ctx, admin, practice.ContactInput{
		Kind: practice.KindPerson, FullName: roundTripFuture, Source: "synthetic-intake",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddEmail(ctx, admin, future.ID, "work", roundTripFutureEmail, roundTripFutureFrom, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPhone(ctx, admin, future.ID, "mobile", "+16605550195", roundTripFutureFrom, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddAddress(ctx, admin, domain.ContactAddress{
		ContactID: future.ID, Label: "former", Line1: roundTripOldStreet, City: "Kirksville", Region: "MO",
		PostalCode: "63501", Country: "US", EffectiveFrom: "2010-01-01", EffectiveTo: "2019-12-31",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddAddress(ctx, admin, domain.ContactAddress{
		ContactID: future.ID, Label: "future", Primary: true, Line1: "9 Future Lane", City: "Kirksville", Region: "MO",
		PostalCode: "63501", Country: "US", EffectiveFrom: roundTripFutureFrom,
	}); err != nil {
		t.Fatal(err)
	}
	ended, err := svc.CreateContact(ctx, admin, practice.ContactInput{
		Kind: practice.KindPerson, FullName: roundTripEnded, Source: "synthetic-intake",
	})
	if err != nil {
		t.Fatal(err)
	}
	endedEmail, err := svc.AddEmail(ctx, admin, ended.ID, "old", roundTripEndedEmail, "2010-01-01", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EditEmail(ctx, admin, endedEmail.ID, "now.history@example.test", "work", true); err != nil {
		t.Fatal(err)
	}
	retired, err := svc.CreateContact(ctx, admin, practice.ContactInput{
		Kind: practice.KindPerson, FullName: roundTripRetired, Source: "synthetic-intake",
	})
	if err != nil {
		t.Fatal(err)
	}
	field, err := svc.CreateField(ctx, admin, practice.FieldDef{
		RecordType: practice.RecordContact, Label: "Intake note", FieldType: practice.FieldText,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCustomFields(ctx, admin, practice.RecordContact, retired.ID, "", []practice.CustomInput{{
		DefinitionID: field.ID, Value: roundTripRetiredValue,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RetireField(ctx, admin, field.ID); err != nil {
		t.Fatal(err)
	}
	return []roundTripSaved{
		readRoundTrip(t, ctx, svc, admin, person.ID),
		readRoundTrip(t, ctx, svc, admin, org.ID),
		readRoundTrip(t, ctx, svc, admin, future.ID),
	}
}

func readRoundTrip(t *testing.T, ctx context.Context, svc *practice.Service, admin domain.Principal, id domain.ID) roundTripSaved {
	t.Helper()
	row, err := svc.GetContact(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	emails, err := svc.ListEmails(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	phones, err := svc.ListPhones(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	addresses, err := svc.ListAddresses(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := svc.ListTags(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	return roundTripSaved{row: row, emails: emails, phones: phones, addresses: addresses, tags: tags}
}

func destinationContact(t *testing.T, ctx context.Context, svc *practice.Service, admin domain.Principal, name string) roundTripSaved {
	t.Helper()
	rows, err := svc.ListContacts(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	var id domain.ID
	for _, row := range rows {
		if row.FullName == name {
			if id != "" {
				t.Fatalf("duplicate destination contact %s", name)
			}
			id = row.ID
		}
	}
	if id == "" {
		t.Fatalf("destination missing %s", name)
	}
	return readRoundTrip(t, ctx, svc, admin, id)
}

func assertRoundTripContact(t *testing.T, want, got roundTripSaved, createdBy domain.ID) {
	t.Helper()
	if got.row.CreatedBy != createdBy || got.row.CreatedModuleID != "" || got.row.CreatedWorkflowID != "" {
		t.Fatalf("%s destination actor module=%q workflow=%q by=%s", want.row.FullName, got.row.CreatedModuleID, got.row.CreatedWorkflowID, got.row.CreatedBy)
	}
	if got.row.Kind != want.row.Kind || got.row.FullName != want.row.FullName || got.row.GivenName != want.row.GivenName || got.row.MiddleName != want.row.MiddleName || got.row.FamilyName != want.row.FamilyName {
		t.Fatalf("%s name kind=%s full=%s given=%s middle=%s family=%s", want.row.FullName, got.row.Kind, got.row.FullName, got.row.GivenName, got.row.MiddleName, got.row.FamilyName)
	}
	if got.row.PreferredName != want.row.PreferredName || got.row.Prefix != want.row.Prefix || got.row.Suffix != want.row.Suffix || got.row.AlsoKnownAs != want.row.AlsoKnownAs {
		t.Fatalf("%s extra names preferred=%s prefix=%s suffix=%s aka=%s", want.row.FullName, got.row.PreferredName, got.row.Prefix, got.row.Suffix, got.row.AlsoKnownAs)
	}
	if got.row.DateOfBirth != want.row.DateOfBirth || got.row.DateOfDeath != want.row.DateOfDeath || got.row.EntityType != want.row.EntityType {
		t.Fatalf("%s dates or entity dob=%s dod=%s type=%s", want.row.FullName, got.row.DateOfBirth, got.row.DateOfDeath, got.row.EntityType)
	}
	if got.row.FormationState != want.row.FormationState || got.row.FormationDate != want.row.FormationDate || got.row.Archived != want.row.Archived || got.row.Source != want.row.Source {
		t.Fatalf("%s formation or source state=%s date=%s archived=%v source=%s", want.row.FullName, got.row.FormationState, got.row.FormationDate, got.row.Archived, got.row.Source)
	}
	if got.row.SSNEINCiphertext != want.row.SSNEINCiphertext {
		t.Fatalf("%s identifier did not round-trip", want.row.FullName)
	}
	if !sameRoundTripEmails(want.emails, got.emails) || !sameRoundTripPhones(want.phones, got.phones) || !sameRoundTripAddresses(want.addresses, got.addresses) || !sameRoundTripTags(want.tags, got.tags) {
		t.Fatalf("%s channels emails=%d/%d phones=%d/%d addresses=%d/%d tags=%d/%d", want.row.FullName, len(got.emails), len(want.emails), len(got.phones), len(want.phones), len(got.addresses), len(want.addresses), len(got.tags), len(want.tags))
	}
}

func assertRoundTripProvenance(t *testing.T, dest *fin, source domain.Contact, destID domain.ID) {
	t.Helper()
	var contactID, system, dataset, createdAt, updatedAt, createdBy string
	err := dest.app.Pool.QueryRow(`SELECT contact_id, source_system, dataset_id, source_created_at, source_updated_at, created_by
		FROM portable_contact_provenance WHERE source_id = $1`, string(source.ID)).Scan(&contactID, &system, &dataset, &createdAt, &updatedAt, &createdBy)
	if err != nil {
		t.Fatal(err)
	}
	if contactID != string(destID) || system != reviewSystem || dataset != reviewDataset || createdBy != dest.adminID {
		t.Fatalf("provenance contact=%s system=%s dataset=%s by=%s", contactID, system, dataset, createdBy)
	}
	if createdAt != source.CreatedAt.UTC().Format(time.RFC3339Nano) || updatedAt != source.UpdatedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("provenance times created=%s updated=%s", createdAt, updatedAt)
	}
}

func sameRoundTripEmails(want, got []domain.ContactEmail) bool {
	if len(want) != len(got) {
		return false
	}
	used := make([]bool, len(got))
	for _, row := range want {
		found := false
		for i, other := range got {
			if used[i] || other.Email != row.Email || other.Label != row.Label || other.Primary != row.Primary || other.EffectiveFrom != row.EffectiveFrom || other.EffectiveTo != row.EffectiveTo {
				continue
			}
			used[i] = true
			found = true
			break
		}
		if !found {
			return false
		}
	}
	return true
}

func sameRoundTripPhones(want, got []domain.ContactPhone) bool {
	if len(want) != len(got) {
		return false
	}
	used := make([]bool, len(got))
	for _, row := range want {
		found := false
		for i, other := range got {
			if used[i] || other.PhoneE164 != row.PhoneE164 || other.Label != row.Label || other.Primary != row.Primary || other.EffectiveFrom != row.EffectiveFrom || other.EffectiveTo != row.EffectiveTo {
				continue
			}
			used[i] = true
			found = true
			break
		}
		if !found {
			return false
		}
	}
	return true
}

func sameRoundTripAddresses(want, got []domain.ContactAddress) bool {
	if len(want) != len(got) {
		return false
	}
	used := make([]bool, len(got))
	for _, row := range want {
		found := false
		for i, other := range got {
			if used[i] || other.Label != row.Label || other.Primary != row.Primary || other.Line1 != row.Line1 || other.Line2 != row.Line2 || other.City != row.City || other.Region != row.Region || other.PostalCode != row.PostalCode || other.Country != row.Country || other.EffectiveFrom != row.EffectiveFrom || other.EffectiveTo != row.EffectiveTo {
				continue
			}
			used[i] = true
			found = true
			break
		}
		if !found {
			return false
		}
	}
	return true
}

func sameRoundTripTags(want, got []domain.ContactTag) bool {
	if len(want) != len(got) {
		return false
	}
	used := make([]bool, len(got))
	for _, row := range want {
		found := false
		for i, other := range got {
			if used[i] || other.Tag != row.Tag {
				continue
			}
			used[i] = true
			found = true
			break
		}
		if !found {
			return false
		}
	}
	return true
}

func roundTripAdmin(id string) domain.Principal {
	return domain.Principal{UserID: domain.ID(id), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
}

func roundTripExport() practice.PortableContacts {
	return practice.PortableContacts{
		ExportID: roundTripExportID, ApplicationVersion: "dev",
		SourceSystem: reviewSystem, DatasetID: reviewDataset,
	}
}

func stageRoundTrip(t *testing.T, admin *client, archive []byte) string {
	t.Helper()
	rec := postArchive(t, admin, archive)
	if rec.code != http.StatusSeeOther {
		t.Fatalf("stage %d %s", rec.code, rec.loc)
	}
	job := strings.Trim(strings.TrimPrefix(strings.Split(rec.loc, "?")[0], dashboard.PortableReviewPath), "/")
	if !validReviewJob(job) {
		t.Fatalf("job %q", job)
	}
	return job
}

func postArchive(t *testing.T, admin *client, archive []byte) resp {
	t.Helper()
	body, contentType := archiveMultipart(t, admin.csrf, archive)
	return admin.raw("POST", dashboard.PortableReviewPath, body, "Content-Type", contentType, "X-CSRF-Token", "")
}

func archiveMultipart(t *testing.T, csrf string, archive []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("csrf", csrf); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("archive", "contacts.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(archive); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), writer.FormDataContentType()
}
