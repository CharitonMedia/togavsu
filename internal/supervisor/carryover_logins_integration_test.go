//go:build integration

package supervisor

import (
	"bufio"
	"context"
	"io"
	neturl "net/url"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// carryRoleURL is the test database's URL signed in as role.
func carryRoleURL(t *testing.T, dbURL, role, password string) string {
	t.Helper()
	u, err := neturl.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = neturl.UserPassword(role, password)
	return u.String()
}

// A bring-back turns off the login of a module's role, which owns its schema, ends the
// module's open session, and turns the login back on after. The core's role keeps its
// login, even where it owns a schema, since the write logs in as it. A role that
// couldn't log in before (a disabled module) is never touched.
func TestCarryLoginsCutEndsModuleSessions(t *testing.T) {
	db, exec_ := carryGuardDB(t, "carry_test_logins", "carry_test_login_mod", "carry_test_login_off", "carry_test_login_app", "carry_test_login_none")
	exec_(`CREATE ROLE carry_test_login_mod LOGIN NOSUPERUSER PASSWORD 'carry-mod-pw';
CREATE SCHEMA mod_login AUTHORIZATION carry_test_login_mod;
CREATE ROLE carry_test_login_off NOLOGIN NOSUPERUSER;
CREATE SCHEMA mod_off AUTHORIZATION carry_test_login_off;
CREATE ROLE carry_test_login_app LOGIN NOSUPERUSER PASSWORD 'carry-app-pw';
CREATE SCHEMA app_login AUTHORIZATION carry_test_login_app;
CREATE ROLE carry_test_login_none LOGIN NOSUPERUSER PASSWORD 'carry-none-pw';`)
	db.App = "carry_test_login_app"
	ctx := context.Background()
	roles, err := db.LoginRoles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(roles, ",") != "carry_test_login_mod" {
		t.Fatalf("roles to cut %v", roles)
	}
	// A module session, open and idle, as a running module keeps one.
	modURL := carryRoleURL(t, db.URL, "carry_test_login_mod", "carry-mod-pw")
	cmd := exec.CommandContext(t.Context(), db.bin(), "-X", "-q", "--no-align", "--tuples-only", "--dbname", modURL)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdin, "SELECT 'carry-ready';\n"); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	if !lines.Scan() || strings.TrimSpace(lines.Text()) != "carry-ready" {
		t.Fatalf("module session didn't open: %q %v", lines.Text(), lines.Err())
	}
	sessions := "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND usename = 'carry_test_login_mod'"
	if got := carryQuery(t, db, sessions); strings.Join(got, "") != "1" {
		t.Fatalf("module sessions before the cut %v", got)
	}

	if err := db.CutLogins(ctx, roles); err != nil {
		t.Fatal(err)
	}
	logins := "SELECT rolname || ':' || rolcanlogin FROM pg_roles WHERE rolname LIKE 'carry_test_login_%' ORDER BY rolname"
	if got := carryQuery(t, db, logins); !slices.Equal(got, []string{"carry_test_login_app:true", "carry_test_login_mod:false", "carry_test_login_none:true", "carry_test_login_off:false"}) {
		t.Fatalf("logins during the cut %v", got)
	}
	// The core's role can still sign in, as the write does.
	appURL := carryRoleURL(t, db.URL, "carry_test_login_app", "carry-app-pw")
	if got, err := psqlLines(ctx, db.bin(), appURL, "SELECT 'carry-app'"); err != nil || strings.Join(got, "") != "carry-app" {
		t.Fatalf("the core's role can't sign in during the cut: %v %v", got, err)
	}
	if got := carryQuery(t, db, sessions); strings.Join(got, "") != "0" {
		t.Fatalf("module sessions after the cut %v", got)
	}
	// The ended session can't run anything more, and a new one can't sign in.
	_, _ = io.WriteString(stdin, "SELECT 'carry-after';\n")
	_ = stdin.Close()
	for lines.Scan() {
		if strings.TrimSpace(lines.Text()) == "carry-after" {
			t.Fatal("the module session ran a query after the cut")
		}
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("the module session ended cleanly after the cut")
	}
	if _, err := psqlLines(ctx, db.bin(), modURL, "SELECT 1"); err == nil {
		t.Fatal("the module signed in during the cut")
	}

	if err := db.RestoreLogins(ctx, roles); err != nil {
		t.Fatal(err)
	}
	if got := carryQuery(t, db, logins); !slices.Equal(got, []string{"carry_test_login_app:true", "carry_test_login_mod:true", "carry_test_login_none:true", "carry_test_login_off:false"}) {
		t.Fatalf("logins after the restore %v", got)
	}
	// Again, and with a role dropped since: nothing changes and nothing fails.
	if err := db.RestoreLogins(ctx, append(slices.Clone(roles), "carry_test_login_gone")); err != nil {
		t.Fatal(err)
	}
	if got, err := psqlLines(ctx, db.bin(), modURL, "SELECT 'carry-back'"); err != nil || strings.Join(got, "") != "carry-back" {
		t.Fatalf("the module can't sign in again: %v %v", got, err)
	}
}
