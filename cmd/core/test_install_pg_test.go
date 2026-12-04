package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// Run separate command clients against one serving core, as docker compose exec
// does. Reads on that same core must see the newly loaded practice records.
func TestTestInstallCommandsOnPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.NewDatabase(t, "cli", "cmd/core/"+t.Name())
	role := testkit.AppRole(t, dsn)
	if _, err := core.MigrateSealed(ctx, role, dsn); err != nil {
		t.Fatal(err)
	}
	secret := "synthetic-supervisor-secret"
	supervisor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"hold":false}`)
	}))
	defer supervisor.Close()
	cfg := core.Config{SupervisorURL: supervisor.URL, SupervisorSecret: secret, DatabaseURL: role, Key: bytes.Repeat([]byte{7}, 32), Domain: "fictional.example.test", DataDir: t.TempDir(), SetupLog: io.Discard, NoBackground: true, MailEvery: -1, RequireSealed: true, BackupPassphraseFile: filepath.Join(t.TempDir(), "backup_passphrase")}
	app, err := core.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	open := func(context.Context) (testInstallApp, error) {
		return newLocalTestClient(server.URL, secret), nil
	}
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
	viewer := testkit.NewClient(t, server.URL)
	viewer.Must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]any{"email": "admin@example.test"})
	initial := viewer.Must(http.StatusOK, "GET", "/api/v1/matters", nil)
	if len(initial.JSON["data"].([]any)) != 0 {
		t.Fatal("expected empty practice cache")
	}
	run("setup-test-install", setupArgs(), 1)
	if !strings.Contains(errout.String(), "already complete") {
		t.Fatal(errout.String())
	}
	run("load-sample-firm", nil, 0)
	if !strings.Contains(out.String(), "8 users, 8 clients, 10 matters") {
		t.Fatal(out.String())
	}
	loaded := viewer.Must(http.StatusOK, "GET", "/api/v1/matters", nil)
	if len(loaded.JSON["data"].([]any)) != 10 {
		t.Fatal("running core did not see loaded matters", loaded.Body)
	}
	run("load-sample-firm", nil, 1)
	if !strings.Contains(errout.String(), "already loaded") {
		t.Fatal(errout.String())
	}
}
