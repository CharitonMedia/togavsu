package supervisor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
)

func syntheticFieldKey() []byte { return bytes.Repeat([]byte{0x5a}, 32) }

// TestArchiveCarriesFieldKeySealedWithPassphrase: the field key travels in the
// archive, so a restore on another computer can open what it sealed, and it is never
// in plain form: not in the archive bytes, not in the decrypted tar the restore
// extracts, only in memory once the passphrase opens it.
func TestArchiveCarriesFieldKeySealedWithPassphrase(t *testing.T) {
	store := testStore(t)
	key := syntheticFieldKey()
	store.FieldKey = func(context.Context) ([]byte, error) { return key, nil }
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if !meta.FieldKey {
		t.Fatalf("meta = %+v, want field_key", meta)
	}
	forms := [][]byte{key, []byte(base64.StdEncoding.EncodeToString(key)), []byte(hex.EncodeToString(key))}
	archive, err := os.ReadFile(filepath.Join(store.Dir, meta.ID+".tgbk"))
	if err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer
	rc, _, err := store.Open(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := Decrypt(&plain, rc, store.Passphrase); err != nil {
		t.Fatal(err)
	}
	rc.Close()
	for _, f := range forms {
		if bytes.Contains(archive, f) || bytes.Contains(plain.Bytes(), f) {
			t.Fatal("the field key is in the backup in plain form")
		}
	}
	if !bytes.Contains(plain.Bytes(), []byte(`"field_key"`)) {
		t.Fatal("the manifest has no sealed field key")
	}
	err = store.Restore(context.Background(), meta.ID, "", func(_ context.Context, payload RestorePayload) error {
		if !bytes.Equal(payload.FieldKey, key) {
			t.Fatalf("restored field key %x", payload.FieldKey)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Restore(context.Background(), meta.ID, "wrong-passphrase", func(context.Context, RestorePayload) error {
		t.Fatal("a wrong passphrase reached apply")
		return nil
	}); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong passphrase: %v", err)
	}
}

// TestArchiveWithoutFieldKeyStillRestores: an archive from an older supervisor, or
// one with no installation key, has no field_key and restores as before.
func TestArchiveWithoutFieldKeyStillRestores(t *testing.T) {
	store := testStore(t)
	store.FieldKey = func(context.Context) ([]byte, error) { return nil, nil }
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if meta.FieldKey {
		t.Fatal("an archive with no key says it carries one")
	}
	err = store.Restore(context.Background(), meta.ID, "", func(_ context.Context, payload RestorePayload) error {
		if payload.FieldKey != nil || payload.Manifest.FieldKey != nil {
			t.Fatal("restored a field key that was never written")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFieldKeyReadFailureFailsBackup(t *testing.T) {
	store := testStore(t)
	store.FieldKey = func(context.Context) ([]byte, error) { return nil, fieldkey.ErrForeign }
	if _, err := store.Create(context.Background(), reasonManual); !errors.Is(err, fieldkey.ErrForeign) {
		t.Fatalf("got %v", err)
	}
	if list, err := store.List(); err != nil || len(list) != 0 {
		t.Fatalf("a failed backup left %v %v", list, err)
	}
}

func TestSealedFieldKeyOpensOnlyWithItsPassphraseAndArchive(t *testing.T) {
	key := syntheticFieldKey()
	m, err := sealFieldKey("synthetic-passphrase", "20260304T050607Z-0123456789abcdef", key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := openFieldKey("synthetic-passphrase", "20260304T050607Z-0123456789abcdef", m)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("open %x %v", got, err)
	}
	if _, err := openFieldKey("other-passphrase", "20260304T050607Z-0123456789abcdef", m); !errors.Is(err, ErrArchive) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if _, err := openFieldKey("synthetic-passphrase", "20260304T050607Z-fedcba9876543210", m); !errors.Is(err, ErrArchive) {
		t.Fatalf("moved to another archive: %v", err)
	}
	raw, _ := base64.StdEncoding.DecodeString(m.Sealed)
	raw[len(raw)-1] ^= 1
	bad := *m
	bad.Sealed = base64.StdEncoding.EncodeToString(raw)
	if _, err := openFieldKey("synthetic-passphrase", "20260304T050607Z-0123456789abcdef", &bad); !errors.Is(err, ErrArchive) {
		t.Fatalf("tampered: %v", err)
	}
	weak := *m
	weak.Iterations = 1
	if _, err := openFieldKey("synthetic-passphrase", "20260304T050607Z-0123456789abcdef", &weak); !errors.Is(err, ErrArchive) {
		t.Fatalf("weak iterations: %v", err)
	}
}

// TestRestoreRecordListsSecretsToReenter: when the restore finds secrets sealed with
// a key the archive did not carry, the completed record names them, the admin is
// mailed, and the record keeps the list after it comes back from the ledger.
func TestRestoreRecordListsSecretsToReenter(t *testing.T) {
	store := testStore(t)
	dir := t.TempDir()
	var order []string
	reenter := []string{"Setting: Mail Password (mail.smtp_password)", "Storage backend connection settings: Office NAS"}
	ops := &Operations{
		Store:      store,
		Gate:       &Gate{},
		Now:        store.Now,
		Journal:    OpenJournal(filepath.Join(dir, "journal.jsonl")),
		Ledger:     OpenLedger(filepath.Join(dir, "ledger.jsonl")),
		Outbox:     OpenOutbox(filepath.Join(dir, "outbox.jsonl")),
		Passphrase: func() (string, error) { return store.Passphrase, nil },
		ApplyRestore: func(ctx context.Context, payload RestorePayload) error {
			if err := reportFieldKey(ctx, reenter); err != nil {
				return err
			}
			// The list is saved with the swap's commit, as swapDatabase records it.
			return recordSwapCommitted(ctx, "origdb", "freshdb", "replaceddb")
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "completed" || strings.Join(rec.Reenter, "|") != strings.Join(reenter, "|") {
		t.Fatalf("record %+v", rec)
	}
	notices, err := ops.Outbox.List()
	if err != nil {
		t.Fatal(err)
	}
	mailed := false
	for _, n := range notices {
		if strings.Contains(n.Body, "Office NAS") && strings.Contains(n.Body, "mail.smtp_password") {
			mailed = true
		}
	}
	if !mailed {
		t.Fatalf("no notice lists the secrets: %+v", notices)
	}
	ops.jobs = nil
	got, ok, err := ops.LookupRestore(rec.ID)
	if err != nil || !ok || strings.Join(got.Reenter, "|") != strings.Join(reenter, "|") {
		t.Fatalf("ledger record %+v %v %v", got, ok, err)
	}
}

// TestFailedRestoreDropsReenterList: a restore that fails before the swap leaves the
// old database live, so nothing has to be entered again.
func TestFailedRestoreDropsReenterList(t *testing.T) {
	store := testStore(t)
	dir := t.TempDir()
	var order []string
	ops := &Operations{
		Store:      store,
		Gate:       &Gate{},
		Now:        store.Now,
		Journal:    OpenJournal(filepath.Join(dir, "journal.jsonl")),
		Ledger:     OpenLedger(filepath.Join(dir, "ledger.jsonl")),
		Passphrase: func() (string, error) { return store.Passphrase, nil },
		ApplyRestore: func(ctx context.Context, payload RestorePayload) error {
			if err := reportFieldKey(ctx, []string{"Setting: Mail Password (mail.smtp_password)"}); err != nil {
				return err
			}
			return errors.New("synthetic swap failure")
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := ops.Restore(context.Background(), meta.ID)
	if rec.Status != "failed" || len(rec.Reenter) != 0 {
		t.Fatalf("record %+v", rec)
	}
}

// TestRollbackUnjournaledDropsReenterList: the rename rolled back, so the previous
// database stays live and nothing has to be entered again, even though the loaded
// copy's report listed secrets before the swap.
func TestRollbackUnjournaledDropsReenterList(t *testing.T) {
	store := testStore(t)
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	dir := t.TempDir()
	bin := filepath.Join(dir, "psql")
	script := `#!/bin/sh
cmd=
prev=
for arg in "$@"; do
  if [ "$prev" = "--command" ]; then cmd=$arg; fi
  prev=$arg
done
case "$cmd" in
  BEGIN*) echo refused >&2; exit 1 ;;
  *system_identifier*) echo 100 ;;
  *oid::text*) echo 10 ;;
  *togavsu_fence_op*) echo cancelled ;;
  "SELECT datname"*) printf 'origdb\nfreshdb\n' ;;
esac
exit 0
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	box := OpenOutbox(filepath.Join(dir, "outbox"))
	ops := &Operations{
		Store: store, Gate: &Gate{}, Now: store.Now,
		Journal:    OpenJournal(filepath.Join(dir, "restore-journal.jsonl")),
		Ledger:     OpenLedger(filepath.Join(dir, "ledger.jsonl")),
		Outbox:     box,
		Passphrase: func() (string, error) { return store.Passphrase, nil },
		Runtime:    &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	ops.Journal.failPhase = phaseRolledBack
	ops.Journal.failRemaining = 1
	ops.ApplyRestore = func(ctx context.Context, _ RestorePayload) error {
		if err := reportFieldKey(ctx, []string{"Setting: mail.smtp_password"}); err != nil {
			return err
		}
		return swapDatabase(ctx, bin, "postgres://example/postgres", "origdb", "freshdb", "abcd")
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if !errors.Is(err, errRollbackUnjournaled) || rec.Recovery != "rollback_unjournaled" || len(rec.Reenter) != 0 {
		t.Fatalf("%+v %v", rec, err)
	}
	if got, ok, jerr := ops.Journal.Latest(rec.ID); jerr != nil || !ok || len(got.Record.Reenter) != 0 {
		t.Fatalf("journal keeps %+v %v", got.Record, jerr)
	}
	ops.jobs = nil
	if got, ok, lerr := ops.LookupRestore(rec.ID); lerr != nil || !ok || len(got.Reenter) != 0 {
		t.Fatalf("ledger record %+v %v %v", got, ok, lerr)
	}
	if notes := noticeBody(t, box); strings.Contains(notes, "enter these secrets again") || strings.Contains(notes, "mail.smtp_password") {
		t.Fatalf("notice %q", notes)
	}
}
