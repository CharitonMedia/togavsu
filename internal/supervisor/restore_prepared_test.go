package supervisor

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeCorePrepared is the prepared transactions of a core database, for clearPrepared.
type fakeCorePrepared struct {
	gids       []string
	rolledBack []string
	// failRollback makes the rollback of each named gid fail; gone also takes it off
	// the list, as if it had ended by itself.
	failRollback map[string]bool
	gone         bool
}

func (f *fakeCorePrepared) list(context.Context) ([]string, error) {
	return slices.Clone(f.gids), nil
}

func (f *fakeCorePrepared) rollback(_ context.Context, gid string) error {
	if f.failRollback[gid] {
		if f.gone {
			f.gids = slices.DeleteFunc(f.gids, func(g string) bool { return g == gid })
		}
		return errors.New("prepared transaction does not exist")
	}
	f.rolledBack = append(f.rolledBack, gid)
	f.gids = slices.DeleteFunc(f.gids, func(g string) bool { return g == gid })
	return nil
}

func TestClearPreparedRollsBackTogavsuTransactions(t *testing.T) {
	f := &fakeCorePrepared{gids: []string{"togavsu-2pc.mig.n1.core.0001.mod_a", "togavsu-2pc.mig.n1.module.0001.mod_a", "togavsu-carry-job-1-1"}}
	if err := clearPrepared(t.Context(), f.list, f.rollback); err != nil {
		t.Fatal(err)
	}
	if len(f.gids) != 0 || len(f.rolledBack) != 3 {
		t.Fatalf("left %v rolled back %v", f.gids, f.rolledBack)
	}
	// Nothing prepared is nothing to do.
	if err := clearPrepared(t.Context(), f.list, f.rollback); err != nil || len(f.rolledBack) != 3 {
		t.Fatalf("%v %v", err, f.rolledBack)
	}
}

// Another prepared transaction stops the restore before any is rolled back: a name that
// only looks like Togavsu's is not one.
func TestClearPreparedRefusesForeignTransactions(t *testing.T) {
	for _, foreign := range []string{"billing-xa-7", "togavsu-2pc", "togavsu-carry", "xtogavsu-2pc.mig"} {
		f := &fakeCorePrepared{gids: []string{"togavsu-2pc.mig.n1.core.0001.mod_a", foreign}}
		err := clearPrepared(t.Context(), f.list, f.rollback)
		if !errors.Is(err, ErrForeignPrepared) || len(f.rolledBack) != 0 || len(f.gids) != 2 {
			t.Fatalf("%s: %v rolled back %v", foreign, err, f.rolledBack)
		}
	}
	if !strings.Contains(ErrForeignPrepared.Error(), "prepared transaction Togavsu didn't start") {
		t.Fatalf("message %q", ErrForeignPrepared)
	}
}

// A transaction that ended by itself after the list was read is no error; one that is
// still there after a failed rollback is.
func TestClearPreparedRollbackFailure(t *testing.T) {
	gid := "togavsu-carry-job-1-1"
	f := &fakeCorePrepared{gids: []string{gid}, failRollback: map[string]bool{gid: true}, gone: true}
	if err := clearPrepared(t.Context(), f.list, f.rollback); err != nil {
		t.Fatal(err)
	}
	f = &fakeCorePrepared{gids: []string{gid}, failRollback: map[string]bool{gid: true}}
	if err := clearPrepared(t.Context(), f.list, f.rollback); err == nil || !strings.Contains(err.Error(), gid) {
		t.Fatalf("err = %v", err)
	}
}

// preparedOps is a restore whose ClearPrepared and safety backup each note their turn
// in order, as the runtime notes its stops and starts.
func preparedOps(t *testing.T, clear func(context.Context) error) (*Operations, *[]string, *int, BackupMeta) {
	t.Helper()
	store := testStore(t)
	var order []string
	applied := 0
	ops := &Operations{
		Store:      store,
		Gate:       &Gate{},
		Now:        store.Now,
		Passphrase: func() (string, error) { return store.Passphrase, nil },
		ApplyDump: func(_ context.Context, r io.Reader) error {
			applied++
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1", Name: "togavsu-core-abc", Image: "img"}}},
		Outbox:  OpenOutbox(filepath.Join(store.Dir, "outbox.jsonl")),
	}
	meta, err := store.Create(t.Context(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	dump := store.Dump
	store.Dump = func(ctx context.Context, w io.Writer) error {
		order = append(order, "dump")
		return dump(ctx, w)
	}
	ops.ClearPrepared = func(ctx context.Context) error {
		order = append(order, "clear-prepared")
		return clear(ctx)
	}
	return ops, &order, &applied, meta
}

func TestRestoreClearsPreparedBeforeSafetyBackup(t *testing.T) {
	ops, order, applied, meta := preparedOps(t, func(context.Context) error { return nil })
	rec, err := ops.Restore(t.Context(), meta.ID)
	if err != nil || rec.Status != "completed" || *applied != 1 {
		t.Fatalf("%+v %v applied %d", rec, err, *applied)
	}
	stop, clear, dump := slices.Index(*order, "stop:core-1"), slices.Index(*order, "clear-prepared"), slices.Index(*order, "dump")
	if stop < 0 || clear < stop || dump < clear {
		t.Fatalf("order %v", *order)
	}
}

// A prepared transaction Togavsu didn't start fails the restore with nothing changed: no
// safety backup, nothing applied, and the core runs again.
func TestRestoreFailsOnForeignPrepared(t *testing.T) {
	ops, order, applied, meta := preparedOps(t, func(context.Context) error { return ErrForeignPrepared })
	rec, err := ops.Restore(t.Context(), meta.ID)
	if !errors.Is(err, ErrForeignPrepared) || rec.Status != "failed" || *applied != 0 {
		t.Fatalf("%+v %v applied %d", rec, err, *applied)
	}
	if slices.Contains(*order, "dump") || !containsStep(*order, "restart:core-1") {
		t.Fatalf("order %v", *order)
	}
	if rec.Error != "foreign_prepared_transaction" {
		t.Fatalf("error %q", rec.Error)
	}
	notes, err := ops.Outbox.List()
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0].Body, "prepared transaction Togavsu didn't start") {
		t.Fatalf("notes %+v %v", notes, err)
	}
}
