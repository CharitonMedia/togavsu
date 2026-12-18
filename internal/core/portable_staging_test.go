package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

func TestOpenPortableStagingRejectsUnavailableKey(t *testing.T) {
	dir := t.TempDir()
	_, err := openPortableStaging(dir, nil)
	if !errors.Is(err, portableimport.ErrKeyUnavailable) {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, portableImportDir)); !os.IsNotExist(statErr) {
		t.Fatal("staging directory created without a key")
	}
	missing := filepath.Join(t.TempDir(), "new-data")
	_, err = openPortableStaging(missing, []byte("short"))
	if !errors.Is(err, portableimport.ErrKeyUnavailable) {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(missing, portableImportDir)); !os.IsNotExist(statErr) {
		t.Fatal("staging directory created without a key")
	}
}

func TestOpenPortableStagingUsesTheDataVolume(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new-install", "data")
	key := bytes.Repeat([]byte{7}, 32)
	repo, err := openPortableStaging(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, portableImportDir)); err != nil {
		t.Fatal(err)
	}
	app := &App{portableStaging: repo}
	if app.PortableStaging() != repo || (*App)(nil).PortableStaging() != nil {
		t.Fatal("accessor did not return the repository opened for the core")
	}
}

func TestOpenPortableSourceRefusesMissingDependencies(t *testing.T) {
	_, err := openPortableSource(nil, nil, nil)
	if err == nil {
		t.Fatal("missing firm, audit, and staging dependencies were accepted")
	}
	if (*App)(nil).PortableSource() != nil {
		t.Fatal("nil app returned a source service")
	}
}
