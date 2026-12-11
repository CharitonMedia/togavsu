package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/storage"
)

// A range of a file is read whole and checked the first time, and the checksum
// of each storage.BlockSize piece is kept in memory. A later range that does
// not start at byte 0 reads only the pieces that hold it and checks each one.
// A range at byte 0 checks the whole object again, and so does the first range
// after a restart.
func TestPGRangeReadsOnlyItsCheckedPieces(t *testing.T) {
	e, _, data, open := rangeEnv(t)
	const part = 64 << 10
	const piece = storage.BlockSize
	size := int64(len(data))

	// The first range, not at byte 0, reads and checks the whole file. The
	// count is of stored bytes, which include any sealing.
	p, got, n, err := open(e.svc, part, 2*part-1)
	if err != nil || p != nil || !bytes.Equal(got, data) || n < size {
		t.Fatalf("first range: part %v, %d bytes back, %d read, %v", p, len(got), n, err)
	}

	// Later ranges read only the whole pieces that hold them.
	for _, tc := range []struct{ first, last, pieces int64 }{
		{2 * part, 3*part - 1, 1},
		{piece + 5*part, piece + 6*part - 1, 1},
		{piece - part, piece + part - 1, 2},
		{size - part, size - 1, 2},
	} {
		p, got, n, err := open(e.svc, tc.first, tc.last)
		if err != nil || p == nil || p.First != tc.first || p.Last != tc.last {
			t.Fatalf("range at %d: part %v, %v", tc.first, p, err)
		}
		if !bytes.Equal(got, data[tc.first:tc.last+1]) {
			t.Fatalf("range at %d returned different bytes", tc.first)
		}
		start, length := storage.CoveringBlocks(tc.first, tc.last, size)
		if n < length || n >= length+piece || length > tc.pieces*piece || start%piece != 0 {
			t.Fatalf("range at %d read %d bytes for %d covering bytes of a %d byte file", tc.first, n, length, size)
		}
	}
	// An open end reads to the end of the file, and only its last piece.
	if p, got, n, err := open(e.svc, size-part, -1); err != nil || p == nil || p.Last != size-1 || !bytes.Equal(got, data[size-part:]) || n >= size/2 {
		t.Fatalf("open-ended range: %v, %d bytes, %d read, %v", p, len(got), n, err)
	}

	// A range at byte 0 checks the whole file again.
	if p, got, n, err := open(e.svc, 0, part-1); err != nil || p != nil || !bytes.Equal(got, data) || n < size {
		t.Fatalf("range at 0: %d bytes, %d read, %v", len(got), n, err)
	}

	// A core that restarts has kept no checksums yet: its first range reads and
	// checks the whole file, and its next one reads only its pieces.
	fresh := e.reopen()
	fresh.readBytes = e.svc.readBytes
	if p, _, n, err := open(fresh, 3*part, 4*part-1); err != nil || p != nil || n < size {
		t.Fatalf("after a restart: %v, %d read, %v", p, n, err)
	}
	if p, _, n, err := open(fresh, 3*part, 4*part-1); err != nil || p == nil || n >= size/2 {
		t.Fatalf("second range after a restart: %v, %d read, %v", p, n, err)
	}
}

