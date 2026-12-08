package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"os/exec"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestRestoreOnAnotherInstallKeepsSealedSecrets moves a firm to a new computer the way
// the install guide says: back up on A, install B (its own field key), restore A's
// backup on B. The SMTP password and an AI key were sealed with A's key and must still
// open on B.
func TestRestoreOnAnotherInstallKeepsSealedSecrets(t *testing.T) {
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Skip("psql is not on PATH")
	}
	pgDump, err := exec.LookPath("pg_dump")
	if err != nil {
		t.Skip("pg_dump is not on PATH")
	}
	ctx := context.Background()
	admin := testkit.AdminURL(t)
	srcDSN := testkit.NewDatabase(t, "fkr", "src/"+t.Name())
	dstDSN := testkit.NewDatabase(t, "fkr", "dst/"+t.Name())
	keyA := bytes.Repeat([]byte{0xa1}, 32)
	keyB := bytes.Repeat([]byte{0xb2}, 32)
	open := func(dsn string, key []byte) *App {
		t.Helper()
		app, err := Open(ctx, Config{DatabaseURL: dsn, Key: key, Domain: "firm.example",
			SetupLog: testkit.SetupLog(t), DataDir: t.TempDir(), NoBackground: true, MailEvery: -1})
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	secrets := map[string]string{
		"mail.smtp_password": "synthetic-smtp-password",
		"ai.openai_api_key":  "synthetic-openai-key",
	}
	src := open(srcDSN, keyA)
	adminP := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceService}
	for k, v := range secrets {
		if _, err := src.Settings.Set(ctx, k, v, adminP); err != nil {
			t.Fatal(err)
		}
	}
	src.Close()

	const pass = "synthetic-backup-passphrase"
	store := &supervisor.Store{Dir: t.TempDir(), Passphrase: pass, Dump: supervisor.DumpCommand(pgDump, srcDSN),
		FieldKey: supervisor.DatabaseFieldKey(psql, srcDSN, keyA)}
	meta, err := store.Create(ctx, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if !meta.FieldKey {
		t.Fatal("the archive does not carry the field key")
	}

	// Computer B: a fresh install with its own key, then the restore.
	open(dstDSN, keyB).Close()
	reported := false
	err = store.Restore(ctx, meta.ID, pass, func(ctx context.Context, payload supervisor.RestorePayload) error {
		ctx = supervisor.WithFieldKeyReport(ctx, func(reenter []string) error {
			reported = true
			if len(reenter) != 0 {
				t.Errorf("a restore that carries the field key asked to re-enter %v", reenter)
			}
			return nil
		})
		return supervisor.ApplyProductRestore(ctx, psql, admin, dstDSN, keyB, payload)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reported {
		t.Fatal("the restore did not report on the field key")
	}
	restored := open(dstDSN, keyB)
	for k, want := range secrets {
		got, err := restored.Settings.Get(ctx, k)
		if err != nil {
			t.Fatalf("%s does not open on the new computer: %v", k, err)
		}
		if got != want {
			t.Fatalf("%s = %q on the new computer, want %q", k, got, want)
		}
	}
	// The database holds the firm's key only sealed with B's installation key.
	var wrapped string
	if err := restored.Pool.QueryRowContext(ctx, `SELECT wrapped FROM core_field_key WHERE singleton = 1`).Scan(&wrapped); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wrapped, base64.StdEncoding.EncodeToString(keyA)) {
		t.Fatal("core_field_key holds the field key in plain form")
	}
	// A secret set after the move is sealed with the firm's key, so the next backup
	// from B carries that same key and restores anywhere.
	if _, err := restored.Settings.Set(ctx, "ai.anthropic_api_key", "synthetic-anthropic-key", adminP); err != nil {
		t.Fatal(err)
	}
	restored.Close()
	fromB, err := supervisor.DatabaseFieldKey(psql, dstDSN, keyB)(ctx)
	if err != nil || !bytes.Equal(fromB, keyA) {
		t.Fatalf("the next backup on B would carry key %x (%v), want the firm's", fromB, err)
	}
	// Without B's installation key the database alone opens nothing.
	if _, err := Open(ctx, Config{DatabaseURL: dstDSN, Key: bytes.Repeat([]byte{0xc3}, 32), Domain: "firm.example",
		SetupLog: testkit.SetupLog(t), DataDir: t.TempDir(), NoBackground: true, MailEvery: -1}); err == nil {
		t.Fatal("a core with another installation key opened the restored database")
	}
}

// TestRestoreOfKeylessArchiveNamesSecretsToReenter: an archive from an older
// supervisor has no field key. Restored on the computer that made it, nothing is
// lost and nothing is reported. Restored on another computer, the restore still
// completes and names each secret the admin must enter again.
func TestRestoreOfKeylessArchiveNamesSecretsToReenter(t *testing.T) {
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Skip("psql is not on PATH")
	}
	pgDump, err := exec.LookPath("pg_dump")
	if err != nil {
		t.Skip("pg_dump is not on PATH")
	}
	ctx := context.Background()
	admin := testkit.AdminURL(t)
	srcDSN := testkit.NewDatabase(t, "fkr", "src/"+t.Name())
	dstDSN := testkit.NewDatabase(t, "fkr", "dst/"+t.Name())
	keyA := bytes.Repeat([]byte{0xa4}, 32)
	keyB := bytes.Repeat([]byte{0xb5}, 32)
	open := func(dsn string, key []byte) *App {
		t.Helper()
		app, err := Open(ctx, Config{DatabaseURL: dsn, Key: key, Domain: "firm.example",
			SetupLog: testkit.SetupLog(t), DataDir: t.TempDir(), NoBackground: true, MailEvery: -1})
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	src := open(srcDSN, keyA)
	adminP := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceService}
	for k, v := range map[string]string{"mail.smtp_password": "synthetic-smtp-password", "ai.openai_api_key": "synthetic-openai-key"} {
		if _, err := src.Settings.Set(ctx, k, v, adminP); err != nil {
			t.Fatal(err)
		}
	}
	src.Close()
	const pass = "synthetic-backup-passphrase"
	store := &supervisor.Store{Dir: t.TempDir(), Passphrase: pass, Dump: supervisor.DumpCommand(pgDump, srcDSN)}
	meta, err := store.Create(ctx, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if meta.FieldKey {
		t.Fatal("this archive should have no field key")
	}
	restore := func(dsn string, installed []byte) []string {
		t.Helper()
		var reenter []string
		err := store.Restore(ctx, meta.ID, pass, func(ctx context.Context, payload supervisor.RestorePayload) error {
			ctx = supervisor.WithFieldKeyReport(ctx, func(r []string) error { reenter = r; return nil })
			return supervisor.ApplyProductRestore(ctx, psql, admin, dsn, installed, payload)
		})
		if err != nil {
			t.Fatal(err)
		}
		return reenter
	}
	if got := restore(srcDSN, keyA); len(got) != 0 {
		t.Fatalf("restoring on the same computer asked to re-enter %v", got)
	}
	open(dstDSN, keyB).Close()
	got := restore(dstDSN, keyB)
	joined := strings.Join(got, "\n")
	t.Logf("re-enter list: %q", got)
	for _, want := range []string{"Setting: mail.smtp_password", "Setting: ai.openai_api_key"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("re-enter list %q lacks %q", joined, want)
		}
	}
	// The restore API shows each setting with its label.
	shown := strings.Join(restoreJSON(supRestore{ID: "r", Reenter: got}, "")["reenter"].([]string), "\n")
	for _, want := range []string{"Setting: Mail password (mail.smtp_password)", "Setting: OpenAI API key (ai.openai_api_key)"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("restore API list %q lacks %q", shown, want)
		}
	}
	restored := open(dstDSN, keyB)
	defer restored.Close()
	if _, err := restored.Settings.Get(ctx, "mail.smtp_password"); err == nil {
		t.Fatal("a secret sealed with the missing key opened")
	}
}
