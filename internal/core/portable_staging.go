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
	if err == nil {
		return portableimport.OpenRepositoryWithInstallationID(root, key, id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// An older backup may contain provenance but lack the staging volume.
	// Adopt its namespace before using a fresh repository identity.
	var first, last sql.NullString
	if err := pool.QueryRowContext(ctx, `SELECT MIN(installation_id), MAX(installation_id) FROM (
		SELECT installation_id FROM core.portable_contact_provenance
		UNION ALL
		SELECT installation_id FROM core.portable_document_provenance
	) AS provenance`).Scan(&first, &last); err != nil {
		return nil, err
	}
	if first != last {
		return nil, errors.New("portable import provenance has multiple legacy installation identities")
	}
	if first.Valid {
		id = first.String
	} else {
		id, err = legacyPortableStagingID(ctx, pool, root, key)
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
	if _, err := pool.ExecContext(ctx, `INSERT INTO core.portable_installation_identity (installation_id) VALUES ($1)
		ON CONFLICT (singleton) DO NOTHING`, id); err != nil {
		return nil, err
	}
	if err := pool.QueryRowContext(ctx, readIdentity).Scan(&id); err != nil {
		return nil, err
	}
	return portableimport.OpenRepositoryWithInstallationID(root, key, id)
}

func legacyPortableStagingID(ctx context.Context, pool *sql.DB, root string, key []byte) (string, error) {
	// A reused volume is not evidence of ownership. A published preview must
	// match an opaque job recorded as staged in this database.
	rows, err := pool.QueryContext(ctx, `SELECT DISTINCT entity_id FROM core.audit_log
		WHERE entity = 'portable_import_stage' AND field = 'state' AND new_value = 'staged'`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", rows.Err()
	}
	repo, err := portableimport.OpenLegacyRepository(root, key)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for {
		var job string
		if err := rows.Scan(&job); err != nil {
			return "", err
		}
		if validReviewJob(job) {
			_, err := repo.Resume(ctx, portableimport.Scope{Owner: repo.InstallationID(), Job: job})
			switch {
			case err == nil:
				return repo.InstallationID(), nil
			case errors.Is(err, portableimport.ErrNotPublished), errors.Is(err, portableimport.ErrCancelled):
			default:
				return "", err
			}
		}
		if !rows.Next() {
			return "", rows.Err()
		}
	}
}

// PortableStaging returns the encrypted preview repository opened with the
// field key. It has no HTTP route.
func (a *App) PortableStaging() *portableimport.Repository {
	if a == nil {
		return nil
	}
	return a.portableStaging
}
