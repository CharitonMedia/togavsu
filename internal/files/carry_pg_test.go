package files

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// TestPGCarryObjectsCheckAndPutBack is the files side of a carry-over: a version saved
// after the backup point has no row on the restored database yet, so the supervisor
// names it with its storage, size and SHA-256. The core reports whether its bytes are
// there, and writes them back from a backup's copy, checked, where the row will point,
// without ever replacing another object's bytes.
func TestPGCarryObjectsCheckAndPutBack(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	files := seedFiles(t, e, 1)
	body := []byte("a version staff saved after the backup")
	obj := CarryObject{ObjectID: id(t), Kind: "version", BackendID: e.local.ID, Size: int64(len(body)), SHA256: shaHex(body)}
	obj.Key = string(obj.ObjectID)
	state := func(o CarryObject, full bool) string {
		t.Helper()
		got, err := e.svc.CheckCarryObjects(ctx, e.admin, []CarryObject{o}, full)
		if err != nil || len(got) != 1 {
			t.Fatalf("check = %v %v", got, err)
		}
		return got[0].State
	}
	if _, err := e.svc.CheckCarryObjects(ctx, e.staff, []CarryObject{obj}, false); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("staff check = %v", err)
	}
	if s := state(obj, false); s != CarryObjectMissing {
		t.Fatalf("quick check of missing bytes = %s", s)
	}
	// Bytes that aren't the object's are refused and nothing is left behind.
	if err := e.svc.PutCarryObject(ctx, e.admin, obj, strings.NewReader(strings.Repeat("x", len(body)))); !errors.Is(err, storage.ErrIntegrity) {
		t.Fatalf("put of other bytes = %v", err)
	}
	if s := state(obj, true); s != CarryObjectMissing {
		t.Fatalf("after a refused put = %s", s)
	}
	if err := e.svc.PutCarryObject(ctx, e.admin, obj, bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if s, q := state(obj, true), state(obj, false); s != CarryObjectOK || q != CarryObjectOK {
		t.Fatalf("after the put: full %s quick %s", s, q)
	}
	// A second put of bytes that read back whole leaves them alone.
	if err := e.svc.PutCarryObject(ctx, e.admin, obj, bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}

	// Sealed: the location the version comes back with says how its bytes are kept.
	sealed := obj
	sealed.ObjectID = id(t)
	sealed.Key = string(sealed.ObjectID)
	sealed.Location = &CarryLocation{BackendID: e.local.ID, Key: sealed.Key, Sealed: true}
	if err := e.svc.PutCarryObject(ctx, e.admin, sealed, bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if s := state(sealed, true); s != CarryObjectOK {
		t.Fatalf("sealed full check = %s", s)
	}
	plain := sealed
	plain.Location = &CarryLocation{BackendID: e.local.ID, Key: sealed.Key}
	if s := state(plain, true); s != CarryObjectDamaged {
		t.Fatalf("sealed bytes read as plain = %s", s)
	}

	// Never another object's bytes: an object the database lists, or a key a row names.
	known := obj
	known.ObjectID, known.Key = files[0].version, string(files[0].version)
	if err := e.svc.PutCarryObject(ctx, e.admin, known, bytes.NewReader(body)); !isCode(err, domain.CodeConflict) {
		t.Fatalf("put over a listed object = %v", err)
	}
	taken := obj
	taken.ObjectID = id(t)
	taken.Key = string(files[0].version)
	if err := e.svc.PutCarryObject(ctx, e.admin, taken, bytes.NewReader(body)); !isCode(err, domain.CodeConflict) {
		t.Fatalf("put over another object's key = %v", err)
	}
	if got, err := e.svc.OpenVersion(ctx, e.attorney, files[0].file.ID, files[0].version, false); err != nil {
		t.Fatalf("the listed version no longer opens: %v", err)
	} else {
		_ = got.Close()
	}

	// A storage the database doesn't have.
	gone := obj
	gone.BackendID = id(t)
	if s := state(gone, false); s != CarryObjectNoStorage {
		t.Fatalf("unknown storage = %s", s)
	}
}
