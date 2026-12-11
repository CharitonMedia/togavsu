package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// An older supervisor ignores Range and sends the whole archive. The core then
// keeps one copy of that archive and answers each range from the copy, so a
// large backup is read from the supervisor once, not once per range. The copy
// goes away after a range that reaches the end of the archive is sent, when its
// backup is deleted, or when it sits unused as long as an unfinished upload may
// wait. The core looks for unused copies every hour, whether or not anyone
// downloads, so a copy left by an update or an abandoned download goes too.

var legacyCopyLocks sync.Map

func (b *backups) legacyCopyDir() string { return filepath.Join(b.uploads, "downloads") }

func (b *backups) legacyCopyPath(id string) string {
	return filepath.Join(b.legacyCopyDir(), id+".tgbk")
}

// serveKeptCopy answers a range from a copy kept for an older supervisor. It
// reports false when there is no usable copy, so the caller asks the supervisor.
func (b *backups) serveKeptCopy(w http.ResponseWriter, r *http.Request, p domain.Principal, id string, requested byteRange) bool {
	path := b.legacyCopyPath(id)
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	// The supervisor still decides whether the backup exists and how big it is.
	var meta supBackup
	if err := b.call(r.Context(), http.MethodGet, "/v1/backups/"+id, "", nil, &meta); err != nil {
		_ = os.Remove(path)
		fail(w, err)
		return true
	}
	if st.Size() != meta.Bytes {
		_ = os.Remove(path)
		return false
	}
	b.serveCopyRange(w, r, p, id, path, requested)
	return true
}

// keepLegacyCopy saves the whole archive an older supervisor sent, checking
// its size and SHA-256 against the supervisor's record of the backup.
func (b *backups) keepLegacyCopy(ctx context.Context, id string, meta supBackup, body io.Reader) (string, error) {
	path := b.legacyCopyPath(id)
	lock, _ := legacyCopyLocks.LoadOrStore(path, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if st, err := os.Stat(path); err == nil && st.Size() == meta.Bytes {
		return path, nil // Another request finished the copy while this one waited.
	}
	if err := os.MkdirAll(b.legacyCopyDir(), 0o700); err != nil {
		return "", err
	}
	b.sweepLegacyCopies(ctx)
	tmp, err := os.CreateTemp(b.legacyCopyDir(), id+".*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	digest := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, digest), body)
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return "", err
	}
	if copyErr != nil || n != meta.Bytes || meta.SHA256 != "" && hex.EncodeToString(digest.Sum(nil)) != meta.SHA256 {
		return "", errLegacyCopyShort
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return path, syncUploadDir(b.legacyCopyDir())
}

var errLegacyCopyShort = errors.New("the supervisor sent an incomplete archive")

// serveCopyRange sends one range of a kept copy and audits it.
func (b *backups) serveCopyRange(w http.ResponseWriter, r *http.Request, p domain.Principal, id, path string, requested byteRange) {
	f, err := os.Open(path)
	if err != nil {
		fail(w, err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		fail(w, err)
		return
	}
	size := st.Size()
	part, ok := requested.within(size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		problem(w, http.StatusRequestedRangeNotSatisfiable, "range_not_satisfiable", fmt.Sprintf("the archive has %d bytes", size))
		return
	}
	got := part.contentRange(size)
	if err := b.record(r.Context(), p, "backup", id, "downloaded", got); err != nil {
		fail(w, err)
		return
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+id+`.tgbk"`)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(part.length(), 10))
	w.Header().Set("Content-Range", got)
	w.WriteHeader(http.StatusPartialContent)
	sent, err := io.Copy(w, io.NewSectionReader(f, part.first, part.length()))
	if err != nil || sent != part.length() {
		panic(http.ErrAbortHandler)
	}
	if part.first+part.length() == size {
		_ = os.Remove(path)
	}
}

// sweepLegacyCopies removes copies unused for as long as an unfinished upload
// may wait.
func (b *backups) sweepLegacyCopies(ctx context.Context) {
	hours, err := b.app.intSetting(ctx, "backups.unfinished_upload_hours")
	if err != nil {
		return
	}
	keep, err := time.ParseDuration(strconv.Itoa(hours) + "h")
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-keep)
	names, _ := filepath.Glob(filepath.Join(b.legacyCopyDir(), "*"))
	for _, name := range names {
		if st, err := os.Stat(name); err == nil && st.ModTime().Before(cutoff) {
			_ = os.Remove(name)
		}
	}
}
