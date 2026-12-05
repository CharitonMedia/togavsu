package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestSetupCodeCommand(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.NewDatabase(t, "sc", "cmd/core/"+t.Name())
	app, err := core.Open(ctx, core.Config{DatabaseURL: dsn, Key: bytes.Repeat([]byte{7}, 32), Domain: "firm.example",
		SetupLog: testkit.SetupLog(t), DataDir: t.TempDir(), NoBackground: true, MailEvery: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	old := testkit.SetupCode(t)
	syntheticEnv(t)
	t.Setenv("TOGAVSU_DATABASE_URL", dsn)
	t.Setenv("TOGAVSU_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	var out, errs bytes.Buffer
	if exit := setupCode(ctx, &out, &errs); exit != 0 || errs.Len() != 0 {
		t.Fatalf("setup-code exit %d stderr %s", exit, errs.String())
	}
	line := out.String()
	if !strings.HasPrefix(line, "TOGAVSU SETUP CODE: ") || strings.Count(line, "\n") != 1 || strings.Contains(line, old) {
		t.Fatal("command must print only the fresh code line")
	}
	// A second invocation invalidates the first; the database stores a digest for validation.
	var firstHash, nextHash []byte
	if err := app.Pool.QueryRow(`SELECT code_hash FROM core_setup_code`).Scan(&firstHash); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if exit := setupCode(ctx, &out, &errs); exit != 0 {
		t.Fatalf("second setup-code exit %d", exit)
	}
	if err := app.Pool.QueryRow(`SELECT code_hash FROM core_setup_code`).Scan(&nextHash); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(firstHash, nextHash) || len(nextHash) != 32 {
		t.Fatal("command did not replace the stored hash")
	}

	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	current := strings.TrimSuffix(strings.TrimPrefix(out.String(), "TOGAVSU SETUP CODE: "), "\n")
	testkit.NewClient(t, srv.URL).Must(http.StatusCreated, "POST", "/api/v1/setup", map[string]string{
		"setup_code": current, "firm_name": "Synthetic Firm", "time_zone": "UTC", "admin_name": "Synthetic Admin",
		"admin_email": "synthetic@example.test", "password": testkit.AdminPassword, "backup_passphrase": "synthetic-backup-passphrase",
	})
	out.Reset()
	if exit := setupCode(ctx, &out, &errs); exit != 1 || out.Len() != 0 || !strings.Contains(errs.String(), "Setup is already complete.") {
		t.Fatalf("completed setup-code exit %d stdout %q stderr %q", exit, out.String(), errs.String())
	}
	// An upgrade leaves the identity.Setup records above but adds an unmarked
	// singleton. The command must recognize that legacy state without a core restart.
	if _, err := app.Pool.Exec(`UPDATE core_setup_code SET complete = 0, code_hash = NULL, failures = 0`); err != nil {
		t.Fatal(err)
	}
	errs.Reset()
	if exit := setupCode(ctx, &out, &errs); exit != 1 || out.Len() != 0 || errs.String() != "already_set_up: Setup is already complete.\n" {
		t.Fatalf("legacy setup-code exit %d stdout %q stderr %q", exit, out.String(), errs.String())
	}
	var complete int
	var hash []byte
	if err := app.Pool.QueryRow(`SELECT complete, code_hash FROM core_setup_code WHERE singleton = 1`).Scan(&complete, &hash); err != nil {
		t.Fatal(err)
	}
	if complete != 1 || hash != nil {
		t.Fatal("legacy setup-code did not persist completion without a hash")
	}
}
