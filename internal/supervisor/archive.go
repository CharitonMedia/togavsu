package supervisor

import (
	"archive/tar"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const manifestFormat = "togavsu-backup-v1"

// ManifestFile is one logical file stored by content hash.
type ManifestFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// Manifest is the plaintext index inside an encrypted backup.
type Manifest struct {
	Format       string           `json:"format"`
	ID           string           `json:"id"`
	CreatedAt    time.Time        `json:"created_at"`
	Reason       string           `json:"reason"`
	RecordCounts map[string]int64 `json:"record_counts"`
	DumpSHA256   string           `json:"dump_sha256,omitempty"`
	Files        []ManifestFile   `json:"files"`
	// FileBytes is the core's export of every file version and rendition
	// (Markdown copies included) from every backed-up storage backend, stored
	// once as files/bytes.tar. Nil for an archive taken while the core was
	// stopped (the safety backup a restore takes) or by an older supervisor.
	FileBytes *ManifestFileBytes `json:"file_bytes,omitempty"`
	// FieldKey is the firm's field key (internal/fieldkey), sealed with a key
	// stretched from the backup passphrase, so a restore on another computer can
	// still open the secrets and fields sealed with it. Nil for an archive from an
	// older supervisor or one that had no installation key.
	FieldKey *ManifestFieldKey `json:"field_key,omitempty"`
	// ModuleData is one entry per module data volume, each stored as
	// modules/{module}/data.tar. Empty for an archive from an installation whose
	// modules keep no files of their own, or from an older supervisor.
	ModuleData []ManifestModuleData `json:"module_data,omitempty"`
	// ModuleVersions is the installed version of each module with a data volume,
	// and of each running module without one, when the backup was taken. ModulesListed says the supervisor that took the
	// backup recorded them, so a module missing from the list was not installed;
	// an archive from an older supervisor has neither.
	ModuleVersions map[string]string `json:"module_versions,omitempty"`
	ModulesListed  bool              `json:"modules_listed,omitempty"`
	// ModuleDeployments is the fingerprint of the logins each listed module ran with
	// when the backup was taken (DeployModule's togavsu.module.deployment label), so
	// a restore can tell when the module running now has other logins than the
	// restored records name. Missing for a module deployed before the label existed
	// and in an archive from an older supervisor.
	ModuleDeployments map[string]string `json:"module_deployments,omitempty"`
	// ModulesHeld names the modules a restore had left stopped, with files and rows
	// that didn't match, when the backup was taken.
	ModulesHeld []string `json:"modules_held,omitempty"`
}

// ManifestFieldKey is the field key sealed for the archive: AES-256-GCM under
// PBKDF2-HMAC-SHA256(passphrase, Salt, Iterations), additional data
// "togavsu-backup/field-key/v1:" plus the backup id. Sealed is base64 of the
// 12-byte nonce followed by the ciphertext and tag. The plain key is never written.
type ManifestFieldKey struct {
	KDF        string `json:"kdf"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Sealed     string `json:"sealed"`
}

// fileBytesName is the archive entry that holds the core's file export.
const fileBytesName = "files/bytes.tar"

// ManifestFileBytes describes the core's file export inside an archive.
type ManifestFileBytes struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

func writeTar(dst io.Writer, root string) error {
	tw := tar.NewWriter(dst)
	err := filepath.Walk(root, func(name string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: %w", rel, ErrUnsafePath)
		}
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

func untar(dst string, r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(hdr.Name)
		if name == "." || name == "" {
			continue
		}
		if strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") {
			return ErrUnsafePath
		}
		target := filepath.Join(dst, filepath.FromSlash(name))
		rel, err := filepath.Rel(dst, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return ErrUnsafePath
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		default:
			return ErrUnsafePath
		}
	}
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return sha256Hex(f)
}

// writeFileAtomic replaces path with a complete file. Each caller gets its own
// temporary name so concurrent writers cannot truncate one shared partial file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".partial-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	done := false
	defer func() {
		if !done {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	done = true
	if err := syncDir(dir); err != nil {
		return err
	}
	return nil
}

func newBackupID(now time.Time) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:]), nil
}

func newRestoreOpID(now time.Time) (string, error) {
	id, err := newBackupID(now)
	if err != nil {
		return "", err
	}
	return "restore-" + id, nil
}
