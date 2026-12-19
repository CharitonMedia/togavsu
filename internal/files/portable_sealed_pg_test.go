package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sealedMarker is an invented identifier. It must never appear in storage.
const sealedMarker = "SYNTHETIC-IMPORT-MARKER-7f3c"

// rawObjects reads every stored object under the local backend.
func (e *env) rawObjects() map[string][]byte {
	e.t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(e.root+"/local", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[d.Name()] = b
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// assertNoPlaintext fails when any stored object other than skip carries the
// marker, and when an object not in before is not sealed.
func (e *env) assertNoPlaintext(before map[string][]byte, skip, when string) {
	e.t.Helper()
	for name, b := range e.rawObjects() {
		if name == skip {
			continue
		}
		if strings.Contains(string(b), sealedMarker) {
			e.t.Fatalf("%s: object %s holds the plaintext marker", when, name)
		}
		if _, old := before[name]; !old && !strings.HasPrefix(string(b), "TGVSEAL1") {
			e.t.Fatalf("%s: new object %s is not sealed", when, name)
		}
	}
}

func (e *env) sealedRows(version string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRowContext(context.Background(),
		`SELECT count(*) FROM file_object_locations WHERE object_id = $1 AND sealed = 1`, version).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func sealedOriginal(e *env, sourceFile, body string) PortableOriginal {
	sum := sha256.Sum256([]byte(body))
	archive := sha256.Sum256([]byte("archive-" + sourceFile))
	return PortableOriginal{
		Name: sourceFile + ".txt", MatterID: e.open, MediaType: "text/plain",
		Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]),
		InstallationID: "install-sealed", SourceSystem: "synthetic", DatasetID: "dataset-sealed",
		SourceFileID: sourceFile, SourceVersionID: sourceFile + "-v1", ArchiveSHA256: hex.EncodeToString(archive[:]),
	}
}

// With storage encryption turned off, a portable original is still sealed
// before commit, reads back through the normal file path, replays, and
// leaves only ciphertext after a definite rollback or an unknown outcome.
func TestPGPortableOriginalIsSealedWithEncryptionOff(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	no := false
	if _, err := e.svc.UpdateBackend(ctx, e.admin, e.local.ID, BackendWrite{Encryption: &no}); err != nil {
		t.Fatal(err)
	}
	// An ordinary file on the same backend is still stored in plaintext, so
	// the import's sealing does not come from the backend setting.
	plain := e.create(e.staff, NewFile{Name: "ordinary.txt", MatterID: e.open}, "ordinary "+sealedMarker)
	ordinary := string(*plain.CurrentVersionID)
	if !strings.Contains(string(e.rawObjects()[ordinary]), sealedMarker) {
		t.Fatal("the backend no longer stores ordinary files in plaintext; this test needs it off")
	}
	before := e.rawObjects()
	checkImports := func(when string) {
		t.Helper()
		e.assertNoPlaintext(before, ordinary, when)
	}

	// Approved shape: own transaction, BeforeCommit, NotifyArrival.
	body := "letter " + sealedMarker
	in := sealedOriginal(e, "file-sealed", body)
	in.NotifyArrival = true
	ran := false
	in.BeforeCommit = func(context.Context) error {
		ran = true
		checkImports("before commit")
		return nil
	}
	got, err := e.svc.ImportPortableOriginal(ctx, e.staff, in, strings.NewReader(body))
	if err != nil || !ran {
		t.Fatalf("import: %v ran=%t", err, ran)
	}
	checkImports("after commit")
	v := *got.File.CurrentVersionID
	if e.sealedRows(string(v)) != 1 {
		t.Fatal("the location does not record the object as sealed")
	}
	if readVersion(t, e, e.staff, got.File.ID, v) != body {
		t.Fatal("the sealed original does not read back through the file path")
	}
	again, err := e.svc.ImportPortableOriginal(ctx, e.staff, in, strings.NewReader(body))
	if err != nil || !again.Repeated || again.File.ID != got.File.ID {
		t.Fatalf("replay of a sealed original: %+v %v", again, err)
	}
	before = e.rawObjects()

	// Definite rollback: the callback fails, nothing commits, the object goes.
	refused := sealedOriginal(e, "file-refused", "refused "+sealedMarker)
	refused.NotifyArrival = true
	refused.BeforeCommit = func(context.Context) error {
		checkImports("before a refused commit")
		return errors.New("synthetic: refused")
	}
	if _, err := e.svc.ImportPortableOriginal(ctx, e.staff, refused, strings.NewReader("refused "+sealedMarker)); err == nil {
		t.Fatal("a refused callback committed")
	}
	if after := e.rawObjects(); len(after) != len(before) {
		t.Fatalf("a rollback left %d objects (was %d)", len(after), len(before))
	}

	// Unknown outcome: COMMIT landed, its reply and the lookup were lost. The
	// object stays, sealed; a retry replays it through the sealed location.
	unknown := sealedOriginal(e, "file-unknown", "unknown "+sealedMarker)
	unknown.NotifyArrival = true
	unknown.BeforeCommit = func(context.Context) error { return nil }
	lost := false
	commitReplyFault = func(err error) error {
		if err == nil && !lost {
			lost = true
			return errors.New("synthetic: the commit reply was lost")
		}
		return err
	}
	reconcileFault = func() error { return errors.New("synthetic: the lookup failed") }
	t.Cleanup(func() { commitReplyFault, reconcileFault = nil, nil })
	_, err = e.svc.ImportPortableOriginal(ctx, e.staff, unknown, strings.NewReader("unknown "+sealedMarker))
	commitReplyFault, reconcileFault = nil, nil
	if !lost || !errors.Is(err, ErrCommitUnknown) {
		t.Fatalf("unknown outcome: lost=%t %v", lost, err)
	}
	checkImports("after an unknown outcome")
	if after := e.rawObjects(); len(after) != len(before)+1 {
		t.Fatalf("an unknown outcome kept %d objects (want %d)", len(after), len(before)+1)
	}
	retried, err := e.svc.ImportPortableOriginal(ctx, e.staff, unknown, strings.NewReader("unknown "+sealedMarker))
	if err != nil || !retried.Repeated {
		t.Fatalf("retry after an unknown outcome: %+v %v", retried, err)
	}
	if readVersion(t, e, e.staff, retried.File.ID, *retried.File.CurrentVersionID) != "unknown "+sealedMarker {
		t.Fatal("the retried original does not read back")
	}
}

// A portable history is sealed the same way, every version.
func TestPGPortableHistoryIsSealedWithEncryptionOff(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	no := false
	if _, err := e.svc.UpdateBackend(ctx, e.admin, e.local.ID, BackendWrite{Encryption: &no}); err != nil {
		t.Fatal(err)
	}
	before := e.rawObjects()
	bodies := map[string]string{"h-v1": "first " + sealedMarker, "h-v2": "second " + sealedMarker}
	archive := sha256.Sum256([]byte("archive-history"))
	in := PortableHistory{
		Name: "history.txt", MatterID: e.open, InstallationID: "install-sealed", SourceSystem: "synthetic",
		DatasetID: "dataset-sealed", SourceFileID: "file-history", ArchiveSHA256: hex.EncodeToString(archive[:]),
	}
	for i, id := range []string{"h-v1", "h-v2"} {
		sum := sha256.Sum256([]byte(bodies[id]))
		in.Versions = append(in.Versions, PortableHistoryVersion{
			MediaType: "text/plain", Size: int64(len(bodies[id])), SHA256: hex.EncodeToString(sum[:]),
			SourceVersionID: id, SourceVersionNumber: int64(i + 1),
		})
	}
	open := func(id string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(bodies[id])), nil }
	got, err := e.svc.ImportPortableHistory(ctx, e.staff, in, open)
	if err != nil {
		t.Fatal(err)
	}
	e.assertNoPlaintext(before, "", "history")
	for _, v := range got.Versions {
		if e.sealedRows(string(v.VersionID)) != 1 {
			t.Fatalf("version %s is not recorded as sealed", v.VersionID)
		}
		if readVersion(t, e, e.staff, got.File.ID, v.VersionID) != bodies[v.SourceVersionID] {
			t.Fatalf("version %s does not read back", v.VersionID)
		}
	}
}
