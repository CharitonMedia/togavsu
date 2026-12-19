package files

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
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

// Synthetic markers stand in for what a provider can put in an error: a
// response body, a request URL with a signature, and a credential. None of
// them may reach the log.
const (
	markBody  = "SYNTH-RESPONSE-BODY-4c1e"
	markURL   = "https://synthetic.invalid/bucket/object-1?X-Synth-Signature=SYNTH-SIG-9a07"
	markCred  = "SYNTH-ACCESS-KEY-77b2"
	markInner = "SYNTH-WRAPPED-PROVIDER-TEXT-03dd"
)

func syntheticProviderError() error {
	return fmt.Errorf("delete %s: status 403: %s (key %s): %w", markURL, markBody, markCred, errors.New(markInner))
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return &buf
}

func assertNoMarkers(t *testing.T, out string) {
	t.Helper()
	for _, m := range []string{markBody, markURL, "SYNTH-SIG-9a07", "synthetic.invalid", markCred, markInner, "status 403"} {
		if strings.Contains(out, m) {
			t.Fatalf("cleanup log carries provider text %q: %q", m, out)
		}
	}
}

// A delete that fails is logged with the storage and object ID, the step and
// a fixed category, and nothing from the provider's error.
func TestDropObjectLogsAFailedDeleteWithoutProviderText(t *testing.T) {
	buf := captureLog(t)
	s := &Service{}
	raw := &deleteOnly{err: syntheticProviderError()}
	s.dropObject(context.Background(), location{Backend: "backend-1", Key: "object-1", raw: raw})
	out := buf.String()
	for _, want := range []string{"object-1", "backend-1", "step=delete", "category=provider_error"} {
		if !strings.Contains(out, want) {
			t.Fatalf("failed delete log lacks %q: %q", want, out)
		}
	}
	assertNoMarkers(t, out)
}

// A sentinel wrapped in provider text gives its category; the text around it
// is still left out.
func TestDropObjectCategoryComesFromTheSentinelOnly(t *testing.T) {
	buf := captureLog(t)
	s := &Service{}
	raw := &deleteOnly{err: fmt.Errorf("%s %s: %w", markBody, markCred, storage.ErrKey)}
	s.dropObject(context.Background(), location{Backend: "backend-1", Key: "object-1", raw: raw})
	out := buf.String()
	if !strings.Contains(out, "step=delete category=invalid_key") {
		t.Fatalf("sentinel category missing: %q", out)
	}
	assertNoMarkers(t, out)
}

// An object already gone is not reported, also when the not-found comes
// wrapped in provider text.
func TestDropObjectIsQuietWhenTheObjectIsAlreadyGone(t *testing.T) {
	buf := captureLog(t)
	s := &Service{}
	for _, err := range []error{storage.ErrNotFound, fmt.Errorf("%s: %w", markBody, storage.ErrNotFound)} {
		s.dropObject(context.Background(), location{Backend: "backend-1", Key: "object-2", raw: &deleteOnly{err: err}})
	}
	if buf.Len() != 0 {
		t.Fatalf("an object already gone was reported: %q", buf.String())
	}
}

func TestDropCategoryIsAFixedWord(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "timeout"},
		{fmt.Errorf("%s: %w", markBody, context.Canceled), "cancelled"},
		{repository.ErrNotFound, "storage_missing"},
		{fmt.Errorf("%s: %w", markCred, storage.ErrConfig), "settings"},
		{storage.ErrKey, "invalid_key"},
		{syntheticProviderError(), "provider_error"},
	}
	for i, c := range cases {
		if got := dropCategory(c.err); got != c.want {
			t.Fatalf("case %d: dropCategory = %q, want %q", i, got, c.want)
		}
	}
}

// fakeBackendDriver answers only the storage_backends lookup, from the state
// registered under the DSN. Any other query fails, so a test notices an
// accidental dependency.
type fakeBackendDriver struct{}

type fakeBackendState struct {
	// openErr fails every connection; rows are returned in turn, one per
	// lookup, and the last repeats.
	openErr error
	rows    [][]driver.Value
	lookups int
}

var (
	fakeBackendMu     sync.Mutex
	fakeBackendStates = map[string]*fakeBackendState{}
)

func init() { sql.Register("files-fake-backend", fakeBackendDriver{}) }

