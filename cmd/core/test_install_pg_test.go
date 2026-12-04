package main

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// Run the command handlers on successive core instances, as separate exec calls
// do, with the same sealed app-role database and persistent file directory.
func TestTestInstallCommandsOnPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.NewDatabase(t, "cli", "cmd/core/"+t.Name())
	role := testkit.AppRole(t, dsn)
	if _, err := core.MigrateSealed(ctx, role, dsn); err != nil {
		t.Fatal(err)
	}
	cfg := core.Config{DatabaseURL: role, Key: bytes.Repeat([]byte{7}, 32), Domain: "fictional.example.test", DataDir: t.TempDir(), SetupLog: io.Discard, NoBackground: true, MailEvery: -1, RequireSealed: true, BackupPassphraseFile: filepath.Join(t.TempDir(), "backup_passphrase")}
	open := func(ctx context.Context) (testInstallApp, error) { return core.Open(ctx, cfg) }
	var out, errout bytes.Buffer
	run := func(command string, args []string, want int) {
		t.Helper()
		out.Reset()
		errout.Reset()
		if status := testInstallCommand(ctx, command, args, &out, &errout, open); status != want {
			t.Fatal(command, status, out.String(), errout.String())
		}
	}
	run("load-sample-firm", nil, 1)
	if !strings.Contains(errout.String(), "requires a test install") {
		t.Fatal(errout.String())
	}
	run("setup-test-install", setupArgs(), 0)
	summary := out.String()
	app, err := core.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	pass, err := app.Settings.Get(ctx, "backups.passphrase")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(summary, pass) || strings.Contains(summary, "TOGAVSU SETUP CODE") {
		t.Fatal("setup output exposed a credential")
	}
	login, err := app.Identity.Login(ctx, "admin@example.test", "")
	if err != nil || login.SessionToken == "" {
		t.Fatal("email-only admin sign-in", err)
	}
	app.Close()
	run("setup-test-install", setupArgs(), 1)
	if !strings.Contains(errout.String(), "already complete") {
		t.Fatal(errout.String())
	}
	run("load-sample-firm", nil, 0)
	if !strings.Contains(out.String(), "8 users, 8 clients, 10 matters") {
		t.Fatal(out.String())
	}
	run("load-sample-firm", nil, 1)
	if !strings.Contains(errout.String(), "already loaded") {
		t.Fatal(errout.String())
	}
}
