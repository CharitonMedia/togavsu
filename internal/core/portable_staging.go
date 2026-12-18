package core

import (
	"crypto/sha256"
	"path/filepath"

	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// portableImportDir is the encrypted preview folder on the core data volume,
// beside upload staging. internal/db MigrationRanges has no portable-import
// block (the last allocated block is court-calendaring). This slice does not
// take a schema number; the integration lead owns any future one.
const portableImportDir = "portable-import"

func openPortableStaging(dataDir string, key []byte) (*portableimport.Repository, error) {
	if len(key) != sha256.Size {
		return nil, portableimport.ErrKeyUnavailable
	}
	if dataDir == "" || filepath.Clean(dataDir) == DataDir {
		// The standard data volume is provisioned by the installation.
		return portableimport.OpenRepository(filepath.Join(DataDir, portableImportDir), key)
	}
	// Record the existing parent, then create and sync only the directories
	// below it. A retry uses that record when the children are already visible.
	if err := portableimport.ProvisionDirectory(dataDir); err != nil {
		return nil, err
	}
	return portableimport.OpenRepository(filepath.Join(dataDir, portableImportDir), key)
}

// PortableStaging returns the encrypted preview repository opened with the
// field key. It has no HTTP route.
func (a *App) PortableStaging() *portableimport.Repository {
	if a == nil {
		return nil
	}
	return a.portableStaging
}
