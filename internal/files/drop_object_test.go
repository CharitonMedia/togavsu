package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/storage"
)

type deleteOnly struct {
	deleted []string
	err     error
}

func (d *deleteOnly) Put(context.Context, string, io.Reader, int64) error {
	return errors.New("unused")
}
func (d *deleteOnly) Get(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}
func (d *deleteOnly) Stat(context.Context, string) (storage.Info, error) {
	return storage.Info{}, errors.New("unused")
}
func (d *deleteOnly) Health(context.Context) error { return nil }
func (d *deleteOnly) Delete(_ context.Context, key string) error {
	d.deleted = append(d.deleted, key)
	return d.err
}

// A rollback of this call's own put deletes through the adapter the bytes
// went through. The service here has no store, so any backend lookup would
// fail the test; the delete runs even on a cancelled context.
func TestDropObjectUsesTheCarriedAdapter(t *testing.T) {
	s := &Service{}
	raw := &deleteOnly{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.dropObject(ctx, location{Backend: "backend-1", Key: "object-1", Sealed: true, known: true, raw: raw})
	if len(raw.deleted) != 1 || raw.deleted[0] != "object-1" {
		t.Fatalf("deleted %v", raw.deleted)
	}
}

// A delete that fails is logged with the backend and object ID, and nothing
// else, so an administrator can remove the object.
func TestDropObjectLogsAFailedDelete(t *testing.T) {
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })

	s := &Service{}
	raw := &deleteOnly{err: errors.New("synthetic: delete refused")}
	s.dropObject(context.Background(), location{Backend: "backend-1", Key: "object-1", raw: raw})
	out := buf.String()
	if !strings.Contains(out, "object-1") || !strings.Contains(out, "backend-1") || !strings.Contains(out, "delete refused") {
		t.Fatalf("failed delete not reported: %q", out)
	}

	buf.Reset()
	gone := &deleteOnly{err: storage.ErrNotFound}
	s.dropObject(context.Background(), location{Backend: "backend-1", Key: "object-2", raw: gone})
	if buf.Len() != 0 {
		t.Fatalf("an object already gone was reported: %q", buf.String())
	}
}
