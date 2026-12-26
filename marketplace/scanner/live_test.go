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
	"strings"
	"testing"
)

// TestLiveEICAR uses archives and the real tools without a registry or download.
// The local EICAR-only database keeps this test independent of network access.
// The EICAR antivirus test string is assembled here, so no file in the repository
// holds it. A clean package must pass and the package holding EICAR must be refused.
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
	eicar := []byte(`X5O!P%@AP[4\PZX54(P^)7CC)7}$` + "EICAR-STANDARD-ANTIVIRUS-TEST-FILE" + `!$H+H*`)
	signature := "Eicar-Test-Signature:0:*:" + hex.EncodeToString(eicar) + "\n"
	if err := os.WriteFile(filepath.Join(settings.ClamDBDir, "eicar.ndb"), []byte(signature), 0600); err != nil {
		t.Fatal(err)
	}
	pack := func(name string, content []byte) string {
		t.Helper()
		var archive bytes.Buffer
		tw := tar.NewWriter(&archive)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, name+".tar")
		if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	s := &Service{settings: settings, runner: ExecRunner{}}
	found, err := s.clamscan(context.Background(), pack("clean.txt", []byte("a clean module package\n")), root, "package")
	if err != nil || len(found) != 0 {
		t.Fatalf("clean package: %+v %v", found, err)
	}
	found, err = s.clamscan(context.Background(), pack("eicar.txt", eicar), root, "package")
	if err != nil || len(found) != 1 || found[0].Where != "package" || !strings.HasPrefix(found[0].Signature, "Eicar-Test-Signature") {
		t.Fatalf("EICAR: %+v %v", found, err)
	}
	for _, tool := range []string{"trivy", "crane"} {
		if _, err := s.run(context.Background(), tool, "version"); err != nil {
			t.Fatal(err)
		}
	}
}
