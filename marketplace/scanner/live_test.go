//go:build scanner_live

package scanner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestLiveEICAR uses an archive and the real tools without a registry or download.
// The local EICAR-only database keeps this test independent of network access.
func TestLiveEICAR(t *testing.T) {
	for _, tool := range []string{"clamscan", "freshclam", "trivy", "crane"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("scanner_live requires real %s on PATH", tool)
		}
	}
	root := t.TempDir()
	settings := DefaultSettings()
	settings.ClamDBDir = filepath.Join(root, "db")
	if err := os.Mkdir(settings.ClamDBDir, 0700); err != nil {
		t.Fatal(err)
	}
	eicar := []byte(`X5O!P%@AP[4\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*`)
	signature := "Eicar-Test-Signature:0:*:" + hex.EncodeToString(eicar) + "\n"
	if err := os.WriteFile(filepath.Join(settings.ClamDBDir, "eicar.ndb"), []byte(signature), 0600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	if err := tw.WriteHeader(&tar.Header{Name: "eicar.txt", Mode: 0600, Size: int64(len(eicar))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(eicar); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "package.tar")
	if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	s := &Service{settings: settings, runner: ExecRunner{}}
	found, err := s.clamscan(context.Background(), path, root, "package")
	if err != nil || len(found) == 0 || found[0].Where != "package" {
		t.Fatalf("EICAR: %+v %v", found, err)
	}
	for _, tool := range []string{"trivy", "crane"} {
		if _, err := s.run(context.Background(), tool, "version"); err != nil {
			t.Fatal(err)
		}
	}
}
