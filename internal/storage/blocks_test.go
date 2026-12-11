package storage_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/storage"
)

func blockData(t *testing.T, size int64) ([]byte, []storage.BlockSum) {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	h := storage.NewBlockHasher()
	// Odd write sizes cross piece boundaries.
	for rest := data; len(rest) > 0; {
		n := min(len(rest), 777777)
		_, _ = h.Write(rest[:n])
		rest = rest[n:]
	}
	return data, h.Sums()
}

func readBlocks(data []byte, sums []storage.BlockSum, first, last int64) ([]byte, error) {
	size := int64(len(data))
	start, length := storage.CoveringBlocks(first, last, size)
	r := storage.NewBlockReader(bytes.NewReader(data[start:start+length]), sums, first, last, size)
	return io.ReadAll(r)
}

func TestBlockReaderServesOnlyCheckedPieces(t *testing.T) {
	const piece = storage.BlockSize
	data, sums := blockData(t, 3*piece+4321)
	if len(sums) != 4 {
		t.Fatalf("%d piece checksums", len(sums))
	}
	size := int64(len(data))
	for _, rg := range [][2]int64{{1, 9}, {piece - 3, piece + 3}, {piece, 2*piece - 1}, {5, size - 1}, {size - 1, size - 1}} {
		got, err := readBlocks(data, sums, rg[0], rg[1])
		if err != nil || !bytes.Equal(got, data[rg[0]:rg[1]+1]) {
			t.Fatalf("range %v: %d bytes, %v", rg, len(got), err)
		}
	}
	if start, length := storage.CoveringBlocks(piece+1, piece+2, size); start != piece || length != piece {
		t.Fatalf("covering: %d, %d", start, length)
	}
	if start, length := storage.CoveringBlocks(size-2, size-1, size); start != 3*piece || length != 4321 {
		t.Fatalf("covering the end: %d, %d", start, length)
	}

	// A changed byte in a covered piece fails the read; bytes of earlier,
	// matching pieces may already have gone out, never bytes of the changed one.
	changed := bytes.Clone(data)
	changed[piece+50] ^= 0xff
	var failed error
	start, length := storage.CoveringBlocks(piece-10, piece+10, size)
	r := storage.NewBlockReader(bytes.NewReader(changed[start:start+length]), sums, piece-10, piece+10, size)
	r.OnFail = func(err error) { failed = err }
	got, err := io.ReadAll(r)
	if !errors.Is(err, storage.ErrIntegrity) || !errors.Is(failed, storage.ErrIntegrity) || !bytes.Equal(got, data[piece-10:piece]) {
		t.Fatalf("changed piece: %d bytes, %v, %v", len(got), err, failed)
	}
	// Prime catches it in the first piece before anything is read.
	r = storage.NewBlockReader(bytes.NewReader(changed[piece:2*piece]), sums, piece+1, piece+2, size)
	if err := r.Prime(); !errors.Is(err, storage.ErrIntegrity) {
		t.Fatalf("prime over a changed piece: %v", err)
	}
	if n, err := r.Read(make([]byte, 8)); n != 0 || !errors.Is(err, storage.ErrIntegrity) {
		t.Fatalf("read after a failed prime: %d, %v", n, err)
	}
	// A piece that ends early fails too.
	r = storage.NewBlockReader(bytes.NewReader(data[piece:2*piece-1]), sums, piece+1, piece+2, size)
	if got, err := io.ReadAll(r); !errors.Is(err, storage.ErrIntegrity) || len(got) != 0 {
		t.Fatalf("short piece: %d bytes, %v", len(got), err)
	}
}

func TestBlockCacheStaysBounded(t *testing.T) {
	var c storage.BlockCache[int]
	big := make([]storage.BlockSum, storage.MaxBlockSums/2+1)
	c.Put(1, big)
	c.Put(2, big)
	_, one := c.Get(1)
	_, two := c.Get(2)
	if one || !two {
		t.Fatalf("a full cache kept %v and %v", one, two)
	}
	c.Put(3, make([]storage.BlockSum, storage.MaxBlockSums+1))
	if _, ok := c.Get(3); ok {
		t.Fatal("checksums too many to ever fit were kept")
	}
	c.Put(4, big[:3])
	c.ForgetIf(func(k int) bool { return k == 2 })
	if _, ok := c.Get(2); ok {
		t.Fatal("ForgetIf kept an entry")
	}
	if s, ok := c.Get(4); !ok || len(s) != 3 {
		t.Fatal("ForgetIf dropped another entry")
	}
	if !storage.BlocksFit(storage.BlockSize*storage.MaxBlockSums) || storage.BlocksFit(storage.BlockSize*storage.MaxBlockSums+1) {
		t.Fatal("BlocksFit")
	}
}
