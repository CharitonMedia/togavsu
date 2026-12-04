package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	dir := t.TempDir()
	for _, name := range []string{"TOGAVSU_DATABASE_URL", "TOGAVSU_ENCRYPTION_KEY", "TOGAVSU_DOMAIN", "TOGAVSU_SUPERVISOR_SECRET"} {
		t.Setenv(name, "")
	}
	t.Setenv("TOGAVSU_SECRETS_DIR", dir)
	for file, value := range map[string]string{"database_url": role, "field_key": base64.StdEncoding.EncodeToString(cfg.Key), "domain": cfg.Domain, "supervisor_token": secret} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	open := func(ctx context.Context) (testInstallApp, error) {
		app, err := openTestInstall(ctx)
		if err == nil {
			app.(*localTestClient).base = server.URL
		}
		return app, err
	}
	var link, linkErr bytes.Buffer
	if got := setupLink(ctx, &link, &linkErr); got != 0 {
		t.Fatal(got, linkErr.String())
	}
	address, err := url.Parse(strings.TrimSpace(link.String()))
	if err != nil || address.Scheme != "https" || address.Host != cfg.Domain || address.Path != "/setup" || address.Query().Get("code") == "" {
		t.Fatal("setup-link output", link.String(), err)
	}
	firstLink := link.String()
	link.Reset()
	if got := setupLink(ctx, &link, &linkErr); got != 0 || link.String() != firstLink {
		t.Fatal("setup-link must reuse current code", got, linkErr.String())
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
	link.Reset()
	if got := setupLink(ctx, &link, &linkErr); got != 1 || link.Len() != 0 || !strings.Contains(linkErr.String(), "already complete") {
		t.Fatal("finished setup-link", got, linkErr.String())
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
