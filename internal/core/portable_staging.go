package core

import (
	"crypto/sha256"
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
	if len(key) != sha256.Size {
		return nil, portableimport.ErrKeyUnavailable
	}
	if dataDir == "" || filepath.Clean(dataDir) == DataDir {
		// The standard data volume is provisioned by the installation.
		return portableimport.OpenRepository(filepath.Join(DataDir, portableImportDir), key)
	}
	if err := provisionPortableDataPath(dataDir, syncPortableDirectory); err != nil {
		return nil, err
	}
	return portableimport.OpenRepository(filepath.Join(dataDir, portableImportDir), key)
}

func provisionPortableDataPath(dataDir string, syncDirectory func(string) error) error {
	if err := os.MkdirAll(dataDir, os.ModePerm&0o700); err != nil {
		return err
	}
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	// A prior attempt may have created an ancestor and failed to sync its
	// parent. Sync existing entries on retries as well as on the first open.
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		if err := syncDirectory(parent); err != nil {
			return err
		}
		dir = parent
	}
}

func syncPortableDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// PortableStaging returns the encrypted preview repository opened with the
// field key. It has no HTTP route.
func (a *App) PortableStaging() *portableimport.Repository {
	if a == nil {
		return nil
	}
	return a.portableStaging
}
