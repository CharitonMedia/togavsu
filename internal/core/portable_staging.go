package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// portableImportDir is the encrypted preview folder on the core data volume.
const portableImportDir = "portable-import"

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
	const readIdentity = `SELECT installation_id FROM core.portable_installation_identity WHERE singleton`
	var id string
	err = pool.QueryRowContext(ctx, readIdentity).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	previousID := id
	// Restored provenance and writes made by the prior core after a failed
	// cutover take precedence over an empty namespace assigned at startup.
	var first, last sql.NullString
	if err := pool.QueryRowContext(ctx, `SELECT MIN(first_id), MAX(last_id) FROM (
		SELECT MIN(installation_id) AS first_id, MAX(installation_id) AS last_id FROM core.portable_contact_provenance
		UNION ALL
		SELECT MIN(installation_id), MAX(installation_id) FROM core.portable_document_provenance
	) AS provenance`).Scan(&first, &last); err != nil {
		return nil, err
	}
	if first != last {
		return nil, errors.New("portable import provenance has multiple legacy installation identities")
	}
	if first.Valid {
		id = first.String
	} else {
		id, err = legacyPortableStagingID(ctx, pool, root, key, id)
		if err != nil {
			return nil, err
		}
		if id == "" {
			id, err = portableimport.NewInstallationID()
			if err != nil {
				return nil, err
			}
		}
	}
	if !portableimport.ValidInstallationID(id) {
		return nil, errors.New("portable import legacy installation identity is invalid")
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO core.portable_installation_identity AS stored (installation_id) VALUES ($1)
		ON CONFLICT (singleton) DO UPDATE SET installation_id = EXCLUDED.installation_id
		WHERE stored.installation_id <> EXCLUDED.installation_id AND ($2 OR stored.installation_id = $3)`, id, first.Valid, previousID); err != nil {
		return nil, err
	}
	if err := pool.QueryRowContext(ctx, readIdentity).Scan(&id); err != nil {
		return nil, err
	}
	return portableimport.OpenRepositoryWithInstallationID(root, key, id)
}

func legacyPortableStagingID(ctx context.Context, pool *sql.DB, root string, key []byte, currentID string) (string, error) {
	// A staged preview proves ownership while live. Its audited intake and
	// retained upload lock prove it after the preview and marker expire.
	rows, err := pool.QueryContext(ctx, `SELECT entity_id, SUM(CASE WHEN field = 'source_intake' AND new_value = 'recorded' THEN 1 ELSE 0 END) > 0
		FROM core.audit_log WHERE entity = 'portable_import_stage'
		GROUP BY entity_id HAVING SUM(CASE WHEN field = 'state' AND new_value = 'staged' THEN 1 ELSE 0 END) > 0`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return currentID, rows.Err()
	}
	repo, err := portableimport.OpenLegacyRepository(root, key)
	if errors.Is(err, os.ErrNotExist) {
		return currentID, nil
	}
	if err != nil {
		return "", err
	}
	if repo.InstallationID() == currentID {
		return currentID, nil
	}
	var current *portableimport.Repository
	if currentID != "" {
		current, err = portableimport.OpenRepositoryWithInstallationID(root, key, currentID)
		if err != nil {
			return "", err
		}
	}
	var legacyFound bool
	for {
		var job string
		var hasIntake bool
		if err := rows.Scan(&job, &hasIntake); err != nil {
			return "", err
		}
		if validReviewJob(job) {
			if current != nil {
				found, err := hasAuditedStaging(ctx, current, job, hasIntake)
				if err != nil {
					return "", err
				}
				if found {
					return currentID, nil
				}
			}
			if !legacyFound {
				legacyFound, err = hasAuditedStaging(ctx, repo, job, hasIntake)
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

func hasAuditedStaging(ctx context.Context, repo *portableimport.Repository, job string, hasIntake bool) (bool, error) {
	scope := portableimport.Scope{Owner: repo.InstallationID(), Job: job}
	if hasIntake {
		if found, err := repo.HasIntakeHistory(scope); found || err != nil {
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

// PortableStaging returns the encrypted preview repository opened with the
// field key. It has no HTTP route.
func (a *App) PortableStaging() *portableimport.Repository {
	if a == nil {
		return nil
	}
	return a.portableStaging
}
