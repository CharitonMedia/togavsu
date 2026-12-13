package bootstrap

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSetupDatabaseURLForDockerExec(t *testing.T) {
	t.Setenv("TOGAVSU_DATABASE_URL", "")
	dir := t.TempDir()
	t.Setenv("TOGAVSU_SECRETS_DIR", dir)
	if _, err := SetupDatabaseURL(); err == nil {
		t.Fatal("missing installed database address accepted")
	}
	path := filepath.Join(dir, "database_url")
	if err := os.WriteFile(path, []byte("postgres://synthetic@pga/installed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := SetupDatabaseURL(); err != nil || got != "postgres://synthetic@pga/installed" {
		t.Fatal("exec must read the installed address without the entrypoint environment", err)
	}
	t.Setenv("TOGAVSU_DATABASE_URL", "postgres://synthetic@pga/environment")
	if got, err := SetupDatabaseURL(); err != nil || got != "postgres://synthetic@pga/environment" {
		t.Fatal("explicit bootstrap address must take precedence", err)
	}
}
