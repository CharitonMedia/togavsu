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

// A restore must refuse every unresolved prepared transaction, including
// unknown names and transactions belonging to another coordinator.
func TestClearPreparedRefusesUnresolved(t *testing.T) {
	gids := []string{"togavsu-2pc.mig.n1.core.0001.mod_a", "togavsu-carry-job-1-1", "mod_billing-xa-7"}
	for _, gid := range gids {
		err := clearPrepared(t.Context(), func(context.Context) ([]string, error) {
			return []string{gid}, nil
		})
		if err == nil || !strings.Contains(err.Error(), gid) {
			t.Fatalf("unresolved %s not refused: %v", gid, err)
		}
	}
	if err := clearPrepared(t.Context(), func(context.Context) ([]string, error) {
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClearPreparedListFailure(t *testing.T) {
	stuck := errors.New("catalog unavailable")
	if err := clearPrepared(t.Context(), func(context.Context) ([]string, error) {
		return nil, stuck
	}); !errors.Is(err, stuck) {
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

// An unresolved prepared transaction fails the restore with nothing
// changed: no safety backup, nothing applied, and the core runs again.
func TestRestoreFailsWhenPreparedStays(t *testing.T) {
	stuck := errors.New(`unresolved prepared transaction "mod_billing-xa-7"`)
	ops, order, applied, meta := preparedOps(t, func(context.Context) error { return stuck })
	rec, err := ops.Restore(t.Context(), meta.ID)
	if !errors.Is(err, stuck) || rec.Status != "failed" || *applied != 0 {
		t.Fatalf("%+v %v applied %d", rec, err, *applied)
	}
	if slices.Contains(*order, "dump") || !containsStep(*order, "restart:core-1") {
		t.Fatalf("order %v", *order)
	}
	notes, err := ops.Outbox.List()
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0].Body, "mod_billing-xa-7") {
		t.Fatalf("notes %+v %v", notes, err)
	}
}
