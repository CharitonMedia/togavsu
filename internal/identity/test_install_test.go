package identity

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

func testInstallInput() TestInstallInput {
	return TestInstallInput{FirmName: "Fictional Quill Firm", TimeZone: "America/Chicago", AdminName: "Fictional Admin", AdminEmail: "admin@example.test"}
}

func TestSetupTestInstall(t *testing.T) {
	ctx := context.Background()
	b := newDefaultBox(t)
	in := testInstallInput()
	if err := b.svc.SetupTestInstall(ctx, in); err != nil {
		t.Fatal(err)
	}
	user, err := b.svc.userByEmail(ctx, in.AdminEmail)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := b.mem.Passwords().GetByUser(ctx, user.ID)
	if err != nil || cred.Argon2Hash != "" {
		t.Fatal("usable credential", cred, err)
	}
	for _, value := range []string{"", "anything", in.AdminEmail, "password"} {
		if VerifyPassword(value, cred.Argon2Hash) {
			t.Fatal("typed password matched")
		}
	}
	if _, err := b.mem.TOTP().GetByUser(ctx, user.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatal("TOTP enrollment started", err)
	}
	sessions, err := b.mem.Sessions().List(ctx, repository.Filter{UserID: user.ID})
	if err != nil || len(sessions.Items) != 0 {
		t.Fatal("setup issued a challenge or session", sessions, err)
	}
	for k, want := range map[string]string{"firm.name": in.FirmName, "firm.time_zone": in.TimeZone, "security.password_optional": "true", "install.test_install": "true"} {
		if got, err := b.reg.Get(ctx, k); err != nil || got != want {
			t.Fatal(k, got, err)
		}
	}
	pass, err := b.reg.Get(ctx, "backups.passphrase")
	if err != nil || len(pass) != 48 {
		t.Fatal("generated backup key absent", err)
	}
	ready, err := b.svc.Ready(ctx)
	if !ready || err != nil {
		t.Fatal(ready, err)
	}
	login, err := b.svc.LoginFrom(ctx, in.AdminEmail, "", netip.MustParseAddr("127.0.0.1"))
	if err != nil || login.SessionToken == "" {
		t.Fatal(login, err)
	}
	for _, typed := range []string{"", "anything"} {
		r, err := b.svc.LoginFrom(ctx, in.AdminEmail, typed, netip.MustParseAddr("127.0.0.1"))
		if err != nil || r.SessionToken == "" {
			t.Fatal(r, err)
		}
	}
	admin := domain.Principal{UserID: user.ID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	if _, err := b.reg.Set(ctx, "security.password_optional", "false", admin); err != nil {
		t.Fatal(err)
	}
	for _, typed := range []string{"", "anything", pass} {
		if _, err := b.svc.LoginFrom(ctx, in.AdminEmail, typed, netip.MustParseAddr("127.0.0.1")); err == nil {
			t.Fatal("password sign-in succeeded", typed)
		}
	}
	if err := b.svc.SetupTestInstall(ctx, in); codeOf(err) != "already_set_up" {
		t.Fatal(err)
	}
	rows, err := b.log.List(ctx, repository.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows.Items {
		if r.Entity == "install" && r.Field == "test_install" && r.NewValue == "true" && r.ActorID == user.ID && strings.Contains(r.Reason, in.FirmName) {
			found = true
		}
	}
	if !found {
		t.Fatal("missing attributed test install audit")
	}
}

func TestSetupTestInstallRefusesFinishedNormalSetup(t *testing.T) {
	b := newDefaultBox(t)
	ctx := context.Background()
	if _, err := b.svc.Setup(ctx, SetupInput{FirmName: "Real", TimeZone: "UTC", AdminName: "Admin", AdminEmail: "real@example.test", Password: "synthetic-password", BackupPassphrase: "synthetic-backup"}); err != nil {
		t.Fatal(err)
	}
	if err := b.svc.SetupTestInstall(ctx, testInstallInput()); codeOf(err) != "already_set_up" {
		t.Fatal(err)
	}
	for _, key := range []string{"security.password_optional", "install.test_install"} {
		got, err := b.reg.Get(ctx, key)
		if got != "false" || err != nil {
			t.Fatal(key, got, err)
		}
	}
}

func TestTestInstallValidation(t *testing.T) {
	for _, field := range []string{"firm", "zone", "name", "email", "bad-zone"} {
		in := testInstallInput()
		switch field {
		case "firm":
			in.FirmName = " "
		case "zone":
			in.TimeZone = ""
		case "name":
			in.AdminName = ""
		case "email":
			in.AdminEmail = ""
		case "bad-zone":
			in.TimeZone = "Mars/Olympus"
		}
		if err := newDefaultBox(t).svc.SetupTestInstall(context.Background(), in); err == nil {
			t.Fatal(field)
		}
	}
}

func TestCreateTestUserRefusesRealInstall(t *testing.T) {
	b := newDefaultBox(t)
	if _, err := b.svc.CreateTestUser(context.Background(), Caller{}, NewUser{}); err == nil {
		t.Fatal("created test user on real install")
	}
}

func TestPGSetupTestInstallAuditFailureRollsBackSettingsAndAdmin(t *testing.T) {
	ctx := context.Background()
	pool := openCoreDB(t)
	if err := audit.InstallPrivileges(ctx, pool); err != nil {
		t.Fatal(err)
	}
	failing := failingAppend{Postgres: audit.NewPostgres(pool), fail: func(row domain.AuditEntry) bool { return row.Entity == "install" }}
	svc := pgSetupService(t, pool, failing)
	if err := svc.SetupTestInstall(ctx, testInstallInput()); err == nil {
		t.Fatal("expected final audit failure")
	}
	for _, table := range []string{"users", "password_credentials", "settings", "audit_log"} {
		if n := countRows(t, pool, `SELECT count(*) FROM `+table); n != 0 {
			t.Fatal(table, n)
		}
	}
	if err := pgSetupService(t, pool, audit.NewPostgres(pool)).SetupTestInstall(ctx, testInstallInput()); err != nil {
		t.Fatal("retry after rollback", err)
	}
}
