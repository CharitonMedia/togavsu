package core

import (
	"errors"
	"os"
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
	root := filepath.Join(dataDir, portableImportDir)
	repo, err := portableimport.OpenRepository(root, key)
	if !errors.Is(err, os.ErrNotExist) {
		return repo, err
	}
	if err := os.MkdirAll(dataDir, os.ModePerm&0o700); err != nil {
		return nil, err
	}
	return portableimport.OpenRepository(root, key)
}

// PortableStaging returns the encrypted preview repository opened with the
// field key. It has no HTTP route.
func (a *App) PortableStaging() *portableimport.Repository {
	if a == nil {
		return nil
	}
	return a.portableStaging
}
