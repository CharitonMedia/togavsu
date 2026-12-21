package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablemycase"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// portableArchiveMax matches portableimport's default archive ceiling. The
// upload reader stops at this size in memory. ParseMultipartForm is not used,
// so the standard library cannot spill the plaintext archive to a temporary file.
const portableArchiveMax = 32 << 20

// portableReviewAdmin serves the administrator review screen from the encrypted
// staging repository. Source evidence review and confirmation use the
// association service. Contact approval does not write firm records. Commit is
// a separate action for a stored new-contact approval.
type portableReviewAdmin struct {
	app *App
}

func (a *portableReviewAdmin) forJob(ctx context.Context, p domain.Principal, job string) *portableReviewAdmin {
	if a == nil || a.app == nil || !validReviewJob(job) {
		return a
	}
	a = &portableReviewAdmin{app: a.app.portableOwner()}
	if a.repo() == nil {
		return a
	}
	if legacy := a.app.portableOverlap; legacy != nil {
		if scope, ok := legacy.ownedScope(ctx, p, job); ok && legacy.installOwned(scope) {
			return legacy
		}
	}
	if a.app.Pool != nil && a.app.Store != nil && a.app.portableOverlapPrimary == nil {
		if scope, ok := a.ownedScope(ctx, p, job); ok && a.installOwned(scope) {
			return a
		}
		namespaces, err := portableAuditNamespaces(ctx, a.app.Pool)
		if err != nil {
			return a
		}
		for _, id := range namespaces {
			if id == "" || id == a.repo().InstallationID() {
				continue
			}
			if current, err := a.forInstallation(id); err == nil {
				if scope, ok := current.ownedScope(ctx, p, job); ok && current.installOwned(scope) {
					return current
				}
			}
		}
	}
	return a
}

func (a *portableReviewAdmin) forInstallation(id string) (*portableReviewAdmin, error) {
	a = &portableReviewAdmin{app: a.app.portableOwner()}
	if id == a.repo().InstallationID() {
		return a, nil
	}
	if overlap := a.app.portableOverlap; overlap != nil && overlap.repo().InstallationID() == id {
		return overlap, nil
	}
	repo, err := a.repo().WithInstallationID(id)
	if err != nil {
		return nil, err
	}
	namespace, err := openPortableReviewNamespace(a.app, a.app.Store, repo, a.repo())
	if err == nil {
		namespace.app.portableOverlap = a.app.portableOverlap
	}
	return namespace, err
}

func (a *portableReviewAdmin) overlapPeer() *portableimport.Repository {
	owner := a.app.portableOwner()
	if owner.portableOverlap != nil {
		return owner.portableOverlap.repo()
	}
	return owner.portableOverlapPrimary
}

// Serialize database evidence history reads and publications on the staging volume.
// Call after locking the upload and before taking either evidence lock.
func (a *portableReviewAdmin) lockOverlapEvidence(ctx context.Context) (func(), error) {
	if a.app.Pool == nil && a.overlapPeer() == nil {
		return func() {}, nil
	}
	return a.lockUpload(ctx, portableimport.Scope{Owner: "portable-import-overlap", Job: "evidence"})
}

// A namespace can still have active audit history after its volume is gone.
const portableNamespaceQuery = `SELECT installation_id FROM core.portable_installation_identity
	UNION SELECT legacy_candidate FROM core.portable_installation_identity WHERE legacy_candidate <> ''
	UNION SELECT installation_id FROM core.portable_installation_alias`

func portableAuditNamespaces(ctx context.Context, pool *sql.DB) ([]string, error) {
	rows, err := pool.QueryContext(ctx, portableNamespaceQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		names = append(names, id)
	}
	return names, rows.Err()
}

func (a *portableReviewAdmin) evidencePublicationRows(ctx context.Context, reference string) (*sql.Rows, error) {
	return a.evidenceRegistrationRows(ctx, reference, `field = 'registration_published'`)
}

func (a *portableReviewAdmin) evidenceRegistrationRows(ctx context.Context, reference, filter string) (*sql.Rows, error) {
	names, err := portableAuditNamespaces(ctx, a.app.Pool)
	if err != nil {
		return nil, err
	}
	local := a.repo().InstallationID()
	if !slices.Contains(names, local) {
		names = append(names, local)
	}
	args := make([]any, 0, len(names))
	placeholders := make([]string, 0, len(names))
	for _, id := range names {
		args = append(args, portablesource.EvidenceRegistrationAuditEntityID(id, reference))
		placeholders = append(placeholders, "?")
	}
	query := `WITH registrations AS (SELECT id, entity_id, field, old_value, new_value, created_at` + activePortableAudit +
		`entity = 'portable_import_evidence' AND entity_id IN (` + strings.Join(placeholders, ", ") + `))
		SELECT id, entity_id, old_value, new_value FROM registrations AS registration WHERE ` + filter
	return a.app.Pool.QueryContext(ctx, db.Rebind(query, "postgres"), args...)
}

// The database can retain a publication intent even when its installation
// marker was lost with the old staging volume. Retry the most recent
// unfinished revision exactly, using its recorded predecessors. Older
// attempts could be left behind before the repository advanced its pointer.
func (a *portableReviewAdmin) pendingEvidencePredecessors(ctx context.Context, evidence portableimport.Evidence) (map[string]string, error) {
	rows, err := a.evidenceRegistrationRows(ctx, evidence.Reference, `field = 'registration_intent' AND NOT EXISTS (
		SELECT 1 FROM registrations outcome WHERE outcome.field = 'registration_published'
		AND ((outcome.entity_id = registration.entity_id AND outcome.new_value = registration.new_value AND outcome.old_value = registration.old_value)
		OR (outcome.new_value <> registration.new_value AND outcome.created_at > registration.created_at))
	) ORDER BY registration.created_at DESC, registration.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pending := make(map[string]string)
	var latest string
	for rows.Next() {
		var id, entity, previous, revision string
		if err := rows.Scan(&id, &entity, &previous, &revision); err != nil {
			return nil, err
		}
		if latest == "" {
			latest = revision
		}
		if revision != latest {
			continue
		}
		expected, err := portablesource.EvidenceIntentAuditID(entity, previous, evidence)
		if err != nil {
			return nil, err
		}
		if revision != evidence.Revision || id != string(expected) {
			return nil, portablesource.ErrConflict
		}
		if old, found := pending[entity]; found && old != previous {
			return nil, portablesource.ErrConflict
		}
		pending[entity] = previous
	}
	return pending, rows.Err()
}

func (a *portableReviewAdmin) restorePendingEvidence(ctx context.Context, repo *portableimport.Repository, evidence portableimport.Evidence) error {
	current, found, err := repo.CurrentEvidenceRevision(ctx, evidence.FirmID, evidence.Reference)
	if err != nil || !found || current == evidence.Revision {
		return err
	}
	outgoing := a.outgoingEvidenceRevision(ctx, evidence)
	if verified, err := outgoing(current); err != nil || !verified {
		return err
	}
	return repo.RestoreEvidenceFromHistory(ctx, evidence, current, false, outgoing)
}

func (a *portableReviewAdmin) outgoingEvidenceRevision(ctx context.Context, evidence portableimport.Evidence) func(string) (bool, error) {
	entity := portablesource.EvidenceRegistrationAuditEntityID(evidence.FirmID, evidence.Reference)
	return func(revision string) (bool, error) {
		var historical bool
		err := a.app.Pool.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE audit_id IS NOT NULL) > 0
			AND COUNT(*) FILTER (WHERE audit_id IS NULL) = 0
			FROM core.audit_log LEFT JOIN core.portable_recovered_audit ON audit_id = id
			WHERE entity = 'portable_import_evidence' AND entity_id = $1 AND new_value = $2
			AND field IN ('registration_intent', 'registration_published')`, entity, revision).Scan(&historical)
		return historical, err
	}
}

