package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// An older supervisor ignores Range and sends the whole archive. The core then
// keeps one copy of that archive and answers each range from the copy, so a
// large backup is read from the supervisor once, not once per range. The copy
// goes away after a range that reaches the end of the archive is sent, when its
// backup is deleted, or when it sits unused as long as an unfinished upload may
// wait. The core looks for unused copies every hour, whether or not anyone
// downloads, so a copy left by an update or an abandoned download goes too.

var legacyCopyLocks sync.Map

// A kept copy is locked read-only once it is saved: a finished backup never
// changes, and the core never opens the copy for writing again. A changed or
// replaced archive is always a fresh file. When the copy is saved, or when its
// whole SHA-256 matches the supervisor's record later, the core also keeps the
// SHA-256 of each storage.BlockSize piece of it, in memory only. Each later
// range reads the whole pieces that hold it and checks every one before any of
// its bytes are sent. A range that starts at byte 0 hashes the whole copy again.
// A restart, a full cache, or any change to the open file's device, inode, size
// or times means the whole copy is hashed again before the next range.

// keptCopyKey names the exact bytes of one kept copy: its path, what the open
// file's own Stat reports, and the supervisor's SHA-256 it matched.
type keptCopyKey struct {
	path     string
	dev, ino uint64
	size     int64
	mod      int64
	changed  int64
	sum      string
}

var keptCopySums storage.BlockCache[keptCopyKey]

func copyKey(path string, st os.FileInfo, sum string) keptCopyKey {
	dev, ino, changed := fileIdentity(st)
	return keptCopyKey{path: path, dev: dev, ino: ino, size: st.Size(), mod: st.ModTime().UnixNano(), changed: changed, sum: sum}
}

// countedCopy reports the bytes read from a kept copy to a test.
func (b *backups) countedCopy(r io.Reader) io.Reader {
	if b.readCopy == nil {
		return r
	}
	return countingCopyReader{r: r, read: b.readCopy}
}

type countingCopyReader struct {
	r    io.Reader
	read func(n int)
}

func (c countingCopyReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read(n)
	return n, err
}

// copySums reports whether the open copy at path holds the backup meta
// describes: the same size and, when the supervisor gives one, the same
// SHA-256. It returns the piece checksums a range is checked against, nil when
// the supervisor gives no SHA-256. Checksums kept for this exact file are used
// as they are; otherwise, or with rehash, the whole copy is hashed again.
func (b *backups) copySums(f *os.File, path string, meta supBackup, rehash bool) ([]storage.BlockSum, bool) {
	st, err := f.Stat()
	if err != nil || st.Size() != meta.Bytes {
		return nil, false
	}
	if meta.SHA256 == "" {
		return nil, true
	}
	k := copyKey(path, st, meta.SHA256)
	if sums, ok := keptCopySums.Get(k); ok && !rehash {
		return sums, true
	}
	digest, blocks := sha256.New(), storage.NewBlockHasher()
	whole := b.countedCopy(io.NewSectionReader(f, int64(len("")), st.Size()))
	if _, err := io.Copy(io.MultiWriter(digest, blocks), whole); err != nil || hex.EncodeToString(digest.Sum(nil)) != meta.SHA256 {
		keptCopySums.Forget(k)
		return nil, false
	}
	sums := blocks.Sums()
	keptCopySums.Put(k, sums)
	return sums, true
}

// usedMarkerSuffix names the empty file beside a kept copy whose time records
// when a range was last served from the copy.
const usedMarkerSuffix = ".used"

// markCopyUsed records that a range was served from the copy at path. Only the
// marker's time changes; the copy's own time stays the one that was checked.
func markCopyUsed(path string) {
	// Saving the marker again gives it the current time.
	_ = saveUploadFile(path+usedMarkerSuffix, nil)
}

// copyLastUsed is the later of the copy's own time, set when it was saved, and
// its marker's time, set each time a range is served from it.
func copyLastUsed(path string, st os.FileInfo) time.Time {
	last := st.ModTime()
	if used, err := os.Stat(path + usedMarkerSuffix); err == nil && used.ModTime().After(last) {
		last = used.ModTime()
	}
	return last
}

// dropKeptCopy removes a copy and its marker and forgets its checksums.
func dropKeptCopy(path string) {
	keptCopySums.ForgetIf(func(k keptCopyKey) bool { return k.path == path })
	_ = os.Remove(path)
	_ = os.Remove(path + usedMarkerSuffix)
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
	sums, ok := b.copySums(f, path, meta, requested.fromStart())
	if !ok {
		dropKeptCopy(path)
		return false
	}
	return b.serveCopyRange(w, r, p, id, f, path, requested, sums)
}

