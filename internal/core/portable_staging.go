package core

import (
	"path/filepath"

	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// portableImportDir is the encrypted preview folder on the core data volume,
// beside upload staging. internal/db MigrationRanges has no portable-import
// block (the last allocated block is court-calendaring). This slice does not
// take a schema number; the integration lead owns any future one.
const portableImportDir = "portable-import"

func openPortableStaging(dataDir string, key []byte) (*portableimport.Repository, error) {
	if dataDir == "" {
		dataDir = DataDir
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
