package storage

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"sync"
)

// BlockSize is the size of the pieces a ranged read checks. A read that
// matches an object's SHA-256 in full also takes the SHA-256 of each piece,
// and a later range reads and checks only the pieces that hold its bytes.
const BlockSize = int64(1 << 20)

// MaxBlockSums bounds the piece checksums one BlockCache keeps in memory: a
// little over eight MiB of checksums, which cover 256 GiB of objects.
const MaxBlockSums = 1 << 18

// BlockSum is the SHA-256 of one piece.
type BlockSum = [sha256.Size]byte

// BlocksFit reports whether the piece checksums of an object of size bytes fit
// in a BlockCache.
func BlocksFit(size int64) bool {
	return size >= zero && (size+BlockSize-1)/BlockSize <= MaxBlockSums
}

// BlockHasher takes the SHA-256 of each BlockSize piece of what is written to it.
type BlockHasher struct {
	h    hash.Hash
	fill int64
	sums []BlockSum
}

// NewBlockHasher returns an empty BlockHasher.
func NewBlockHasher() *BlockHasher { return &BlockHasher{h: sha256.New()} }

func (b *BlockHasher) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		take := min(int64(len(p)), BlockSize-b.fill)
		b.h.Write(p[:take])
		b.fill += take
		p = p[take:]
		if b.fill == BlockSize {
			b.finish()
		}
	}
	return n, nil
}

func (b *BlockHasher) finish() {
	var s BlockSum
	copy(s[:], b.h.Sum(nil))
	b.sums = append(b.sums, s)
	b.h.Reset()
	b.fill = zero
}

// Sums ends the last, shorter piece and returns the checksum of every piece.
func (b *BlockHasher) Sums() []BlockSum {
	if b.fill > zero {
		b.finish()
	}
	return b.sums
}

// CoveringBlocks returns where the whole pieces that hold bytes first through
// last of an object of size bytes start, and how many bytes they hold.
func CoveringBlocks(first, last, size int64) (start, length int64) {
	start = first / BlockSize * BlockSize
	end := min((last/BlockSize+1)*BlockSize, size)
	return start, end - start
}

// BlockReader serves bytes first through last of an object of size bytes from
// r, which holds the covering pieces CoveringBlocks names. It reads one whole
// piece at a time and checks it against its recorded checksum before it hands
// out any of its bytes. A piece that differs, or that ends early, fails the
// read with ErrIntegrity, and none of its bytes are returned.
type BlockReader struct {
	r           io.Reader
	sums        []BlockSum
	size        int64
	next        int64
	first, last int64
	buf         []byte
	out         []byte
	err         error
	// OnFail runs once when the read fails, before Read returns the error.
	OnFail func(err error)
}

// NewBlockReader returns a BlockReader for bytes first through last.
func NewBlockReader(r io.Reader, sums []BlockSum, first, last, size int64) *BlockReader {
	start, _ := CoveringBlocks(first, last, size)
	return &BlockReader{r: r, sums: sums, size: size, next: start, first: first, last: last}
}

// Prime reads and checks the first piece, so a piece that differs fails the
// read before any byte is sent.
func (b *BlockReader) Prime() error {
	if b.err != nil || len(b.out) > 0 {
		return b.err
	}
	err := b.fill()
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (b *BlockReader) fill() error {
	if b.next > b.last || b.next >= b.size {
		return io.EOF
	}
	n := min(BlockSize, b.size-b.next)
	piece := b.next / BlockSize
	if piece >= int64(len(b.sums)) {
		return b.fail(fmt.Errorf("%w: no checksum for the piece at byte %d", ErrIntegrity, b.next))
	}
	if b.buf == nil {
		b.buf = make([]byte, min(BlockSize, b.size))
	}
	block := b.buf[:n]
	if _, err := io.ReadFull(b.r, block); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = fmt.Errorf("%w: the piece at byte %d ended early", ErrIntegrity, b.next)
		}
		return b.fail(err)
	}
	if sha256.Sum256(block) != b.sums[piece] {
		return b.fail(fmt.Errorf("%w: the piece at byte %d does not match its checksum", ErrIntegrity, b.next))
	}
	from := max(b.first-b.next, zero)
	to := min(b.last+1-b.next, n)
	b.out = block[from:to]
	b.next += n
	return nil
}

func (b *BlockReader) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if len(b.out) == 0 {
		if err := b.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, b.out)
	b.out = b.out[n:]
	return n, nil
}

func (b *BlockReader) fail(err error) error {
	b.err, b.out = err, nil
	if b.OnFail != nil {
		b.OnFail(err)
		b.OnFail = nil
	}
	return err
}

// BlockCache keeps the piece checksums of objects whose whole bytes matched,
// in memory only, under a key that names the exact bytes. It holds at most
// MaxBlockSums checksums. To make room it drops other entries; an object
// without an entry is read and checked whole again on its next range.
type BlockCache[K comparable] struct {
	mu   sync.Mutex
	held int
	sums map[K][]BlockSum
}

// Get returns the checksums kept for k.
func (c *BlockCache[K]) Get(k K) ([]BlockSum, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.sums[k]
	return s, ok
}

// Put keeps sums for k. Checksums that would never fit are not kept.
func (c *BlockCache[K]) Put(k K, sums []BlockSum) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forget(k)
	if len(sums) > MaxBlockSums {
		return
	}
	if c.sums == nil {
		c.sums = map[K][]BlockSum{}
	}
	for other, s := range c.sums {
		if c.held+len(sums) <= MaxBlockSums {
			break
		}
		delete(c.sums, other)
		c.held -= len(s)
	}
	c.sums[k] = sums
	c.held += len(sums)
}

// Forget drops the checksums kept for k.
func (c *BlockCache[K]) Forget(k K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forget(k)
}

// ForgetIf drops every entry whose key drop reports true.
func (c *BlockCache[K]) ForgetIf(drop func(K) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.sums {
		if drop(k) {
			c.forget(k)
		}
	}
}

func (c *BlockCache[K]) forget(k K) {
	if s, ok := c.sums[k]; ok {
		delete(c.sums, k)
		c.held -= len(s)
	}
}
