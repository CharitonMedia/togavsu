package files

import (
	"context"
	"errors"
	"io"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// Part is the byte range a Download holds when it carries only part of the
// stored object. Both offsets are included.
type Part struct {
	First, Last int64
}

// Length is the number of bytes in the part.
func (p Part) Length() int64 { return p.Last - p.First + 1 }

type rangeKey struct{}

// WithRange asks OpenVersion and OpenRendition for one byte range of the object.
// A last offset below zero reads to the end. When the same stored object has
// already been read whole and matched its SHA-256 on this core, and the range
// does not start at byte 0, the range is served by itself: only the pieces of
// storage.BlockSize that hold it are read, and each is checked against the
// checksum it had when the whole object matched. Otherwise the whole object is
// read and checked, as without a range, and the caller picks out the bytes.
func WithRange(ctx context.Context, first, last int64) context.Context {
	return context.WithValue(ctx, rangeKey{}, Part{First: first, Last: last})
}

// wantsRange reports whether ctx carries a range from WithRange.
func wantsRange(ctx context.Context) bool {
	_, ok := ctx.Value(rangeKey{}).(Part)
	return ok
}

// checkedKey names one stored object exactly. Versions and renditions never
// change, and a move gives the object a new location, so piece checksums kept
// under this key describe the bytes for as long as the key does.
type checkedKey struct {
	id   domain.ID
	sha  string
	size int64
	loc  location
}

// checkedObjects keeps, in memory only, the piece checksums of stored objects
// whose whole bytes matched their recorded SHA-256 on this core. A restart
// forgets them, and so does a full cache; the next range then reads and checks
// the whole object again.
type checkedObjects = storage.BlockCache[checkedKey]

func checkedFor(o object, loc location) checkedKey {
	return checkedKey{id: o.ID, sha: o.SHA, size: o.Size, loc: loc}
}

// openPart opens o for a download. With a range from WithRange that it may
// serve by itself, it reads only the covering pieces from storage, checks
// them, and returns the part. Otherwise it opens the whole object, checked as
// it streams, and returns a nil part.
func (s *Service) openPart(ctx context.Context, o object) (io.ReadCloser, *Part, error) {
	want, ok := ctx.Value(rangeKey{}).(Part)
	if ok && want.First > zero && want.First < o.Size {
		if want.Last < zero || want.Last >= o.Size {
			want.Last = o.Size - 1
		}
		body, served, err := s.openChecked(ctx, o, want)
		if err != nil {
			return nil, nil, err
		}
		if served {
			return body, &want, nil
		}
	}
	body, err := s.open(ctx, o)
	if err != nil {
		return nil, nil, err
	}
	return body, nil, nil
}

// openChecked reads part of o from storage when the same stored object has
// matched its SHA-256 in full and its piece checksums are kept. It reads the
// whole pieces that hold the part and checks each one before any of its bytes
// are served. A piece that differs, or that ends early, forgets the object,
// raises the same storage alert as a whole read that fails, and fails the read.
// served is false when no checksums are kept, or when the backend could not
// open the range; the caller then reads the whole object.
func (s *Service) openChecked(ctx context.Context, o object, part Part) (body io.ReadCloser, served bool, err error) {
	loc, err := s.st.location(ctx, o.ID, o.Home)
	if err != nil {
		return nil, false, err
	}
	k := checkedFor(o, loc)
	sums, ok := s.checked.Get(k)
	if !ok {
		return nil, false, nil
	}
	b, err := s.at(ctx, loc)
	if err != nil {
		return nil, false, err
	}
	start, length := storage.CoveringBlocks(part.First, part.Last, o.Size)
	rc, err := b.Get(ctx, loc.Key, start, length)
	if err != nil {
		// The whole read decides, and alerts, on a missing or changed object.
		s.checked.Forget(k)
		return nil, false, nil
	}
	br := storage.NewBlockReader(rc, sums, part.First, part.Last, o.Size)
	br.OnFail = func(err error) {
		s.checked.Forget(k)
		if errors.Is(err, storage.ErrIntegrity) {
			s.alert(context.WithoutCancel(ctx), loc.Backend, o, err)
		}
	}
	// The first piece is checked before the download starts, so a piece that
	// differs there fails the request instead of a stream already under way.
	if err := br.Prime(); err != nil {
		_ = rc.Close()
		if errors.Is(err, storage.ErrIntegrity) {
			return nil, false, err
		}
		// Anything else, such as a dropped connection, goes to the whole read.
		return nil, false, nil
	}
	return checkedPart{BlockReader: br, rc: rc}, true, nil
}

// checkedPart is a range served piece by piece, each piece checked.
type checkedPart struct {
	*storage.BlockReader
	rc io.ReadCloser
}

func (c checkedPart) Close() error { return c.rc.Close() }

// countingBackend reports the bytes read through it, for tests.
type countingBackend struct {
	storage.Backend
	read func(n int)
}

func (c countingBackend) Get(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	rc, err := c.Backend.Get(ctx, key, offset, length)
	if err != nil {
		return nil, err
	}
	return countingReader{ReadCloser: rc, read: c.read}, nil
}

type countingReader struct {
	io.ReadCloser
	read func(n int)
}

func (c countingReader) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.read(n)
	return n, err
}
