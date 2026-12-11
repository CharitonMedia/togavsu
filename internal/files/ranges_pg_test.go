package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/storage"
)

// A range of a file is read whole and checked the first time. Once the stored
// object has matched its SHA-256 on this core, a later range that does not
// start at byte 0 reads only its own bytes from storage. A range at byte 0
// checks the whole object again, and a corrupted object is refused on that
// read; after the refusal, later ranges check the whole object again too.
func TestPGRangeReadsOnlyItsBytesOnceChecked(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(7, 8))
	data := make([]byte, 1<<20)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	f := e.create(e.attorney, NewFile{Name: "exhibit.bin", MatterID: e.open}, string(data))
	var read atomic.Int64
	e.svc.readBytes = func(n int) { read.Add(int64(n)) }

	const part = 64 << 10
	size := int64(len(data))
	// open returns the part the download holds (nil for the whole file), the
	// bytes it read, and the bytes read from storage.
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

	// The first range, not at byte 0, reads and checks the whole file. The
	// count is of stored bytes, which include any sealing.
	p, got, n, err := open(e.svc, part, 2*part-1)
	if err != nil || p != nil || !bytes.Equal(got, data) || n < size {
		t.Fatalf("first range: part %v, %d bytes back, %d read, %v", p, len(got), n, err)
	}

	// Later ranges read only their own bytes.
	var later int64
	for _, first := range []int64{2 * part, 5 * part, size - part} {
		p, got, n, err := open(e.svc, first, first+part-1)
		if err != nil || p == nil || p.First != first || p.Last != first+part-1 {
			t.Fatalf("range at %d: part %v, %v", first, p, err)
		}
		if !bytes.Equal(got, data[first:first+part]) {
			t.Fatalf("range at %d returned different bytes", first)
		}
		if n >= size/4 {
			t.Fatalf("range at %d read %d bytes of a %d byte file", first, n, size)
		}
		later += n
	}
	if later >= size {
		t.Fatalf("three later ranges read %d bytes, the whole file is %d", later, size)
	}
	// An open end reads to the end of the file, and only that.
	if p, got, n, err := open(e.svc, size-part, -1); err != nil || p == nil || p.Last != size-1 || !bytes.Equal(got, data[size-part:]) || n >= size/4 {
		t.Fatalf("open-ended range: %v, %d bytes, %d read, %v", p, len(got), n, err)
	}

	// A range at byte 0 checks the whole file again.
	if p, got, n, err := open(e.svc, 0, part-1); err != nil || p != nil || !bytes.Equal(got, data) || n < size {
		t.Fatalf("range at 0: %d bytes, %d read, %v", len(got), n, err)
	}

	// A core that restarts has checked nothing yet.
	fresh := e.reopen()
	fresh.readBytes = e.svc.readBytes
	if p, _, n, err := open(fresh, 3*part, 4*part-1); err != nil || p != nil || n < size {
		t.Fatalf("after a restart: %v, %d read, %v", p, n, err)
	}

	// Corrupt the stored object. Its checking read is refused and raises an
	// alert, and the next range checks the whole object again.
	var objects []string
	_ = filepath.WalkDir(e.root+"/local/objects", func(path string, de fs.DirEntry, err error) error {
		if err == nil && !de.IsDir() {
			objects = append(objects, path)
		}
		return err
	})
	if len(objects) != 1 {
		t.Fatalf("stored objects: %v", objects)
	}
	stored, err := os.ReadFile(objects[0])
	if err != nil {
		t.Fatal(err)
	}
	stored[len(stored)/2] ^= 0xff
	if err := os.WriteFile(objects[0], stored, 0o600); err != nil {
		t.Fatal(err)
	}
	alerts := e.mail.count()
	if _, _, _, err := open(e.svc, 0, part-1); !errors.Is(err, storage.ErrIntegrity) {
		t.Fatalf("range at 0 of a corrupted object: %v", err)
	}
	if e.mail.count() <= alerts {
		t.Fatal("a corrupted object raised no alert")
	}
	if p, _, n, err := open(e.svc, 2*part, 3*part-1); !errors.Is(err, storage.ErrIntegrity) || p != nil || n <= 3*part {
		t.Fatalf("later range of a corrupted object: %v, %d read, %v", p, n, err)
	}
}