// keepLegacyCopy saves the whole archive an older supervisor sent, checking
// its size and SHA-256 against the supervisor's record of the backup, and
// locks the saved copy read-only. It returns the open copy and its piece
// checksums.
func (b *backups) keepLegacyCopy(ctx context.Context, id string, meta supBackup, body io.Reader, rehash bool) (*os.File, []storage.BlockSum, error) {
	path := b.legacyCopyPath(id)
	lock, _ := legacyCopyLocks.LoadOrStore(path, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if f, err := os.Open(path); err == nil {
		if sums, ok := b.copySums(f, path, meta, rehash); ok {
			return f, sums, nil // Another request finished the copy while this one waited.
		}
		_ = f.Close()
	}
	dropKeptCopy(path)
	if err := os.MkdirAll(b.legacyCopyDir(), 0o700); err != nil {
		return nil, nil, err
	}
	b.sweepLegacyCopies(ctx)
	tmp, err := os.CreateTemp(b.legacyCopyDir(), id+".*.tmp")
	if err != nil {
		return nil, nil, err
	}
	defer os.Remove(tmp.Name())
	digest, blocks := sha256.New(), storage.NewBlockHasher()
	n, copyErr := io.Copy(io.MultiWriter(tmp, digest, blocks), body)
	// A finished backup never changes, so its copy is read-only from here on:
	// only the core's own user may read it, and nothing opens it to write.
	const lockedCopy = 0o400
	if err := errors.Join(tmp.Chmod(lockedCopy), tmp.Sync(), tmp.Close()); err != nil {
		return nil, nil, err
	}
	if copyErr != nil || n != meta.Bytes || meta.SHA256 != "" && hex.EncodeToString(digest.Sum(nil)) != meta.SHA256 {
		return nil, nil, errLegacyCopyShort
	}
	// Open the copy before it is renamed into place, so this request keeps it
	// even if another range finishes it and removes it right away.
	kept, err := os.Open(tmp.Name())
	if err != nil {
		return nil, nil, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = kept.Close()
		return nil, nil, err
	}
	if err := syncUploadDir(b.legacyCopyDir()); err != nil {
		_ = kept.Close()
		return nil, nil, err
	}
	var sums []storage.BlockSum
	if meta.SHA256 != "" {
		// The checksums go under what the open file reports after the rename,
		// which can move its change time.
		st, err := kept.Stat()
		if err != nil {
			_ = kept.Close()
			return nil, nil, err
		}
		sums = blocks.Sums()
		keptCopySums.Put(copyKey(path, st, meta.SHA256), sums)
	}
	return kept, sums, nil
}

var errLegacyCopyShort = errors.New("the supervisor sent an incomplete archive")

// errKeptCopyChanged is a kept copy whose piece no longer matches the checksum
// it had when the whole copy matched.
var errKeptCopyChanged = errors.New("the kept copy of the archive changed on disk")

// serveCopyRange sends one range of a kept copy and audits it. With sums, it
// reads the whole pieces that hold the range and checks each against its
// checksum before any of its bytes are sent. A piece that differs, or that
// ends early, drops the copy, so the next range asks the supervisor, and fails
// the read. It reports false, having sent nothing, when the first piece
// already differs.
func (b *backups) serveCopyRange(w http.ResponseWriter, r *http.Request, p domain.Principal, id string, f *os.File, path string, requested byteRange, sums []storage.BlockSum) bool {
	st, err := f.Stat()
	if err != nil {
		fail(w, err)
		return true
	}
	size := st.Size()
	part, ok := requested.within(size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		problem(w, http.StatusRequestedRangeNotSatisfiable, "range_not_satisfiable", fmt.Sprintf("the archive has %d bytes", size))
		return true
	}
	var body io.Reader = b.countedCopy(io.NewSectionReader(f, part.first, part.length()))
	if sums != nil {
		start, length := storage.CoveringBlocks(part.first, part.last, size)
		checked := storage.NewBlockReader(b.countedCopy(io.NewSectionReader(f, start, length)), sums, part.first, part.last, size)
		checked.OnFail = func(err error) {
			log.Printf("backups: kept copy of %s refused: %v", id, err)
			dropKeptCopy(path)
		}
		if err := checked.Prime(); err != nil {
			return false
		}
		body = checked
	}
	got := part.contentRange(size)
	if err := b.record(r.Context(), p, "backup", id, "downloaded", got); err != nil {
		fail(w, err)
		return true
	}
	markCopyUsed(path)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+id+`.tgbk"`)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(part.length(), 10))
	w.Header().Set("Content-Range", got)
	w.WriteHeader(http.StatusPartialContent)
	sent, err := io.Copy(w, body)
	if err != nil || sent != part.length() {
		panic(http.ErrAbortHandler)
	}
	if part.first+part.length() == size {
		dropKeptCopy(path)
	}
	return true
}

// sweepLegacyCopies removes copies unused for as long as an unfinished upload
// may wait, going by each copy's marker when a range was served from it.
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
		st, err := os.Stat(name)
		if err != nil {
			continue
		}
		if copyPath, marker := strings.CutSuffix(name, usedMarkerSuffix); marker {
			// A marker goes with its copy; one left without a copy goes once it is old.
			if _, err := os.Stat(copyPath); os.IsNotExist(err) && st.ModTime().Before(cutoff) {
				_ = os.Remove(name)
			}
			continue
		}
		if copyLastUsed(name, st).Before(cutoff) {
			dropKeptCopy(name)
		}
	}
}
