package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// portableImportDir is the encrypted preview folder on the core data volume.
const portableImportDir = "portable-import"

var errLegacyRegistrationProof = errors.New("portable import requires a matching legacy source registration")

func openPortableStaging(dataDir string, key []byte) (*portableimport.Repository, error) {
	root, err := portableStagingPath(dataDir, key)
	if err != nil {
		return nil, err
	}
	return portableimport.OpenRepository(root, key)
}

func portableStagingPath(dataDir string, key []byte) (string, error) {
	if len(key) != sha256.Size {
		return "", portableimport.ErrKeyUnavailable
	}
	if dataDir == "" || filepath.Clean(dataDir) == DataDir {
		// The standard data volume is provisioned by the installation.
		return filepath.Join(DataDir, portableImportDir), nil
	}
	// Record the existing parent, then create and sync only the directories
	// below it. A retry uses that record when the children are already visible.
	if err := portableimport.ProvisionDirectory(dataDir); err != nil {
		return "", err
	}
	return filepath.Join(dataDir, portableImportDir), nil
}

func openDatabasePortableStaging(ctx context.Context, pool *sql.DB, dataDir string, key []byte) (*portableimport.Repository, error) {
	root, err := portableStagingPath(dataDir, key)
	if err != nil {
		return nil, err
	}
	const readIdentity = `SELECT installation_id, legacy_candidate, provisional FROM core.portable_installation_identity WHERE singleton`
	var id, candidate string
	var provisional bool
	err = pool.QueryRowContext(ctx, readIdentity).Scan(&id, &candidate, &provisional)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil && !provisional {
		return portableimport.OpenRepositoryWithInstallationID(root, key, id)
	}
	previousID := id
	if id == "" {
		// Retain an unambiguous legacy provenance identity when a backup has
		// no singleton or staging volume. Replay itself is scoped to the database.
		var first, last sql.NullString
		if err := pool.QueryRowContext(ctx, `SELECT MIN(installation_id), MAX(installation_id) FROM (
			SELECT installation_id FROM core.portable_contact_provenance
			UNION ALL
			SELECT installation_id FROM core.portable_document_provenance
		) AS provenance`).Scan(&first, &last); err != nil {
			return nil, err
		}
		if first != last && id == "" {
			return nil, errors.New("portable import provenance has multiple legacy installation identities")
		}
		if first.Valid && first == last {
			id = first.String
			provisional = false
		}
	}
	primary := id
	if provisional {
		primary = ""
	}
	confirmed, pending, err := recoverablePortableInstallation(ctx, pool, primary)
	if err != nil {
		return nil, err
	}
	if confirmed != "" {
		if id == "" || provisional {
			id = confirmed
			provisional = false
		} else {
			// Committed provenance supplies the primary namespace. Keep the
			// confirmed alternative for audit checks even on a fresh volume.
			candidate = confirmed
		}
	}
	if id != "" && !provisional && candidate == "" && pending != id {
		candidate = pending
	}
	var registered bool
	if id == "" || provisional {
		if err := pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+activePortableAudit+`
			entity IN ('portable_import_profile', 'portable_import_evidence')
			AND field IN ('registration_intent', 'registration_published'))`).Scan(&registered); err != nil {
			return nil, err
		}
		if registered && pending != "" {
			candidate = pending
		}
		legacy, err := portableimport.OpenLegacyRepository(root, key)
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, portableimport.ErrInvalidLegacyInstallationID) {
			return nil, err
		}
		if legacy != nil && ((previousID == "" && pending == "") || candidate == legacy.InstallationID()) {
			candidate = legacy.InstallationID()
			var current *portableimport.Repository
			if id != "" {
				current, err = portableimport.OpenRepositoryWithInstallationID(root, key, id)
				if err != nil {
					return nil, err
				}
			}
			id, err = legacyPortableStagingID(ctx, pool, current, legacy, registered)
			if err != nil {
				return nil, err
			}
		}
	}
	var registrationRecovery bool
	if id != "" && id == candidate {
		provisional = false
		candidate = ""
	} else if id == "" || (provisional && registered) {
		if registered && candidate == "" {
			return nil, errors.New("portable import registrations have no recoverable installation identity")
		}
		if id == "" {
			id, err = portableimport.NewInstallationID()
			if err != nil {
				return nil, err
			}
		}
		registrationRecovery = registered
		provisional = candidate != "" && !registrationRecovery
	}
	if !portableimport.ValidInstallationID(id) {
		return nil, errors.New("portable import legacy installation identity is invalid")
	}
	if _, err := pool.ExecContext(ctx, `WITH installed AS (
		INSERT INTO core.portable_installation_identity AS stored
			(installation_id, legacy_candidate, provisional, registration_recovery) VALUES ($1, $2, $3, $5)
		ON CONFLICT (singleton) DO UPDATE SET installation_id = EXCLUDED.installation_id, provisional = FALSE,
			legacy_candidate = EXCLUDED.legacy_candidate, registration_recovery = EXCLUDED.registration_recovery
		WHERE stored.provisional AND stored.installation_id = $4 AND NOT EXCLUDED.provisional
		RETURNING installation_id
	) INSERT INTO core.portable_installation_alias (installation_id)
	SELECT $4 FROM installed WHERE $4 <> '' AND installation_id <> $4
	UNION SELECT $6 WHERE $6 <> '' AND $6 <> $1 ON CONFLICT DO NOTHING`,
		id, candidate, provisional, previousID, registrationRecovery, pending); err != nil {
		return nil, err
	}
	if err := pool.QueryRowContext(ctx, readIdentity).Scan(&id, &candidate, &provisional); err != nil {
		return nil, err
	}
	return portableimport.OpenRepositoryWithInstallationID(root, key, id)
}

