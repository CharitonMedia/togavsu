package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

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
// A last offset below zero reads to the end. The range is served by itself only
// when the same stored object has already been read whole and matched its
// SHA-256, and the range does not start at byte 0. Otherwise the whole object
// is read and checked, as without a range, and the caller picks out the bytes.
func WithRange(ctx context.Context, first, last int64) context.Context {
	return context.WithValue(ctx, rangeKey{}, Part{First: first, Last: last})
}

// checkedKey names one stored object exactly. Versions and renditions never
// change, and a move gives the object a new location, so a match recorded
// under this key holds for as long as the key does.
type checkedKey struct {
	id   domain.ID
	sha  string
	size int64
	loc  location
}

// maxChecked bounds the memory the checked objects take. When it fills, the
// list starts over, and the next read of each object checks it again.
const maxChecked = 1 << 12

// checkedObjects remembers stored objects whose whole bytes matched their
// recorded SHA-256 on this core. A restart forgets them.
type checkedObjects struct {
	mu   sync.Mutex
	seen map[checkedKey]bool
}

func (c *checkedObjects) has(k checkedKey) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen[k]
}

func (c *checkedObjects) add(k checkedKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil || len(c.seen) >= maxChecked {
		c.seen = map[checkedKey]bool{}
	}
	c.seen[k] = true
}

func (c *checkedObjects) forget(k checkedKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.seen, k)
}

func checkedFor(o object, loc location) checkedKey {
	return checkedKey{id: o.ID, sha: o.SHA, size: o.Size, loc: loc}
}

// openPart opens o for a download. With a range from WithRange that it may
// serve by itself, it reads only those bytes from storage and returns the part.
// Otherwise it opens the whole object, checked as it streams, and returns a
// nil part.
func (s *Service) openPart(ctx context.Context, o object) (io.ReadCloser, *Part, error) {
	want, ok := ctx.Value(rangeKey{}).(Part)
	if ok && want.First > zero && want.First < o.Size {
		if want.Last < zero || want.Last >= o.Size {
			want.Last = o.Size - 1
		}
		body, served, err := s.openChecked(ctx, o, want)
		if err != nil || served {
			return body, &want, err
		}
	}
	body, err := s.open(ctx, o)
	if err != nil {
		return nil, nil, err
	}
	return body, nil, nil
}

// openChecked reads part of o straight from storage when the same stored object
// has already matched its SHA-256. served is false when it has not, or when the
// backend could not open the range; the caller then reads the whole object.
func (s *Service) openChecked(ctx context.Context, o object, part Part) (body io.ReadCloser, served bool, err error) {
	loc, err := s.st.location(ctx, o.ID, o.Home)
	if err != nil {
		return nil, false, err
	}
	k := checkedFor(o, loc)
	if !s.checked.has(k) {
		return nil, false, nil
	}
	b, err := s.at(ctx, loc)
	if err != nil {
		return nil, false, err
	}
	rc, err := b.Get(ctx, loc.Key, part.First, part.Length())
	if err != nil {
		// The whole read decides, and alerts, on a missing or changed object.
		s.checked.forget(k)
		return nil, false, nil
	}
	return &partReader{rc: rc, left: part.Length(), fail: func(err error) {
		s.checked.forget(k)
		if errors.Is(err, storage.ErrIntegrity) {
			s.alert(context.WithoutCancel(ctx), loc.Backend, o, err)
		}
	}}, true, nil
}

// partReader reads one range and fails if the backend sends fewer bytes than
// the range holds, so a short read never looks whole.
type partReader struct {
	rc   io.ReadCloser
	left int64
	fail func(error)
	err  error
}

func (p *partReader) Read(b []byte) (int, error) {
	if p.err != nil {
		return 0, p.err
	}
	if p.left <= zero {
		return 0, io.EOF
	}
	if int64(len(b)) > p.left {
		b = b[:p.left]
	}
	n, err := p.rc.Read(b)
	p.left -= int64(n)
	switch {
	case errors.Is(err, io.EOF) && p.left > zero:
		err = fmt.Errorf("%w: the range ended %d bytes early", storage.ErrIntegrity, p.left)
	case errors.Is(err, io.EOF):
		return n, io.EOF
	case err == nil:
		return n, nil
	}
	p.err = err
	if p.fail != nil {
		p.fail(err)
		p.fail = nil
	}
	return n, err
}

func (p *partReader) Close() error { return p.rc.Close() }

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