// Once a file's piece checksums are kept, a change to its stored bytes that
// keeps the length is caught by the next range that covers it: the read fails,
// raises a storage alert, and forgets the checksums, so the range after that
// reads and checks the whole object, and is refused too. A range that covers
// none of the changed piece still reads before the checksums are forgotten.
func TestPGRangeCatchesASameLengthChange(t *testing.T) {
	e, f, data, open := rangeEnv(t)
	const part = 64 << 10
	const piece = storage.BlockSize
	size := int64(len(data))
	if _, _, _, err := open(e.svc, part, 2*part-1); err != nil {
		t.Fatal(err)
	}
	if p, _, n, err := open(e.svc, part, 2*part-1); err != nil || p == nil || n >= size/2 {
		t.Fatalf("warm range: %v, %d read, %v", p, n, err)
	}

	// Change one byte in the third piece, in place, with the same length.
	changed := 2*piece + 100
	rewriteStored(t, e, f, changed)

	// A range in another piece still reads, from checked pieces only.
	if p, got, n, err := open(e.svc, piece+part, piece+2*part-1); err != nil || p == nil || !bytes.Equal(got, data[piece+part:piece+2*part]) || n >= size/2 {
		t.Fatalf("range away from the change: %v, %d read, %v", p, n, err)
	}
	alerts := e.mail.count()
	// A range that covers the changed piece, though not the changed byte, fails
	// with no bytes returned and raises an alert.
	if p, got, _, err := open(e.svc, 2*piece+part, 2*piece+2*part-1); !errors.Is(err, storage.ErrIntegrity) || p != nil || len(got) != 0 {
		t.Fatalf("range over the changed piece: %v, %d bytes, %v", p, len(got), err)
	}
	if e.mail.count() <= alerts {
		t.Fatal("a changed piece raised no alert")
	}
	// The checksums are forgotten: the next range reads the whole object, which
	// fails its SHA-256 and alerts again.
	alerts = e.mail.count()
	if p, _, n, err := open(e.svc, piece+part, piece+2*part-1); !errors.Is(err, storage.ErrIntegrity) || p != nil || n < size {
		t.Fatalf("range after a refused piece: %v, %d read, %v", p, n, err)
	}
	if e.mail.count() <= alerts {
		t.Fatal("the whole read of a changed object raised no alert")
	}
}

// A change in a later piece, past the first one a range covers, fails the
// stream before any byte of that piece is returned.
func TestPGRangeFailsMidStreamOnAChangedPiece(t *testing.T) {
	e, f, data, open := rangeEnv(t)
	const part = 64 << 10
	const piece = storage.BlockSize
	if _, _, _, err := open(e.svc, part, 2*part-1); err != nil {
		t.Fatal(err)
	}
	rewriteStored(t, e, f, piece+10)
	alerts := e.mail.count()
	p, got, _, err := open(e.svc, piece-part, piece+part-1)
	if !errors.Is(err, storage.ErrIntegrity) || p == nil || int64(len(got)) > part {
		t.Fatalf("range over a changed second piece: %v, %d bytes, %v", p, len(got), err)
	}
	if !bytes.Equal(got, data[piece-part:piece-part+int64(len(got))]) {
		t.Fatal("bytes before the changed piece differ")
	}
	if e.mail.count() <= alerts {
		t.Fatal("a changed piece raised no alert")
	}
}

type rangeOpen func(svc *Service, first, last int64) (*Part, []byte, int64, error)

// rangeEnv stores a file of a few pieces and returns an opener that reports
// the part a download holds (nil for the whole file), the bytes it read, and
// the bytes read from storage.
func rangeEnv(t *testing.T) (*env, FileView, []byte, rangeOpen) {
	t.Helper()
	e := newEnv(t)
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(7, 8))
	data := make([]byte, 4*storage.BlockSize+12345)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	f := e.create(e.attorney, NewFile{Name: "exhibit.bin", MatterID: e.open}, string(data))
	var read atomic.Int64
	e.svc.readBytes = func(n int) { read.Add(int64(n)) }
	open := func(svc *Service, first, last int64) (*Part, []byte, int64, error) {
		t.Helper()
		read.Store(0)
		d, err := svc.OpenVersion(WithRange(ctx, first, last), e.attorney, f.ID, *f.CurrentVersionID, false)
		if err != nil {
			return nil, nil, read.Load(), err
		}
		defer d.Close()
		got, err := io.ReadAll(d.Body)
		return d.Part, got, read.Load(), err
	}
	return e, f, data, open
}

// rewriteStored stores the file's bytes again under the same key, sealed as
// before, with the byte at offset changed: the same length, different content.
func rewriteStored(t *testing.T, e *env, f FileView, offset int64) {
	t.Helper()
	ctx := context.Background()
	v, err := e.svc.st.getVersion(ctx, *f.CurrentVersionID)
	if err != nil {
		t.Fatal(err)
	}
	o := versionObject(v)
	loc, err := e.svc.st.location(ctx, o.ID, o.Home)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.at(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := b.Get(ctx, loc.Key, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || int64(len(body)) != o.Size {
		t.Fatalf("stored bytes: %d of %d, %v", len(body), o.Size, err)
	}
	body[offset] ^= 0xff
	if err := b.Delete(ctx, loc.Key); err != nil {
		t.Fatal(err)
	}
	if err := b.Put(ctx, loc.Key, bytes.NewReader(body), o.Size); err != nil {
		t.Fatal(err)
	}
}