func openFakeBackendDB(t *testing.T, st *fakeBackendState) *sql.DB {
	t.Helper()
	fakeBackendMu.Lock()
	fakeBackendStates[t.Name()] = st
	fakeBackendMu.Unlock()
	t.Cleanup(func() {
		fakeBackendMu.Lock()
		delete(fakeBackendStates, t.Name())
		fakeBackendMu.Unlock()
	})
	pool, err := sql.Open("files-fake-backend", t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

type fakeBackendConn struct{ st *fakeBackendState }

func (fakeBackendDriver) Open(dsn string) (driver.Conn, error) {
	fakeBackendMu.Lock()
	st := fakeBackendStates[dsn]
	fakeBackendMu.Unlock()
	if st == nil {
		return nil, errors.New("unknown fake backend DSN")
	}
	if st.openErr != nil {
		return nil, st.openErr
	}
	return &fakeBackendConn{st: st}, nil
}
func (*fakeBackendConn) Close() error { return nil }
func (*fakeBackendConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected SQL prepare")
}
func (*fakeBackendConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected SQL transaction")
}
func (c *fakeBackendConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.HasPrefix(q, "SELECT "+backendCols+" FROM storage_backends WHERE id = ") {
		return nil, errors.New("unexpected SQL query: " + q)
	}
	fakeBackendMu.Lock()
	defer fakeBackendMu.Unlock()
	i := c.st.lookups
	if i >= len(c.st.rows) {
		i = len(c.st.rows) - 1
	}
	c.st.lookups++
	return &fakeBackendRows{values: c.st.rows[i]}, nil
}

type fakeBackendRows struct{ values []driver.Value }

func (*fakeBackendRows) Columns() []string { return strings.Split(backendCols, ", ") }
func (*fakeBackendRows) Close() error      { return nil }
func (r *fakeBackendRows) Next(dest []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dest, r.values)
	r.values = nil
	return nil
}

// A cleanup whose adapter lookup fails logs the step and category, not the
// lookup error's text.
func TestDropObjectLogsAFailedLookupWithoutItsText(t *testing.T) {
	buf := captureLog(t)
	pool := openFakeBackendDB(t, &fakeBackendState{openErr: syntheticProviderError()})
	s := &Service{st: &store{pool: pool, dialect: "sqlite"}, adapters: map[domain.ID]cached{}}
	s.dropObject(context.Background(), location{Backend: "backend-1", Key: "object-1"})
	out := buf.String()
	for _, want := range []string{"object-1", "backend-1", "step=adapter", "category=provider_error"} {
		if !strings.Contains(out, want) {
			t.Fatalf("failed lookup log lacks %q: %q", want, out)
		}
	}
	assertNoMarkers(t, out)
}

// The storage's settings change between two lookups of the same row: the
// first names folder A, every later one folder B. putSealedOn writes through
// the adapter it carries for rollback, so the sealed bytes land in A, the
// carried adapter finds them, B stays empty, and the rollback removes them.
func TestPutSealedOnWritesThroughTheAdapterItCarries(t *testing.T) {
	ctx := context.Background()
	key := bytes.Repeat([]byte{7}, 32)
	s := &Service{blobKey: key, configKey: key, adapters: map[domain.ID]cached{}}
	dirA, dirB := t.TempDir(), t.TempDir()
	setA, err := s.sealSettings(storage.Settings{Path: dirA})
	if err != nil {
		t.Fatal(err)
	}
	setB, err := s.sealSettings(storage.Settings{Path: dirB})
	if err != nil {
		t.Fatal(err)
	}
	row := func(updated int64, settings string) []driver.Value {
		return []driver.Value{"backend-1", int64(1), updated, "user-1", storage.KindLocalDisk, "Synthetic disk",
			settings, int64(0), int64(1), "ok", int64(0), int64(0)}
	}
	st := &fakeBackendState{rows: [][]driver.Value{row(1, setA), row(2, setB)}}
	s.st = &store{pool: openFakeBackendDB(t, st), dialect: "sqlite"}

	body := []byte("synthetic import bytes")
	loc, err := s.putSealedOn(ctx, "backend-1", "object-1", bytes.NewReader(body), int64(len(body)), true)
	if err != nil {
		t.Fatal(err)
	}
	if !loc.Sealed || loc.raw == nil {
		t.Fatalf("location %+v", loc)
	}
	if _, err := loc.raw.Stat(ctx, "object-1"); err != nil {
		t.Fatalf("the carried adapter does not hold the bytes: %v", err)
	}
	other, err := storage.NewDisk(dirB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Stat(ctx, "object-1"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("bytes went through a second lookup's adapter: %v", err)
	}
	s.dropObject(ctx, loc)
	if _, err := loc.raw.Stat(ctx, "object-1"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("rollback left the bytes: %v", err)
	}
}
