package files

import (
	"context"
	"io"

	"github.com/CharitonMedia/togavsu/internal/storage"
)

// Part is the byte range a Download holds when it carries only part of the
// stored object. Both offsets are included.
type Part struct {
	First, Last int64
}

// Length is the number of bytes in the part.
func (p Part) Length() int64 { return p.Last - p.First + 1 }

// openPart reads the complete object through its recorded SHA-256. Storage
// backends expose size but no reliable immutable generation, so a previous
// piece checksum is not proof that bytes outside a requested range are intact.
// The MCP recorder retains only the requested bytes and returns them only after
// the complete verified stream finishes.
func (s *Service) openPart(ctx context.Context, o object) (io.ReadCloser, *Part, error) {
	body, err := s.open(ctx, o)
	if err != nil {
		return nil, nil, err
	}
	return body, nil, nil
}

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
