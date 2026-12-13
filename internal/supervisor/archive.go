package supervisor

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const manifestFormat = "togavsu-backup-v1"

// maxManifestBytes bounds an archive's manifest.json, which is read whole into
// memory. A manifest holds record counts, file checksums and a sealed key, far
// below this; a larger one is refused as a damaged archive, before a countdown
// and at the restore alike.
const maxManifestBytes = 16 << 20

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

// tarLayout tracks what an archive's entries make on disk, so the restore's check and
// its extraction refuse the same archives: a file whose path is already taken, or an
// entry under a path another entry made a file.
type tarLayout map[string]bool // path -> is a directory

func (l tarLayout) add(name string, dir bool) error {
	parts := strings.Split(name, "/")
	for i := 1; i < len(parts); i++ {
		p := strings.Join(parts[:i], "/")
		if isDir, ok := l[p]; ok && !isDir {
			return ErrArchive
		}
		l[p] = true
	}
	if isDir, ok := l[name]; ok && (!isDir || !dir) {
		return ErrArchive
	}
	l[name] = dir
	return nil
}

func untar(dst string, r io.Reader) error {
	tr := tar.NewReader(r)
	layout := tarLayout{}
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
			if err := layout.add(name, true); err != nil {
				return err
			}
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := layout.add(name, false); err != nil {
				return err
			}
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

// archiveEntry is what a check knows of one archive entry.
type archiveEntry struct {
	sha     string
	size    int64
	regular bool
}

// checkManifest holds an archive's manifest to the rules a restore applies: its
// format and backup id, the dump's checksum, every stored file's checksum, the file
// export's name, size and checksum, and the sealed field key opening with the
// passphrase. entry reports an archive path ("db/dump.sql"); an error means the
// entry is missing. It returns the opened field key, if the archive has one.
func checkManifest(man Manifest, id, passphrase string, entry func(name string) (archiveEntry, error)) ([]byte, error) {
	if man.Format != manifestFormat || man.ID != id {
		return nil, ErrArchive
	}
	sumOK := func(name, want string) bool {
		e, err := entry(name)
		return err == nil && e.regular && e.sha == want
	}
	if !sumOK("db/dump.sql", man.DumpSHA256) {
		return nil, ErrChecksum
	}
	for _, file := range man.Files {
		if !sumOK("files/"+file.SHA256, file.SHA256) {
			return nil, ErrChecksum
		}
	}
	if fb := man.FileBytes; fb != nil {
		if fb.Name != fileBytesName {
			return nil, ErrArchive
		}
		e, err := entry(fileBytesName)
		if err != nil || !e.regular || e.size != fb.Bytes || e.sha != fb.SHA256 {
			return nil, ErrChecksum
		}
	}
	if man.FieldKey == nil {
		return nil, nil
	}
	return openFieldKey(passphrase, id, man.FieldKey)
}

// CheckArchive reads an encrypted archive through without writing it anywhere and
// applies the checks a restore of backup id applies: every chunk decrypts with the
// passphrase, every path is safe, and the manifest passes checkManifest. The
// manifest comes back whenever one was read, so a caller can tell an archive of
// another backup from a damaged one.
func CheckArchive(r io.Reader, id, passphrase string) (Manifest, error) {
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() { pw.CloseWithError(Decrypt(pw, r, passphrase)) }()
	var man Manifest
	found := false
	entries := map[string]archiveEntry{}
	layout := tarLayout{}
	tr := tar.NewReader(pr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return man, err
		}
		name := path.Clean(hdr.Name)
		if name == "." || name == "" {
			continue
		}
		if strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") {
			return man, ErrUnsafePath
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := layout.add(name, true); err != nil {
				return man, err
			}
		case tar.TypeReg:
			if err := layout.add(name, false); err != nil {
				return man, err
			}
			var body io.Reader = tr
			var raw bytes.Buffer
			if name == "manifest.json" {
				if hdr.Size > maxManifestBytes {
					return man, ErrArchive
				}
				body = io.TeeReader(tr, &raw)
			}
			h := sha256.New()
			if name == fileBytesName {
				// Validate the nested tar while hashing its complete outer entry,
				// including any padding. No decrypted file data is written to disk.
				if err := checkCountdownExport(io.TeeReader(body, h)); err != nil {
					return man, err
				}
			}
			n, err := io.Copy(h, body)
			if name == fileBytesName {
				n = hdr.Size
			}
			if err != nil {
				return man, err
			}
			entries[name] = archiveEntry{sha: fmt.Sprintf("%x", h.Sum(nil)), size: n, regular: true}
			if name == "manifest.json" {
				found = json.Unmarshal(raw.Bytes(), &man) == nil
			}
		default:
			return man, ErrUnsafePath
		}
	}
	// Whatever follows the archive's end is still decrypted and checked.
	if _, err := io.Copy(io.Discard, pr); err != nil {
		return man, err
	}
	if !found {
		return man, ErrArchive
	}
	key, err := checkManifest(man, id, passphrase, func(name string) (archiveEntry, error) {
		e, ok := entries[name]
		if !ok {
			return e, os.ErrNotExist
		}
		return e, nil
	})
	clear(key)
	return man, err
}

// checkCountdownExport enforces the same manifest and object checks as
// checkFileExport on the streaming archive, before writers are stopped.
func checkCountdownExport(r io.Reader) error {
	tr := tar.NewReader(r)
	head, err := tr.Next()
	if err != nil || head.Name != fileManifestName || head.Typeflag != tar.TypeReg || head.Size > maxFileManifest {
		return ErrArchive
	}
	var list []exportObject
	dec := json.NewDecoder(tr)
	if dec.Decode(&list) != nil || dec.Decode(new(any)) != io.EOF {
		return ErrArchive
	}
	want := make(map[string]exportObject, len(list))
	for _, o := range list {
		if _, dup := want[o.ObjectID]; dup || o.ObjectID == "" || o.Size < 0 || len(o.SHA256) != sha256.Size*2 {
			return ErrArchive
		}
		want[o.ObjectID] = o
	}
	for {
		entry, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ErrArchive
		}
		id, ok := strings.CutPrefix(entry.Name, "objects/")
		obj, listed := want[id]
		if !ok || !listed || entry.Typeflag != tar.TypeReg {
			return ErrArchive
		}
		h := sha256.New()
		n, err := io.Copy(h, tr)
		if err != nil || n != obj.Size || obj.SHA256 != hex.EncodeToString(h.Sum(nil)) {
			return ErrChecksum
		}
		delete(want, id)
	}
	if len(want) != 0 {
		return ErrArchive
	}
	return nil
}