// Evidence history is a graph of publication predecessors. Multiple heads
// indicate independent writers. A known revision is current only if it is the
// unique head and reaches every publication in the database.
type evidenceHistory struct {
	previous map[string][]string
	onPeer   map[string]bool
}

func (h evidenceHistory) heads() []string {
	superseded := make(map[string]bool)
	for _, predecessors := range h.previous {
		for _, revision := range predecessors {
			superseded[revision] = true
		}
	}
	var heads []string
	for revision := range h.previous {
		if !superseded[revision] {
			heads = append(heads, revision)
		}
	}
	slices.Sort(heads)
	return heads
}

func (h evidenceHistory) stale(revision string) bool {
	if _, published := h.previous[revision]; !published {
		for _, predecessors := range h.previous {
			if slices.Contains(predecessors, revision) {
				return true
			}
		}
		return false
	}
	if !slices.Equal(h.heads(), []string{revision}) {
		return true
	}
	reachable := make(map[string]bool)
	queue := []string{revision}
	for len(queue) != 0 {
		next := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if _, published := h.previous[next]; reachable[next] || !published {
			continue
		}
		reachable[next] = true
		queue = append(queue, h.previous[next]...)
	}
	return len(reachable) != len(h.previous)
}

func (a *portableReviewAdmin) readEvidenceHistory(ctx context.Context, reference string) (evidenceHistory, error) {
	history := evidenceHistory{previous: make(map[string][]string), onPeer: make(map[string]bool)}
	if a.app.Pool == nil {
		return history, nil
	}
	var peerID domain.ID
	if peer := a.overlapPeer(); peer != nil {
		peerID = portablesource.EvidenceRegistrationAuditEntityID(peer.InstallationID(), reference)
	}
	rows, err := a.evidencePublicationRows(ctx, reference)
	if err != nil {
		return evidenceHistory{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, entityID, previous, revision string
		if err := rows.Scan(&id, &entityID, &previous, &revision); err != nil {
			return evidenceHistory{}, err
		}
		predecessors := history.previous[revision]
		if previous != "" {
			predecessors = append(predecessors, strings.Split(previous, "\n")...)
		}
		history.previous[revision] = predecessors
		if entityID == string(peerID) {
			history.onPeer[revision] = true
		}
	}
	return history, rows.Err()
}

func (a *portableReviewAdmin) overlapEvidenceHistory(ctx context.Context, reference, revision string) (stale, peerPublished bool, err error) {
	history, err := a.readEvidenceHistory(ctx, reference)
	if err != nil {
		return false, false, err
	}
	return history.stale(revision), history.onPeer[revision], nil
}

// The target must already be the verified database head. Replace a historical
// pointer or advance past a known publication. Preserve active intents.
func (a *portableReviewAdmin) canRestoreEvidencePointer(ctx context.Context, install, reference, revision, current string) (recoverable, advance bool, err error) {
	if a.app.Pool == nil {
		return false, false, nil
	}
	var targetPublished, currentPublished, currentHistorical, currentActive bool
	err = a.app.Pool.QueryRowContext(ctx, `SELECT
		COUNT(*) FILTER (WHERE new_value = $2 AND field = 'registration_published' AND audit_id IS NULL) > 0,
		COUNT(*) FILTER (WHERE new_value = $3 AND field = 'registration_published' AND audit_id IS NULL) > 0,
		COUNT(*) FILTER (WHERE new_value = $3 AND audit_id IS NOT NULL) > 0,
		COUNT(*) FILTER (WHERE new_value = $3 AND audit_id IS NULL) > 0
		FROM core.audit_log LEFT JOIN core.portable_recovered_audit ON audit_id = id
		WHERE entity = 'portable_import_evidence' AND entity_id = $1
		AND field IN ('registration_intent', 'registration_published')`,
		portablesource.EvidenceRegistrationAuditEntityID(install, reference), revision, current).
		Scan(&targetPublished, &currentPublished, &currentHistorical, &currentActive)
	return targetPublished && (currentPublished || currentHistorical && !currentActive), currentPublished, err
}

// The caller holds the shared registration lock and has checked the
// publication against the submitted evidence bytes.
func (a *portableReviewAdmin) restoreEvidencePointer(ctx context.Context, repo *portableimport.Repository, evidence portableimport.Evidence) error {
	if a.app.Pool == nil {
		return nil
	}
	current, found, err := repo.CurrentEvidenceRevision(ctx, evidence.FirmID, evidence.Reference)
	if err != nil || !found || current == evidence.Revision {
		return err
	}
	recoverable, advance, err := a.canRestoreEvidencePointer(ctx, evidence.FirmID, evidence.Reference, evidence.Revision, current)
	if err != nil || !recoverable {
		return err
	}
	return repo.RestoreEvidenceFromHistory(ctx, evidence, current, advance, a.outgoingEvidenceRevision(ctx, evidence))
}

// Only an explicit registration can reattest a historical write. The
// retained acknowledgment and the historical audit must both match its bytes.
func (a *portableReviewAdmin) prepareEvidenceRegistration(ctx context.Context, repo *portableimport.Repository, evidence portableimport.Evidence) error {
	if err := a.restoreEvidencePointer(ctx, repo, evidence); err != nil {
		return err
	}
	entity := portablesource.EvidenceRegistrationAuditEntityID(evidence.FirmID, evidence.Reference)
	rows, err := a.app.Pool.QueryContext(ctx, `SELECT id, field, old_value FROM core.audit_log
		JOIN core.portable_recovered_audit ON audit_id = id WHERE entity = 'portable_import_evidence'
		AND entity_id = $1 AND field IN ('registration_intent', 'registration_published') AND new_value = $2`, entity, evidence.Revision)
	if err != nil {
		return err
	}
	defer rows.Close()
	var historical bool
	for rows.Next() {
		historical = true
		var id, field, previous string
		if err := rows.Scan(&id, &field, &previous); err != nil {
			return err
		}
		auditID := portablesource.EvidencePublicationAuditID
		if field == "registration_intent" {
			auditID = portablesource.EvidenceIntentAuditID
		}
		expected, err := auditID(string(entity), previous, evidence)
		if err != nil {
			return err
		}
		if id == string(expected) {
			return repo.PrepareEvidenceReattestation(ctx, evidence)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if historical {
		return portablesource.ErrConflict
	}
	return nil
}

func (a *portableReviewAdmin) checkSourceEvidence(ctx context.Context, profileID, reference, revision string) error {
	_, err := a.sourceEvidence(ctx, profileID, reference, revision)
	return err
}

// Called under the shared evidence lock before the approval services read
// the repository pointer.
func (a *portableReviewAdmin) reconcileSourceEvidence(ctx context.Context, profileID, reference, revision string) error {
	if a.app.Pool == nil {
		return nil
	}
	evidence, err := a.sourceEvidence(ctx, profileID, reference, revision)
	if err != nil {
		return err
	}
	return a.restoreEvidencePointer(ctx, a.repo(), evidence)
}

func (a *portableReviewAdmin) sourceEvidence(ctx context.Context, profileID, reference, revision string) (portableimport.Evidence, error) {
	if a.app.Pool == nil {
		return portableimport.Evidence{}, nil
	}
	evidence, ok, err := a.repo().Evidence(ctx, a.repo().InstallationID(), reference, revision)
	if err != nil || !ok {
		return portableimport.Evidence{}, sourceUnavailable()
	}
	if err := a.checkEvidencePublication(ctx, evidence, true); err != nil {
		return portableimport.Evidence{}, err
	}
	return evidence, a.checkEvidenceProfile(ctx, profileID, evidence)
}

func (a *portableReviewAdmin) checkEvidenceProfile(ctx context.Context, profileID string, evidence portableimport.Evidence) error {
	return a.checkRegisteredProfile(ctx, portableimport.Profile{
		FirmID: evidence.FirmID, ID: profileID, Namespace: evidence.Namespace,
		SourceSystem: evidence.SourceSystem, DatasetID: evidence.DatasetID,
	}, true)
}

func (a *portableReviewAdmin) checkEvidencePublication(ctx context.Context, evidence portableimport.Evidence, requireLocal bool) error {
	if a.app.Pool == nil {
		return nil
	}
	stale, _, err := a.overlapEvidenceHistory(ctx, evidence.Reference, evidence.Revision)
	if err != nil {
		return sourceUnavailable()
	}
	if stale {
		return sourceStale()
	}
	localID := portablesource.EvidenceRegistrationAuditEntityID(a.repo().InstallationID(), evidence.Reference)
	rows, err := a.evidencePublicationRows(ctx, evidence.Reference)
	if err != nil {
		return sourceUnavailable()
	}
	defer rows.Close()
	var publishedLocally bool
	for rows.Next() {
		var id, entityID, previous, revision string
		if err := rows.Scan(&id, &entityID, &previous, &revision); err != nil {
			return sourceUnavailable()
		}
		if revision != evidence.Revision {
			continue
		}
		expected, err := portablesource.EvidencePublicationAuditID(entityID, previous, evidence)
		if err != nil || id != string(expected) {
			return sourceStale()
		}
		publishedLocally = publishedLocally || entityID == string(localID)
	}
	if rows.Err() != nil || requireLocal && !publishedLocally {
		return sourceUnavailable()
	}
	return nil
}

// Legacy evidence is owned by this database only when a registration for the
// reference was recorded here. An intent also covers a publisher interrupted
// between advancing its staging pointer and recording the outcome.
func (a *portableReviewAdmin) hasPeerEvidenceAudit(ctx context.Context, peer, reference string) (bool, error) {
	var exists bool
	err := a.app.Pool.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1`+activePortableAudit+`entity = 'portable_import_evidence'
		AND entity_id = $1 AND field IN ('registration_intent', 'registration_published')
	)`, portablesource.EvidenceRegistrationAuditEntityID(peer, reference)).Scan(&exists)
	return exists, err
}

func sameOverlapEvidence(evidence, other portableimport.Evidence) bool {
	return evidence.Namespace == other.Namespace && evidence.SourceSystem == other.SourceSystem &&
		evidence.DatasetID == other.DatasetID && bytes.Equal(evidence.Payload, other.Payload)
}

// lockUpload is the shared per-upload exclusion on the staging volume.
// Acquire it before repository root, evidence, or scope locks. Release it
// before returning. Do not call it while already holding it or any of those
// repository locks.
func (a *portableReviewAdmin) lockUpload(ctx context.Context, scope portableimport.Scope) (func(), error) {
	repo := a.repo()
	if repo == nil {
		return nil, reviewUnavailable()
	}
	release, err := repo.LockUpload(ctx, scope)
	if err != nil {
		return nil, sourceUnavailable()
	}
	return release, nil
}

func (a *portableReviewAdmin) Review(r *http.Request, p domain.Principal, job string) (dashboard.PortableReviewPage, error) {
	a = a.forJob(r.Context(), p, job)
	if err := reviewAdmin(p); err != nil {
		return dashboard.PortableReviewPage{}, err
	}
	page := closedReview()
	if job == "" {
		return page, nil
	}
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok {
		page.Unavailable = true
		return page, nil
	}
	repo := a.repo()
	if repo == nil {
		page.Unavailable = true
		return page, nil
	}
	preview, err := repo.Resume(r.Context(), scope)
	if errors.Is(err, portableimport.ErrCancelled) {
		page.Job = job
		page.Cancelled = true
		return page, nil
	}
	if err != nil {
		page.Unavailable = true
		return page, nil
	}
	if !reviewStillClosed(preview) {
		page.Unavailable = true
		return page, nil
	}
	page = publicReview(job, preview)
	if !a.installOwned(scope) {
		page.EvidenceState = dashboard.PortableEvidenceEarlier
		return page, nil
	}
	page = a.decorateSource(r.Context(), p, scope, page)
	page, unmapped := a.decorateApproval(r.Context(), p, scope, page)
	if page.EvidenceState == dashboard.PortableEvidenceConfirmed &&
		(page.ApprovalState == dashboard.PortableApprovalStateOpen || page.ApprovalState == dashboard.PortableApprovalStateEmpty ||
			page.ApprovalState == dashboard.PortableApprovalStateRequiredCustomFields) {
		verified, err := repo.VerifiedPreview(r.Context(), scope)
		if err != nil {
			page = publicReview(job, preview)
			page.Unavailable = true
			return page, nil
		}
		paginatePortableAnomalies(&page, r.URL.Query().Get("anomaly_page"), unmapped, verified.Findings, verified.NativeFindings)
	}
	return page, nil
}

func (a *portableReviewAdmin) Stage(r *http.Request, p domain.Principal) (string, error) {
	if err := reviewAdmin(p); err != nil {
		return "", err
	}
	repo := a.repo()
	if repo == nil {
		return "", reviewUnavailable()
	}
	upload, err := readPortableUpload(r, portableArchiveMax)
	if err != nil {
		return "", err
	}
	job, err := newOpaqueJob()
	if err != nil {
		return "", reviewRejected()
	}
	archive, source, err := upload.canonicalArchive(r.Context(), job)
	if err != nil {
		return "", err
	}
	if a.app.Pool != nil {
		var installationID string
		if err := a.app.Pool.QueryRowContext(r.Context(), `SELECT installation_id FROM core.portable_installation_identity
			WHERE singleton`).Scan(&installationID); err != nil {
			return "", reviewUnavailable()
		}
		a, err = a.forInstallation(installationID)
		if err != nil {
			return "", reviewUnavailable()
		}
		repo = a.repo()
	}
	scope, ok := a.installScope(job)
	if !ok {
		return "", reviewRejected()
	}
	if err := a.recordTransition(r.Context(), p, job, "stage_requested"); err != nil {
		return "", err
	}
	preview, err := repo.StageConverted(r.Context(), scope, bytes.NewReader(archive), int64(len(archive)), source)
	if err != nil {
		cancelFailedPortableUpload(r.Context(), repo, scope)
		return "", stageFailure(err)
	}
	if !reviewStillClosed(preview) {
		cancelFailedPortableUpload(r.Context(), repo, scope)
		return "", reviewRejected()
	}
	if err := a.finishStage(r.Context(), p, scope); err != nil {
		cancelFailedPortableUpload(r.Context(), repo, scope)
		return "", err
	}
	return job, nil
}

func (a *portableReviewAdmin) finishStage(ctx context.Context, p domain.Principal, scope portableimport.Scope) error {
	if a.app.Pool == nil {
		return a.recordTransition(ctx, p, scope.Job, "staged")
	}
	return audit.WithTx(ctx, a.app.Pool, func(ctx context.Context) error {
		var identity string
		if err := audit.Tx(ctx, a.app.Pool).QueryRowContext(ctx, `UPDATE core.portable_installation_identity
			SET provisional = FALSE WHERE singleton AND installation_id = $1 RETURNING installation_id`, scope.Owner).Scan(&identity); err != nil {
			return reviewUnavailable()
		}
		return a.recordTransition(ctx, p, scope.Job, "staged")
	})
}

func cancelFailedPortableUpload(ctx context.Context, repo *portableimport.Repository, scope portableimport.Scope) {
	if err := repo.CancelIfPresent(context.WithoutCancel(ctx), scope); err != nil {
		log.Printf("core: portable staging could not clean up a failed upload: %v", err)
	}
}

func (a *App) sweepPortableStaging(ctx context.Context, now time.Time) error {
	hours, err := a.intSetting(ctx, "migration.portable_staging_retention_hours")
	if err != nil {
		return err
	}
	keep, err := time.ParseDuration(strconv.Itoa(hours) + "h")
	if err != nil {
		return err
	}
	staging := a.PortableStaging()
	if staging == nil {
		if a.portableCleanup == nil {
			return nil
		}
		return a.portableCleanup(ctx, now.Add(-keep))
	}
	if a.Pool == nil || a.portableAudit().ready() != nil {
		_, err = staging.Cleanup(ctx, now.Add(-keep))
		return err
	}
	rows, err := a.Pool.QueryContext(ctx, `SELECT DISTINCT stage.entity_id, namespace.installation_id
		FROM core.audit_log stage
		CROSS JOIN (`+portableNamespaceQuery+`) namespace
		WHERE stage.entity = 'portable_import_stage' AND stage.field = 'state' AND stage.new_value = 'staged'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var scopes []portableimport.Scope
	for rows.Next() {
		var job, owner string
		if err := rows.Scan(&job, &owner); err != nil {
			return err
		}
		scopes = append(scopes, portableimport.Scope{Owner: owner, Job: job})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = staging.CleanupHistorical(ctx, now.Add(-keep), scopes, a.portableApprovalIntentResolved, a.portableApprovalIntentsClosed)
	return err
}

func (a *App) portableApprovalIntentResolved(ctx context.Context, intentID, outcomeID string) (bool, error) {
	audit := a.portableAudit()
	intent, err := audit.Get(ctx, domain.ID(intentID))
	if errors.Is(err, repository.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	outcome, err := audit.Get(ctx, domain.ID(outcomeID))
	if errors.Is(err, repository.ErrNotFound) {
		return audit.SettleHistoricalApproval(ctx, intent.ID, domain.ID(outcomeID))
	}
	return err == nil && matchesApprovalOutcome(intent, outcome), err
}

func (a *App) portableApprovalIntentsClosed(ctx context.Context) (bool, error) {
	if a.Pool == nil || a.portableAudit().ready() != nil {
		return false, nil
	}
	var closed bool
	err := a.Pool.QueryRowContext(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM core.audit_log intent
		WHERE intent.entity IN ('portable_contact_approval', 'portable_document_approval')
		AND intent.field = 'approval_intent'
		AND NOT EXISTS (SELECT 1 FROM core.portable_recovered_audit WHERE audit_id = intent.id)
		AND NOT EXISTS (
			SELECT 1 FROM core.audit_log closure
			WHERE closure.entity = 'portable_import_audit' AND closure.entity_id = intent.id
			AND closure.field = 'approval_restore_closed'
			AND NOT EXISTS (SELECT 1 FROM core.portable_recovered_audit WHERE audit_id = closure.id)
		)
		AND NOT EXISTS (
			SELECT 1 FROM core.audit_log outcome WHERE outcome.entity = intent.entity AND outcome.entity_id = intent.entity_id
			AND outcome.actor_id = intent.actor_id
			AND (outcome.created_at, outcome.id) > (intent.created_at, intent.id)
			AND outcome.field IN ('approval_published', 'approval_abandoned')
			AND NOT EXISTS (SELECT 1 FROM core.portable_recovered_audit WHERE audit_id = outcome.id)
			AND (outcome.old_value = intent.id OR (outcome.old_value = ''
				AND (outcome.new_value = intent.new_value
					OR substring(outcome.new_value from '^revision=([0-9a-f]{64})( |$)') =
						COALESCE(substring(intent.new_value from '"preview_revision"[[:space:]]*:[[:space:]]*"([0-9a-f]{64})"'), intent.new_value))
				AND NOT EXISTS (
					SELECT 1 FROM core.audit_log later
					WHERE later.entity = intent.entity AND later.entity_id = intent.entity_id
					AND later.actor_id = intent.actor_id AND later.field = 'approval_intent'
					AND (later.created_at, later.id) > (intent.created_at, intent.id)
					AND (later.created_at, later.id) < (outcome.created_at, outcome.id)
					AND NOT EXISTS (SELECT 1 FROM core.portable_recovered_audit WHERE audit_id = later.id)
				)
			))
		)
	)`).Scan(&closed)
	return closed, err
}

func (a *portableReviewAdmin) Reload(r *http.Request, p domain.Principal, job string) error {
	a = a.forJob(r.Context(), p, job)
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok {
		return reviewUnavailable()
	}
	repo := a.repo()
	if repo == nil {
		return reviewUnavailable()
	}
	preview, err := repo.Resume(r.Context(), scope)
	if err != nil {
		return reviewFailure(err)
	}
	if !reviewStillClosed(preview) {
		return reviewUnavailable()
	}
	return nil
}

func (a *portableReviewAdmin) Cancel(r *http.Request, p domain.Principal, job string) error {
	a = a.forJob(r.Context(), p, job)
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok {
		return reviewUnavailable()
	}
	repo := a.repo()
	if repo == nil {
		return reviewUnavailable()
	}
	release, err := a.lockUpload(r.Context(), scope)
	if err != nil {
		return err
	}
	defer release()
	_, err = repo.Resume(r.Context(), scope)
	if err != nil && !errors.Is(err, portableimport.ErrCancelled) {
		return reviewFailure(err)
	}
	if err == nil && a.installOwned(scope) {
		// Cancellation still checks the seals against the audit after recovery.
		if approval := a.approval(); approval != nil {
			_ = approval.RecoverPublishedOutcome(r.Context(), p, scope)
		}
		if approval := a.app.PortableDocumentApproval(); approval != nil {
			_ = approval.RecoverPublishedOutcome(r.Context(), p, scope)
		}
	}
	if err := a.recordTransition(r.Context(), p, job, "cancel_requested"); err != nil {
		return err
	}
	if err := repo.CancelWithApprovalHistory(r.Context(), scope, a.app.portableApprovalIntentResolved, a.app.portableApprovalIntentsClosed); err != nil {
		return reviewUnavailable()
	}
	return a.recordTransition(r.Context(), p, job, "cancelled")
}

// Record the intent before touching the encrypted store and the outcome before
// acknowledging the operation. Only the opaque job ID and fixed states enter the log.
func (a *portableReviewAdmin) recordTransition(ctx context.Context, p domain.Principal, job, state string) error {
	if a.app.Audit == nil {
		return reviewUnavailable()
	}
	_, err := a.app.portableAudit().Record(ctx, p, audit.Change{
		Entity: "portable_import_stage", EntityID: domain.ID(job), Field: "state", New: state,
	})
	if err != nil {
		return reviewUnavailable()
	}
	return nil
}

func (a *portableReviewAdmin) repo() *portableimport.Repository {
	if a == nil || a.app == nil {
		return nil
	}
	return a.app.PortableStaging()
}

// ownedScope checks the administrator and the staged-upload actor before it
// looks at a repository scope. The installation scope is used when that upload
// is present. Otherwise the uploader's earlier user-id scope is used. A missing
// upload and another administrator's upload fail before either lookup.
func (a *portableReviewAdmin) ownedScope(ctx context.Context, p domain.Principal, job string) (portableimport.Scope, bool) {
	if reviewAdmin(p) != nil || a.app == nil || a.app.Audit == nil || !validReviewJob(job) || a.repo() == nil {
		return portableimport.Scope{}, false
	}
	actor, ok := a.stagedActor(ctx, job)
	if !ok || actor != p.UserID {
		return portableimport.Scope{}, false
	}
	if scope, ok := a.installScope(job); ok {
		present, err := a.scopePresent(ctx, scope)
		if present {
			return scope, true
		}
		if err != nil {
			return portableimport.Scope{}, false
		}
	}
	legacy, ok := a.legacyScope(p, job)
	if !ok {
		return portableimport.Scope{}, false
	}
	present, err := a.scopePresent(ctx, legacy)
	if err != nil || !present {
		return portableimport.Scope{}, false
	}
	return legacy, true
}

func (a *portableReviewAdmin) legacyScope(p domain.Principal, job string) (portableimport.Scope, bool) {
	owner := string(p.UserID)
	repo := a.repo()
	if repo == nil || owner == "" || strings.Contains(owner, "\x00") || owner == repo.InstallationID() {
		return portableimport.Scope{}, false
	}
	return portableimport.Scope{Owner: owner, Job: job}, true
}

func (a *portableReviewAdmin) installOwned(scope portableimport.Scope) bool {
	repo := a.repo()
	return repo != nil && portableimport.ValidInstallationID(scope.Owner) && scope.Owner == repo.InstallationID()
}

func (a *portableReviewAdmin) scopePresent(ctx context.Context, scope portableimport.Scope) (bool, error) {
	repo := a.repo()
	if repo == nil {
		return false, reviewUnavailable()
	}
	_, err := repo.Resume(ctx, scope)
	if errors.Is(err, portableimport.ErrCancelled) {
		return true, nil
	}
	if err == nil {
		// The retained volume can predate an active database cancellation.
		// Its live preview then has no authority to resume the upload.
		if cancelled, err := a.stagingCancelled(ctx, scope.Job); err != nil || cancelled {
			return false, reviewUnavailable()
		}
		return true, nil
	}
	if errors.Is(err, portableimport.ErrNotPublished) {
		return false, nil
	}
	return false, err
}

func (a *portableReviewAdmin) stagingCancelled(ctx context.Context, job string) (bool, error) {
	if a.app.Pool == nil {
		return false, nil
	}
	var cancelled bool
	err := a.app.Pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+activePortableAudit+`
		entity = 'portable_import_stage' AND entity_id = $1
		AND field = 'state' AND new_value = 'cancelled')`, job).Scan(&cancelled)
	return cancelled, err
}

// installScope is the destination installation and the opaque job. The
// association service addresses the staged archive by that installation.
func (a *portableReviewAdmin) installScope(job string) (portableimport.Scope, bool) {
	repo := a.repo()
	if repo == nil || !validReviewJob(job) {
		return portableimport.Scope{}, false
	}
	install := repo.InstallationID()
	if !portableimport.ValidInstallationID(install) {
		return portableimport.Scope{}, false
	}
	return portableimport.Scope{Owner: install, Job: job}, true
}

func (a *portableReviewAdmin) stagedActor(ctx context.Context, job string) (domain.ID, bool) {
	if a.app.portableAudit().ready() != nil {
		return "", false
	}
	if a.app.Pool != nil {
		var first, last string
		err := a.app.Pool.QueryRowContext(ctx, `SELECT COALESCE(MIN(actor_id), ''), COALESCE(MAX(actor_id), '')
			`+activePortableAudit+`entity = 'portable_import_stage' AND entity_id = $1
			AND field = 'state' AND new_value = 'staged'`, job).Scan(&first, &last)
		return domain.ID(first), err == nil && first != "" && first == last
	}
	rows, err := a.app.Audit.Rows(ctx, audit.RowQuery{
		Entity: "portable_import_stage", EntityID: domain.ID(job), Field: "state",
	})
	if err != nil {
		return "", false
	}
	var actor domain.ID
	found := false
	for _, row := range rows {
		if row.NewValue != "staged" {
			continue
		}
		if row.ActorID.IsZero() {
			return "", false
		}
		if !found {
			actor = row.ActorID
			found = true
			continue
		}
		if row.ActorID != actor {
			return "", false
		}
	}
	return actor, found
}

func reviewAdmin(p domain.Principal) error {
	if p.UserID.IsZero() {
		return domain.Unauthenticated("sign in is required")
	}
	if !p.HasRole(domain.RoleAdmin) {
		return domain.Forbidden("admin role is required")
	}
	return nil
}

func validReviewJob(id string) bool {
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != sha256.Size {
		return false
	}
	return hex.EncodeToString(raw) == id
}

func newOpaqueJob() (string, error) {
	raw := make([]byte, sha256.Size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func closedReview() dashboard.PortableReviewPage {
	return dashboard.PortableReviewPage{}
}

func reviewStillClosed(preview portableimport.Preview) bool {
	return !preview.CommitAllowed && noDomainWrites(preview.DomainWrites)
}

func noDomainWrites(n int) bool {
	return n&^n == n
}

func publicReview(job string, preview portableimport.Preview) dashboard.PortableReviewPage {
	page := dashboard.PortableReviewPage{
		Job: job, Staged: true, ProtectedWithheld: true,
		SourceBinding:    allow(preview.SourceBinding, "unverified"),
		Completeness:     allow(preview.Completeness, "complete", "partial"),
		DeclarationCheck: allow(preview.DeclarationCheck, "passed"),
		SchemaKeywords:   allow(preview.SchemaKeywords, "not_applied"),
		Authorization:    allow(preview.Authorization, "not_evaluated"),
	}
	// Only show exceptions derived from archive members or the manifest.
	// Even the presence of a record-derived finding is protected.
	for _, finding := range preview.Findings {
		switch finding.Code {
		case "module_data_excluded":
			page.ModuleDataExcluded = true
		case "unsupported_entity":
			page.UnsupportedTypes = true
		}
	}
	if page.Authorization == "" {
		page.Authorization = "not_evaluated"
	}
	return page
}

func paginatePortableAnomalies(page *dashboard.PortableReviewPage, requested string, groups ...[]portableimport.Finding) {
	const pageSize = 1 << 7
	const firstPage = 1 << 0
	var total, none int
	for _, group := range groups {
		for _, finding := range group {
			if displayablePortableFinding(finding) {
				total++
			}
		}
	}
	if total == none {
		return
	}
	number, _ := strconv.Atoi(requested)
	last := (total-1)/pageSize + 1
	number = min(max(number, firstPage), last)
	offset := (number - 1) * pageSize
	window := make([]portableimport.Finding, 0, pageSize)
groupsLoop:
	for _, group := range groups {
		for _, finding := range group {
			if !displayablePortableFinding(finding) {
				continue
			}
			if offset > none {
				offset--
				continue
			}
			window = append(window, finding)
			if len(window) == pageSize {
				break groupsLoop
			}
		}
	}
	page.Anomalies = portableAnomalies(window)
	if number != firstPage {
		page.AnomalyPrevious = number - 1
	}
	if number < last {
		page.AnomalyNext = number + 1
	}
}

func displayablePortableFinding(finding portableimport.Finding) bool {
	// Converted cases deliberately omit a title and have specific mapping findings.
	return finding.Code != "malformed_record" || finding.Entity != "matters" || finding.SourceArea != "matters"
}

// portableAnomalies uses fixed descriptions. Archive-provided IDs, messages
// and any unrecognized stream names stay in the encrypted staging record.
func portableAnomalies(findings []portableimport.Finding) []dashboard.PortableAnomaly {
	var anomalies []dashboard.PortableAnomaly
	for _, finding := range findings {
		if !displayablePortableFinding(finding) {
			continue
		}
		item := dashboard.PortableAnomaly{Row: finding.SourceRow}
		if portableimport.KnownSourceStream(finding.Entity) {
			item.Stream = finding.Entity
		}
		if portablemycase.KnownArea(finding.SourceArea) {
			item.Stream = "MyCase " + finding.SourceArea + " CSV"
			item.Native = true
		}
		code := finding.Code
		if finding.MissingDocumentBytes {
			code = "missing_document_bytes"
		}
		switch code {
		case "missing_dependency":
			item.Problem = "A related record is missing from the archive."
			item.FollowUp = "Find the related record in the source and add the link manually if it is needed."
		case "invalid_dependency":
			item.Problem = "A related record conflicts with this record."
			item.FollowUp = "Check which relationship is correct before adding or changing a link."
		case "dependency_held":
			item.Problem = "A related record could not be staged for import."
			item.FollowUp = "Review the related record before linking it."
		case "missing_document_bytes":
			item.Problem = "A document record is present, but its file is missing from the archive."
			item.FollowUp = "Find the file in the source and upload it manually if it is needed."
		case "unexpected_document_bytes":
			item.Problem = "The archive includes document bytes marked for exclusion or quarantine."
			item.FollowUp = "Check the source quarantine or exclusion before filing this copy."
		case "unsupported_category":
			switch finding.Entity {
			case "documents", "modules", "other":
				item.Stream = finding.Entity
			}
			item.Problem = "The source exporter omitted this requested category."
			item.FollowUp = "Export it separately or add the missing records manually if needed."
		case "basic_contacts_only":
			item.Problem = "This contacts download includes basic contact details. Related records and document files were omitted."
			item.FollowUp = "Export or add any related records and documents you need separately."
		case "omitted_dependency":
			item.Problem = "This export omits the links between matters and their parties."
			item.FollowUp = "Check the source matters and add any party links you need."
		case "unreconciled_source":
			if finding.Entity == "practice_records" {
				item.Stream = "Practice records"
			}
			item.Problem = "The exporter did not reconcile these practice records against the source."
			item.FollowUp = "Compare the imported records with the source before relying on their completeness."
		case "stale_current_version":
			item.Problem = "The file points to an older version even though the archive contains a newer one."
			item.FollowUp = "Compare the versions with the source and confirm which one should be current."
		case "source_offline":
			item.Problem = "A requested contact source was unavailable when the archive was exported."
			item.FollowUp = "Check that the source is available and export it again if those contacts are needed."
		case "unavailable_identifier":
			item.Problem = "The archive omits a contact identifier that could not be exported."
			item.FollowUp = "Check the identifier in the source system if it is needed."
		case "unavailable_contact_history":
			item.Problem = "Some contact history could not be read when the archive was exported."
			item.FollowUp = "Check the source contact history for details that need to be entered manually."
		case "invalid_refund_amount":
			item.Problem = "A completed refund lacks a valid amount."
			item.FollowUp = "Check the refund amount in the source ledger before posting it."
		case "refund_with_full_reversal":
			item.Problem = "The source records both a refund and a full reversal for one trust deposit."
			item.FollowUp = "Compare both transactions with the source ledger before posting either one."
		case "checksum_mismatch", "size_mismatch", "unreferenced_document":
			item.Problem = "The document could not be matched to a verified original."
			item.FollowUp = "Check the source file. Upload a verified copy manually if the document is needed."
		case "reconciliation_mismatch", "unsupported_posting", "partial_payment_discloses_total":
			item.Problem = "A financial record could not be verified for posting."
			item.FollowUp = "Compare the record with the source ledger before posting it."
		case "malformed_record":
			item.Problem = "A record has invalid or inconsistent source data."
			item.FollowUp = "Check the source row and correct it if the record is needed."
		case "withheld_required_reference":
			item.Problem = "The archive marks a related record as withheld."
			item.FollowUp = "Skip this if the omission was intentional, or export the related record if it is needed."
		case "invalid_statement_date":
			item.Problem = "A trust reconciliation statement date is invalid."
			item.FollowUp = "Check the statement date against the source ledger."
		case "diagnostic_rendition_exclusion":
			item.Problem = "This older upload contains invalid or repeated document rendition exclusions."
			item.FollowUp = "Check the document exclusions in the source export."
		case "diagnostic_refresh_limit":
			item.Problem = "This older upload is too large to check again for additional anomalies."
			item.FollowUp = "Use the original export to review any rows that are missing from this list."
		case "native_formula_prefix":
			item.Problem = "A source cell begins with a character that spreadsheet programs can interpret as a formula."
			item.FollowUp = "Check the original cell and confirm the value is intended."
		case "native_area_absent":
			item.Problem = "The MyCase backup did not include this data area."
			item.FollowUp = "Check the source export and import the missing data separately if it is needed."
		case "native_identity_column_missing":
			item.Problem = "The MyCase CSV has no source ID column. Its records could not be staged."
			item.FollowUp = "Export the affected records with their MyCase IDs."
		case "native_identity_missing":
			item.Problem = "This MyCase record was omitted because its source ID is missing."
			item.FollowUp = "Find the record in MyCase and export it with its ID or enter it manually."
		case "native_identity_duplicate":
			item.Problem = "This MyCase record was omitted because its source ID appears more than once."
			item.FollowUp = "Check the rows with the repeated ID and export the correct record."
		case "native_identity_invalid":
			item.Problem = "This MyCase record was omitted because its source ID is invalid."
			item.FollowUp = "Check the ID in MyCase and export the record again or enter it manually."
		case "matter_title_unavailable":
			item.Problem = "The MyCase case title was not mapped."
			item.FollowUp = "Use the original case to enter the matter title."
		case "matter_client_unavailable":
			item.Problem = "The MyCase case could not be linked to a client."
			item.FollowUp = "Find the client in the original case and link the contact manually."
		case "party_link_unestablished":
			item.Problem = "The MyCase case party relationships were not mapped."
			item.FollowUp = "Check the original case and add any needed parties to the matter."
		case "native_conversion_gap":
			item.Problem = "Some data from this MyCase row could not be mapped."
			item.FollowUp = "Check the original row and enter any needed details manually."
		case "unreadable_csv":
			item.Problem = "Part of this MyCase CSV could not be read."
			item.FollowUp = "Check the source CSV and enter any missing details manually."
		case "bytes_absent":
			item.Problem = "The MyCase backup has document records without the original files."
			item.FollowUp = "Upload the original files manually if they are needed."
		case "ledger_not_posted":
			item.Problem = "This importer did not post the MyCase financial activity."
			item.FollowUp = "Compare the records with the source ledger before posting them."
		case "member_unrecognized":
			item.Problem = "The MyCase backup includes a member this importer does not recognize."
			item.FollowUp = "Review the backup for data that needs to be imported separately."
		case "findings_truncated":
			item.Problem = "More anomalies were found than this review can show."
			item.FollowUp = "Check the source export for other rows that may need follow-up."
		case "unsupported_field", "unsupported_entity", "module_data_excluded":
			item.Problem = "This importer does not map some source data."
			item.FollowUp = "Decide whether to enter the data manually, import it through its module, or leave it out."
		default:
			item.Problem = "A record needs review."
			item.FollowUp = "Check the original export for the affected record."
		}
		anomalies = append(anomalies, item)
	}
	return anomalies
}

func allow(value string, ok ...string) string {
	for _, candidate := range ok {
		if value == candidate {
			return value
		}
	}
	return ""
}

type portableUpload struct {
	body      []byte
	format    string
	datasetID string
}

func readPortableUpload(r *http.Request, max int64) (portableUpload, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" || r.Body == nil {
		return portableUpload{}, reviewRejected()
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	var archive []byte
	fields := make(map[string]string)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return portableUpload{}, archiveReadError(err)
		}
		name := part.FormName()
		switch name {
		case "archive":
			if archive != nil {
				return portableUpload{}, reviewRejected()
			}
			archive, err = io.ReadAll(io.LimitReader(part, max+1))
			if err != nil {
				return portableUpload{}, archiveReadError(err)
			}
			if int64(len(archive)) > max {
				return portableUpload{}, reviewTooLarge()
			}
		case "source_format", "source_dataset_id":
			if _, exists := fields[name]; exists || part.FileName() != "" {
				return portableUpload{}, reviewRejected()
			}
			value, err := io.ReadAll(io.LimitReader(part, sourceLabelMax+1))
			if err != nil {
				return portableUpload{}, archiveReadError(err)
			}
			if len(value) > sourceLabelMax {
				return portableUpload{}, reviewRejected()
			}
			fields[name] = string(value)
		default:
			if err := discardPart(part); err != nil {
				return portableUpload{}, err
			}
		}
	}
	if len(archive) == 0 {
		return portableUpload{}, reviewRejected()
	}
	return portableUpload{body: archive, format: fields["source_format"], datasetID: fields["source_dataset_id"]}, nil
}

func (u portableUpload) canonicalArchive(ctx context.Context, job string) ([]byte, portableimport.SourceReview, error) {
	if u.format == "" || u.format == "portable_zip" {
		return u.body, portableimport.SourceReview{}, nil
	}
	if !sourceLabel(u.datasetID) || !utf8.ValidString(u.datasetID) || strings.ContainsFunc(u.datasetID, unicode.IsControl) {
		return nil, portableimport.SourceReview{}, domain.Invalid("source_dataset_id", "Enter a valid source dataset ID for this MyCase upload.")
	}
	// These source claims do not establish provenance. Evidence review and
	// confirmation are still required after the converted archive is staged.
	sum := sha256.Sum256(u.body)
	meta := portablemycase.PreviewMeta{
		System: "mycase", DatasetID: u.datasetID, ExportID: job,
		ApplicationVersion: Version, CreatedAt: time.Now(), SourceUploadSHA256: hex.EncodeToString(sum[:]),
	}
	input := bytes.NewReader(u.body)
	var archive []byte
	var report portablemycase.Report
	var err error
	switch u.format {
	case "mycase_contacts":
		archive, report, err = portablemycase.PreviewContactsExport(ctx, input, meta)
	case "mycase_cases":
		archive, report, err = portablemycase.PreviewCasesExport(ctx, input, meta)
	case "mycase_backup":
		archive, report, err = portablemycase.PreviewBackup(ctx, input, input.Size(), meta)
	default:
		return nil, portableimport.SourceReview{}, reviewRejected()
	}
	if err != nil {
		return nil, portableimport.SourceReview{}, reviewRejected()
	}
	problem := report.UploadProblem()
	if u.format == "mycase_backup" {
		problem = report.BackupUploadProblem()
	}
	if problem != "" {
		return nil, portableimport.SourceReview{}, domain.Invalid("archive", problem+" Correct the export and try again.")
	}
	if len(archive) > portableArchiveMax {
		return nil, portableimport.SourceReview{}, reviewTooLarge()
	}
	return archive, myCaseSourceReview(report), nil
}

func myCaseSourceReview(report portablemycase.Report) portableimport.SourceReview {
	source := portableimport.SourceReview{Rows: make(map[string]portableimport.SourceLocation, len(report.Records))}
	for _, record := range report.Records {
		source.Rows[record.CanonicalID] = portableimport.SourceLocation{Area: record.Area, Row: uint64(record.Row)}
	}
	seen := make(map[portableimport.Finding]bool)
	var noRow int
	recordGap := func(area string, row int, code string) {
		if row > noRow && code == "" {
			code = "native_conversion_gap"
		}
		if code == "" {
			return
		}
		finding := portableimport.Finding{Code: code, SourceArea: area, SourceRow: uint64(max(row, noRow))}
		if !seen[finding] {
			seen[finding] = true
			source.Findings = append(source.Findings, finding)
		}
	}
	for _, gap := range report.Gaps {
		recordGap(gap.Area, gap.Row, portablemycase.ReviewDiagnostic(gap.Code, gap.Field))
	}
	for _, finding := range report.Findings {
		recordGap(finding.Area, finding.Row, portablemycase.ReviewDiagnostic(finding.Kind, finding.Field))
	}
	for _, unresolved := range report.Unresolved {
		recordGap(unresolved.Area, unresolved.Row, "")
	}
	return source
}

func discardPart(part *multipart.Part) error {
	_, err := io.Copy(io.Discard, io.LimitReader(part, 1<<16))
	if err != nil {
		return archiveReadError(err)
	}
	return nil
}

func archiveReadError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return reviewTooLarge()
	}
	return reviewRejected()
}

func stageFailure(err error) error {
	switch err.Error() {
	case "portable import archive limit exceeded",
		"portable import decoded archive limit exceeded",
		"portable import record limit exceeded",
		"portable import finding limit exceeded",
		"portable import projection limit exceeded",
		"portable import member limit exceeded":
		return reviewTooLarge()
	default:
		return reviewRejected()
	}
}

func reviewFailure(err error) error {
	if errors.Is(err, portableimport.ErrCancelled) {
		return &domain.APIError{Code: domain.CodeNotFound, Message: dashboard.PortableReviewCancelled}
	}
	return reviewUnavailable()
}

func reviewUnavailable() error {
	return &domain.APIError{Code: domain.CodeNotFound, Message: dashboard.PortableReviewUnavailable}
}

func reviewRejected() error {
	return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableReviewRejected}
}

func reviewTooLarge() error {
	return &domain.APIError{Code: "payload_too_large", Message: dashboard.PortableReviewTooLarge}
}
