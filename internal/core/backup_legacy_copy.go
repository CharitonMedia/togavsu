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

// checkedCopy is a kept copy whose SHA-256 matched the supervisor's record. A
// copy is hashed again before it is used whenever its size or time changed, the
// core restarted, or the range starts at byte 0, so a copy damaged on disk is
// never served from its start.
type checkedCopy struct {
	size int64
	mod  time.Time
	sum  string
}

var legacyCopyChecked sync.Map

// copyMatches reports whether the copy at path holds the backup meta describes:
// the same size and, when the supervisor gives one, the same SHA-256. With
// rehash, the open copy is hashed even when it was checked before, as a range
// that starts at byte 0 promises.
func copyMatches(f *os.File, path string, meta supBackup, rehash bool) bool {
	st, err := f.Stat()
	if err != nil || st.Size() != meta.Bytes {
		return false
	}
	if meta.SHA256 == "" {
		return true
	}
	if v, ok := legacyCopyChecked.Load(path); ok && !rehash {
		c := v.(checkedCopy)
		if c.size == st.Size() && c.mod.Equal(st.ModTime()) && c.sum == meta.SHA256 {
			return true
		}
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, io.NewSectionReader(f, int64(len("")), st.Size())); err != nil || hex.EncodeToString(digest.Sum(nil)) != meta.SHA256 {
		legacyCopyChecked.Delete(path)
		return false
	}
	noteCheckedCopy(path, meta.SHA256)
	return true
}

func noteCheckedCopy(path, sum string) {
	if st, err := os.Stat(path); err == nil && sum != "" {
		legacyCopyChecked.Store(path, checkedCopy{size: st.Size(), mod: st.ModTime(), sum: sum})
	}
}

// dropKeptCopy removes a copy and forgets that it was checked.
func dropKeptCopy(path string) {
	legacyCopyChecked.Delete(path)
	_ = os.Remove(path)
}

func (b *backups) legacyCopyDir() string { return filepath.Join(b.uploads, "downloads") }

func (b *backups) legacyCopyPath(id string) string {
	return filepath.Join(b.legacyCopyDir(), id+".tgbk")
}

// serveKeptCopy answers a range from a copy kept for an older supervisor. It
// reports false when there is no usable copy, so the caller asks the supervisor.
func (b *backups) serveKeptCopy(w http.ResponseWriter, r *http.Request, p domain.Principal, id string, requested byteRange) bool {
	path := b.legacyCopyPath(id)
	// The range is served from the file that was checked, so a range that
	// finishes the copy and removes it can't pull it out from under this one.
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	// The supervisor still decides whether the backup exists, how big it is,
	// and what its SHA-256 is. A copy that differs is fetched again.
	var meta supBackup
	if err := b.call(r.Context(), http.MethodGet, "/v1/backups/"+id, "", nil, &meta); err != nil {
		dropKeptCopy(path)
		fail(w, err)
		return true
	}
	if !copyMatches(f, path, meta, requested.fromStart()) {
		dropKeptCopy(path)
		return false
	}
	b.serveCopyRange(w, r, p, id, f, path, requested)
	return true
}

// keepLegacyCopy saves the whole archive an older supervisor sent, checking
// its size and SHA-256 against the supervisor's record of the backup.
func (b *backups) keepLegacyCopy(ctx context.Context, id string, meta supBackup, body io.Reader, rehash bool) (*os.File, error) {
	path := b.legacyCopyPath(id)
	lock, _ := legacyCopyLocks.LoadOrStore(path, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if f, err := os.Open(path); err == nil {
		if copyMatches(f, path, meta, rehash) {
			return f, nil // Another request finished the copy while this one waited.
		}
		_ = f.Close()
	}
	dropKeptCopy(path)
	if err := os.MkdirAll(b.legacyCopyDir(), 0o700); err != nil {
		return nil, err
	}
	b.sweepLegacyCopies(ctx)
	tmp, err := os.CreateTemp(b.legacyCopyDir(), id+".*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	digest := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, digest), body)
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return nil, err
	}
	if copyErr != nil || n != meta.Bytes || meta.SHA256 != "" && hex.EncodeToString(digest.Sum(nil)) != meta.SHA256 {
		return nil, errLegacyCopyShort
	}
	// Open the copy before it is renamed into place, so this request keeps it
	// even if another range finishes it and removes it right away.
	kept, err := os.Open(tmp.Name())
	if err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = kept.Close()
		return nil, err
	}
	noteCheckedCopy(path, meta.SHA256)
	if err := syncUploadDir(b.legacyCopyDir()); err != nil {
		_ = kept.Close()
		return nil, err
	}
	return kept, nil
}

var errLegacyCopyShort = errors.New("the supervisor sent an incomplete archive")

// serveCopyRange sends one range of a kept copy and audits it.
func (b *backups) serveCopyRange(w http.ResponseWriter, r *http.Request, p domain.Principal, id string, f *os.File, path string, requested byteRange) {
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
	v, checked := legacyCopyChecked.Load(path)
	if os.Chtimes(path, now, now) == nil && checked {
		// Marking the copy as used isn't a change to its bytes.
		noteCheckedCopy(path, v.(checkedCopy).sum)
	}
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
		dropKeptCopy(path)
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
			dropKeptCopy(name)
		}
	}
}
