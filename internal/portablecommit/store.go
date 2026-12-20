package portablecommit

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
)

const entityContacts = "contacts"

type reservation struct {
	ContactID        string
	ProjectionSHA256 string
	CreatedBy        string
	JobID            string
	CreatedAt        int64
}

func (s *Service) reserve(ctx context.Context, principal domain.Principal, grant portableapproval.Grant, binding string, item decoded) (reservation, bool, error) {
	if err := roleNone(ctx, s.durable.Pool()); err != nil {
		return reservation{}, false, ErrUnavailable
	}
	conn := audit.Conn(ctx, s.durable.Pool())
	var marker int
	// The firm database owns replay identity. Keep the installation ID on each
	// row for provenance, including rows brought back from a previous installation.
	err := conn.QueryRowContext(ctx, `INSERT INTO portable_contact_provenance (
		installation_id, source_system, dataset_id, entity, source_id, contact_id, projection_sha256, revision,
		job_id, profile_id, namespace, evidence_reference, evidence_revision, archive_digest, binding_audit_id,
		format_version, schema_sha256, table_version, source_created_at, source_updated_at, created_at, created_by
	) VALUES ($1,$2,$3,$4,$5,'',$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)
	ON CONFLICT (source_system, dataset_id, entity, source_id) DO NOTHING
	RETURNING 1`,
		grant.FirmID, grant.SourceSystem, grant.DatasetID, entityContacts, item.sourceID, item.hash, grant.Revision,
		grant.JobID, grant.ProfileID, grant.Namespace, grant.EvidenceReference, grant.EvidenceRevision, grant.ArchiveDigest, binding,
		grant.FormatVersion, grant.SchemaSHA256, grant.TableVersion, item.body.CreatedAt, item.body.UpdatedAt,
		domain.UnixMicroUTC(s.now()), string(principal.UserID),
	).Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		row, err := s.loadReservation(ctx, grant, item.sourceID)
		return row, false, err
	}
	if err != nil {
		return reservation{}, false, ErrUnavailable
	}
	return reservation{ProjectionSHA256: item.hash, CreatedBy: string(principal.UserID)}, true, nil
}

func (s *Service) loadReservation(ctx context.Context, grant portableapproval.Grant, sourceID string) (reservation, error) {
	if err := roleNone(ctx, s.durable.Pool()); err != nil {
		return reservation{}, ErrUnavailable
	}
	var row reservation
	err := audit.Conn(ctx, s.durable.Pool()).QueryRowContext(ctx, `SELECT contact_id, projection_sha256, created_by, job_id, created_at
		FROM portable_contact_provenance
		WHERE source_system = $1 AND dataset_id = $2 AND entity = $3 AND source_id = $4`,
		grant.SourceSystem, grant.DatasetID, entityContacts, sourceID,
	).Scan(&row.ContactID, &row.ProjectionSHA256, &row.CreatedBy, &row.JobID, &row.CreatedAt)
	if err != nil {
		return reservation{}, ErrUnavailable
	}
	if row.ContactID == "" || row.ProjectionSHA256 == "" || row.CreatedBy == "" {
		return reservation{}, ErrConflict
	}
	return row, nil
}

func (s *Service) assignContact(ctx context.Context, grant portableapproval.Grant, sourceID, hash string, contact domain.ID) error {
	if err := roleNone(ctx, s.durable.Pool()); err != nil {
		return ErrUnavailable
	}
	result, err := audit.Conn(ctx, s.durable.Pool()).ExecContext(ctx, `UPDATE portable_contact_provenance
		SET contact_id = $1
		WHERE installation_id = $2 AND source_system = $3 AND dataset_id = $4 AND entity = $5 AND source_id = $6
		  AND contact_id = '' AND projection_sha256 = $7`,
		string(contact), grant.FirmID, grant.SourceSystem, grant.DatasetID, entityContacts, sourceID, hash)
	if err != nil {
		return ErrConflict
	}
	n, err := result.RowsAffected()
	if err != nil || n != int64(one) {
		return ErrConflict
	}
	return nil
}

type ImportStatus struct {
	HasNew     bool
	Duplicates int
	LastImport time.Time
	Snapshot   string
}