// Legacy registrations made before the first upload have no audited job to
// identify their namespace. A resubmitted registration can prove ownership
// by matching an active publication in the recorded legacy namespace. The
// original staging files may be absent after a restore.
func (a *portableReviewAdmin) recoverLegacyRegistration(ctx context.Context, profile *portableimport.Profile, evidence *portableimport.Evidence) error {
	if a.app.Pool == nil {
		return nil
	}
	var candidate string
	var recovery bool
	err := a.app.Pool.QueryRowContext(ctx, `SELECT legacy_candidate, registration_recovery
		FROM core.portable_installation_identity WHERE singleton`).Scan(&candidate, &recovery)
	if err != nil || !recovery {
		return err
	}
	namespaces, err := portableAuditNamespaces(ctx, a.app.Pool)
	if err != nil {
		return err
	}
	var verified string
	for _, namespace := range namespaces {
		matched, err := a.matchesLegacyRegistration(ctx, namespace, profile, evidence)
		if err != nil {
			return err
		}
		if matched {
			if verified != "" && verified != namespace {
				return portablesource.ErrConflict
			}
			verified = namespace
		}
	}
	if verified == "" {
		return errLegacyRegistrationProof
	}
	parent := a.app.portableParent
	var replacement *App
	if parent != nil {
		previous := parent.portableOwner()
		repo, err := a.repo().WithInstallationID(verified)
		if err != nil {
			return err
		}
		// This runtime is the primary. Its direct overlap names the temporary
		// namespace, while job routing still searches the other audited aliases.
		next, err := openPortableReviewNamespace(parent, parent.Store, repo, nil)
		if err != nil {
			return err
		}
		replacement = next.app
		replacement.portableOverlap = &portableReviewAdmin{app: previous}
	}
	// Uploads staged before proof still use the temporary namespace.
	// Keep it routable while new uploads use the verified identity.
	var adopted string
	err = a.app.Pool.QueryRowContext(ctx, `WITH prior AS (
		SELECT installation_id FROM core.portable_installation_identity
		WHERE singleton AND registration_recovery AND legacy_candidate = $2 FOR UPDATE
	), adopted AS (
		UPDATE core.portable_installation_identity AS chosen
		SET registration_recovery = FALSE, installation_id = $1, legacy_candidate = $1
		FROM prior WHERE chosen.singleton RETURNING chosen.installation_id, prior.installation_id AS previous
	), remembered AS (
		INSERT INTO core.portable_installation_alias (installation_id)
		SELECT previous FROM adopted WHERE previous <> $1 ON CONFLICT DO NOTHING
	) SELECT installation_id FROM adopted`, verified, candidate).Scan(&adopted)
	if err != nil {
		return err
	}
	if replacement != nil {
		parent.portableRuntime.Store(replacement)
	}
	return nil
}

