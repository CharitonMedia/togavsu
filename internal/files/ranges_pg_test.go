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

// Every requested range must verify the complete current object when the backend
// has no reliable immutable generation. This also applies after a warm read.
func TestPGRangeVerifiesWholeObjectEveryTime(t *testing.T) {
	e, _, data, open := rangeEnv(t)
	for _, svc := range []*Service{e.svc, e.svc, e.reopen()} {
		svc.readBytes = e.svc.readBytes
		p, got, n, err := open(svc, 65536, 131071)
		if err != nil || p != nil || !bytes.Equal(got, data) || n < int64(len(data)) {
			t.Fatalf("complete verification: %v %d/%d %v", p, len(got), n, err)
		}
	}
}

func TestPGRangeCatchesASameLengthChange(t *testing.T) {
	e, f, data, open := rangeEnv(t)
	if _, _, _, err := open(e.svc, 65536, 131071); err != nil {
		t.Fatal(err)
	}
	rewriteStored(t, e, f, 2*storage.BlockSize+100)
	// Corruption outside the requested bytes is still detected and alerted.
	for _, first := range []int64{65536, 2*storage.BlockSize + 65536} {
		alerts := e.mail.count()
		if p, _, n, err := open(e.svc, first, first+65535); !errors.Is(err, storage.ErrIntegrity) || p != nil || n < int64(len(data)) {
			t.Fatalf("changed object: %v %d %v", p, n, err)
		}
		if e.mail.count() <= alerts {
			t.Fatal("changed object raised no alert")
		}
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
		d, err := svc.OpenVersion(ctx, e.attorney, f.ID, *f.CurrentVersionID, false)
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