// PriorImports distinguishes contacts with no reservation from copies that
// this upload still needs to write, and binds confirmation to those copies.
func (s *Service) PriorImports(ctx context.Context, principal domain.Principal, selection portableapproval.Selection) (ImportStatus, error) {
	if s.evidence == nil || !s.evidence.OwnsJob(ctx, principal, selection) {
		return ImportStatus{}, ErrUnavailable
	}
	approval, err := s.approval.Revalidate(ctx, principal, selection)
	if err != nil {
		return ImportStatus{}, err
	}
	ids := make([]string, 0, len(approval.Contacts))
	for _, contact := range approval.Contacts {
		ids = append(ids, contact.SourceID)
	}
	args := []any{approval.JobID, approval.JobID, approval.SourceSystem, approval.DatasetID, entityContacts}
	// Keep each statement within SQLite's legacy 999-parameter limit after
	// the fixed arguments for the job and dataset.
	lookupBatchSize := 999 - len(args)
	var status ImportStatus
	var originals []string
	for batch := range slices.Chunk(ids, lookupBatchSize) {
		imports, err := s.lookupPriorImports(ctx, args, batch)
		if err != nil {
			return ImportStatus{}, err
		}
		status.HasNew = status.HasNew || len(imports) < len(batch)
		for _, entry := range imports {
			if !entry.outstanding {
				continue
			}
			originals = append(originals, duplicateIdentity(entry.sourceID, entry.reservation))
			status.Duplicates++
			if imported := domain.FromUnixMicro(entry.CreatedAt); imported.After(status.LastImport) {
				status.LastImport = imported
			}
		}
	}
	status.Snapshot = duplicateFingerprint(originals)
	return status, nil
}

type priorImport struct {
	reservation
	sourceID    string
	outstanding bool
}

func (s *Service) lookupPriorImports(ctx context.Context, args []any, ids []string) ([]priorImport, error) {
	for _, id := range ids {
		args = append(args, id)
	}
	query := `SELECT p.source_id, p.contact_id, p.created_at,
		p.job_id <> ? AND p.contact_id <> '' AND d.contact_id IS NULL
		FROM portable_contact_provenance p
		LEFT JOIN portable_contact_duplicate d ON d.job_id = ? AND d.source_system = p.source_system
		  AND d.dataset_id = p.dataset_id AND d.source_id = p.source_id
		WHERE p.source_system = ? AND p.dataset_id = ? AND p.entity = ?
		  AND p.source_id IN (?` + strings.Repeat(", ?", len(ids)-1) + `)`
	rows, err := s.durable.Pool().QueryContext(ctx, db.Rebind(query, "postgres"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var imports []priorImport
	for rows.Next() {
		var entry priorImport
		if err := rows.Scan(&entry.sourceID, &entry.ContactID, &entry.CreatedAt, &entry.outstanding); err != nil {
			return nil, err
		}
		imports = append(imports, entry)
	}
	return imports, rows.Err()
}

func (s *Service) loadDuplicate(ctx context.Context, grant portableapproval.Grant, sourceID string) (reservation, bool, error) {
	var row reservation
	err := audit.Conn(ctx, s.durable.Pool()).QueryRowContext(ctx, `SELECT contact_id, projection_sha256, created_by
		FROM portable_contact_duplicate WHERE job_id = $1 AND source_system = $2 AND dataset_id = $3 AND source_id = $4`,
		grant.JobID, grant.SourceSystem, grant.DatasetID, sourceID).Scan(&row.ContactID, &row.ProjectionSHA256, &row.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	return row, err == nil, err
}

func (s *Service) recordDuplicate(ctx context.Context, principal domain.Principal, grant portableapproval.Grant, item decoded, original string, contact domain.ID) error {
	_, err := audit.Conn(ctx, s.durable.Pool()).ExecContext(ctx, `INSERT INTO portable_contact_duplicate
		(job_id, source_system, dataset_id, source_id, contact_id, original_contact_id, projection_sha256, created_at, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, grant.JobID, grant.SourceSystem, grant.DatasetID, item.sourceID,
		contact, original, item.hash, domain.UnixMicroUTC(s.now()), principal.UserID)
	return err
}

func roleNone(ctx context.Context, pool *sql.DB) error {
	if audit.Tx(ctx, pool) == nil {
		return ErrUnavailable
	}
	_, err := audit.Conn(ctx, pool).ExecContext(ctx, "SET LOCAL ROLE NONE")
	return err
}