func (a *portableReviewAdmin) matchesLegacyRegistration(ctx context.Context, namespace string, profile *portableimport.Profile, evidence *portableimport.Evidence) (bool, error) {
	if profile != nil {
		proof := *profile
		proof.FirmID = namespace
		entity, publication, err := portablesource.ProfileRegistrationAuditIDs(proof)
		if err != nil {
			return false, err
		}
		intent, err := portablesource.ProfileRegistrationIntentAuditID(proof)
		if err != nil {
			return false, err
		}
		var matched bool
		if err := a.app.Pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+activePortableAudit+`
			entity = 'portable_import_profile' AND entity_id = $1
			AND ((field = 'registration_published' AND id = $2) OR (field = 'registration_intent' AND id = $3)))`,
			entity, publication, intent).Scan(&matched); err != nil || matched {
			return matched, err
		}
	}
	if evidence != nil {
		proof := *evidence
		proof.FirmID = namespace
		return a.matchesLegacyEvidenceRegistration(ctx, proof, true)
	}
	return false, nil
}

func (a *portableReviewAdmin) matchesLegacyEvidencePublication(ctx context.Context, proof portableimport.Evidence) (bool, error) {
	return a.matchesLegacyEvidenceRegistration(ctx, proof, false)
}

func (a *portableReviewAdmin) matchesLegacyEvidenceRegistration(ctx context.Context, proof portableimport.Evidence, includeIntent bool) (bool, error) {
	entity := portablesource.EvidenceRegistrationAuditEntityID(proof.FirmID, proof.Reference)
	rows, err := a.app.Pool.QueryContext(ctx, `SELECT id, field, old_value`+activePortableAudit+`
		entity = 'portable_import_evidence' AND (field = 'registration_published' OR ($3 AND field = 'registration_intent'))
		AND entity_id = $1 AND new_value = $2`, entity, proof.Revision, includeIntent)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, field, previous string
		if err := rows.Scan(&id, &field, &previous); err != nil {
			return false, err
		}
		auditID := portablesource.EvidencePublicationAuditID
		if field == "registration_intent" {
			auditID = portablesource.EvidenceIntentAuditID
		}
		expected, err := auditID(string(entity), previous, proof)
		if err != nil {
			return false, err
		}
		if id == string(expected) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Recovered audit rows describe work in the database replaced by a restore.
const activePortableAudit = ` FROM core.audit_log
	LEFT JOIN core.portable_recovered_audit ON audit_id = id
	WHERE audit_id IS NULL AND `

// A published association confirms an identity. An intent paired with a
// staged job can locate registrations that still require exact proof.
func recoverablePortableInstallation(ctx context.Context, pool *sql.DB, primary string) (confirmed, pending string, err error) {
	rows, err := pool.QueryContext(ctx, `SELECT entity, entity_id, field, new_value`+activePortableAudit+`
		((entity = 'portable_import_binding' AND field IN ('source_association_intent', 'source_association_published', 'source_association_abandoned'))
		 OR (entity = 'portable_import_stage' AND field = 'state' AND new_value IN ('staged', 'cancelled')))`)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	type operation struct{ entityID, payload string }
	type binding struct {
		job, installation string
		field             string
		operation         operation
	}
	var bindings []binding
	terminal := make(map[operation]bool)
	staged, cancelled := make(map[string]bool), make(map[string]bool)
	for rows.Next() {
		var entity, id, field, value string
		if err := rows.Scan(&entity, &id, &field, &value); err != nil {
			return "", "", err
		}
		if entity == "portable_import_stage" {
			if value == "cancelled" {
				cancelled[id] = true
			} else {
				staged[id] = true
			}
			continue
		}
		_, tail, ok := strings.Cut(value, " firm=")
		installation, tail, hasJob := strings.Cut(tail, " job=")
		job, _, hasFields := strings.Cut(tail, " ")
		if ok && hasJob && hasFields && portableimport.ValidInstallationID(installation) && validReviewJob(job) {
			// The operation ID and sealed coordinates are identical in every
			// phase. Only the leading outcome label changes.
			_, payload, _ := strings.Cut(value, " ")
			key := operation{entityID: id, payload: payload}
			if field != "source_association_intent" {
				terminal[key] = true
			}
			bindings = append(bindings, binding{job: job, installation: installation, field: field, operation: key})
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	unresolved := make(map[string]bool)
	for _, bound := range bindings {
		if !staged[bound.job] || bound.installation == primary {
			continue
		}
		if bound.field == "source_association_published" {
			if confirmed != "" && confirmed != bound.installation {
				return "", "", errors.New("portable import associations have multiple legacy installation identities")
			}
			confirmed = bound.installation
			continue
		}
		if bound.field == "source_association_intent" && !cancelled[bound.job] && !terminal[bound.operation] {
			unresolved[bound.installation] = true
		}
	}
	// An unresolved intent in the confirmed namespace is already reachable
	// through that namespace. Only alternate namespaces need recovery here.
	delete(unresolved, confirmed)
	for installation := range unresolved {
		if pending != "" {
			return "", "", errors.New("portable import has unresolved associations in multiple legacy installation identities")
		}
		pending = installation
	}
	return confirmed, pending, nil
}

func legacyPortableStagingID(ctx context.Context, pool *sql.DB, current, repo *portableimport.Repository, registered bool) (string, error) {
	// The retained upload lock is created only after a live upload's owner
	// is verified. Source registration takes it before publishing, so a
	// published registration can predate the job's intake audit.
	rows, err := pool.QueryContext(ctx, `SELECT entity_id, SUM(CASE WHEN field = 'source_intake' AND new_value = 'recorded' THEN 1 ELSE 0 END) > 0
		`+activePortableAudit+`entity = 'portable_import_stage'
		GROUP BY entity_id HAVING SUM(CASE WHEN field = 'state' AND new_value = 'staged' THEN 1 ELSE 0 END) > 0`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	currentID := current.InstallationID()
	if !rows.Next() {
		return currentID, rows.Err()
	}
	if repo.InstallationID() == currentID {
		return currentID, nil
	}
	var legacyFound bool
	for {
		var job string
		var hasIntake bool
		if err := rows.Scan(&job, &hasIntake); err != nil {
			return "", err
		}
		useUploadLock := hasIntake || registered
		if validReviewJob(job) {
			if current != nil {
				found, err := hasAuditedStaging(ctx, current, job, useUploadLock)
				if err != nil {
					return "", err
				}
				if found {
					return currentID, nil
				}
			}
			if !legacyFound {
				legacyFound, err = hasAuditedStaging(ctx, repo, job, useUploadLock)
				if err != nil {
					return "", err
				}
			}
		}
		if !rows.Next() {
			break
		}
	}
	if legacyFound {
		return repo.InstallationID(), rows.Err()
	}
	return currentID, rows.Err()
}

func hasAuditedStaging(ctx context.Context, repo *portableimport.Repository, job string, useUploadLock bool) (bool, error) {
	scope := portableimport.Scope{Owner: repo.InstallationID(), Job: job}
	if useUploadLock {
		if found, err := repo.HasUploadHistory(scope); found || err != nil {
			return found, err
		}
	}
	_, err := repo.Resume(ctx, scope)
	if errors.Is(err, portableimport.ErrCancelled) {
		return true, nil
	}
	if errors.Is(err, portableimport.ErrNotPublished) || errors.Is(err, portableimport.ErrCorrupt) {
		return false, nil
	}
	return err == nil, err
}

func rememberLegacyStaging(ctx context.Context, pool *sql.DB, id string) error {
	_, err := pool.ExecContext(ctx, `UPDATE core.portable_installation_identity
		SET legacy_candidate = $1 WHERE singleton AND legacy_candidate = '' AND installation_id <> $1`, id)
	return err
}

// openPortableOverlap supports uploads published by the previous core after
// the replacement opened its repository. Only the recorded volume is eligible.
func openPortableOverlap(ctx context.Context, app *App, durable *practice.Durable, dataDir string, key []byte) (*portableReviewAdmin, error) {
	app = app.portableOwner()
	var candidate string
	if err := app.Pool.QueryRowContext(ctx, `SELECT legacy_candidate FROM core.portable_installation_identity WHERE singleton`).Scan(&candidate); err != nil {
		return nil, err
	}
	root, err := portableStagingPath(dataDir, key)
	if err != nil {
		return nil, err
	}
	repo, err := portableimport.OpenLegacyRepository(root, key)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, portableimport.ErrInvalidLegacyInstallationID) {
		repo, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	if repo == nil || repo.InstallationID() == app.portableStaging.InstallationID() {
		if candidate == "" || candidate == app.portableStaging.InstallationID() {
			return nil, nil
		}
		repo, err = app.portableStaging.WithInstallationID(candidate)
		if err != nil {
			return nil, err
		}
	}
	// Retain the namespace before old writers can publish during cutover.
	// The candidate only locates audit rows. Routing still requires an audited
	// upload owned by the requesting administrator.
	if candidate == "" {
		if err := rememberLegacyStaging(ctx, app.Pool, repo.InstallationID()); err != nil {
			return nil, err
		}
	}
	if _, err := app.Pool.ExecContext(ctx, `INSERT INTO core.portable_installation_alias (installation_id)
		SELECT $1::text UNION SELECT $2::text WHERE $2 <> '' ON CONFLICT DO NOTHING`, repo.InstallationID(), candidate); err != nil {
		return nil, err
	}
	return openPortableReviewNamespace(app, durable, repo, app.portableStaging)
}

func openPortableReviewNamespace(app *App, durable *practice.Durable, repo, peer *portableimport.Repository) (*portableReviewAdmin, error) {
	parent := app.portableParent
	if parent == nil {
		parent = app
	}
	namespace := &App{
		Pool: app.Pool, Store: app.Store, Audit: app.Audit, Users: app.Users, Practice: app.Practice, backups: app.backups,
		Identity:        parent.Identity,
		docs:            app.docs,
		portableStaging: repo, portableOverlapPrimary: peer, portableParent: parent,
	}
	source, err := openPortableSource(repo, namespace.portableAudit(), app.Users)
	if err != nil {
		return nil, err
	}
	namespace.portableSource = source
	namespace.portableApproval, err = openPortableApproval(namespace)
	if err != nil {
		return nil, err
	}
	commit, err := openPortableCommit(namespace, durable)
	if err != nil {
		return nil, err
	}
	namespace.portableCommit = commit
	if namespace.docs != nil {
		namespace.portableDocumentApproval, err = openPortableDocumentApproval(namespace, namespace.docs.Files)
		if err != nil {
			return nil, err
		}
	}
	return &portableReviewAdmin{app: namespace}, nil
}

// Publish a complete portable service only after recovery identifies which
// staging and association records belong to the current database.
func (a *App) openPortableRuntime(ctx context.Context, durable *practice.Durable, dataDir string, key []byte) error {
	var isolated bool
	if err := a.Pool.QueryRowContext(ctx, `SELECT
		to_regclass('core.portable_contact_provenance_dataset_source') IS NOT NULL AND
		to_regclass('core.portable_document_provenance_dataset_source') IS NOT NULL`).Scan(&isolated); err != nil {
		return err
	}
	if !isolated {
		return errors.New("portable imports require a unique reservation for each previously imported source record")
	}
	staging, err := openDatabasePortableStaging(ctx, a.Pool, dataDir, key)
	if err != nil {
		return err
	}
	review, err := openPortableReviewNamespace(a, durable, staging, nil)
	if err != nil {
		return err
	}
	owner := review.app
	owner.portableOverlap, err = openPortableOverlap(ctx, owner, durable, dataDir, key)
	if err != nil {
		return err
	}
	a.portableRuntime.Store(owner)
	return nil
}

func (a *App) portableOwner() *App {
	if owner := a.portableRuntime.Load(); owner != nil {
		return owner
	}
	return a
}

// PortableStaging returns the encrypted preview repository opened with the
// field key. It has no HTTP route.
func (a *App) PortableStaging() *portableimport.Repository {
	if a == nil {
		return nil
	}
	return a.portableOwner().portableStaging
}
