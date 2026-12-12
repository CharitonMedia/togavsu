package core

import (
	"context"
	"database/sql"
	"errors"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"slices"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/smtpsend"
)

// smtpSecurityMigration is the migration that keeps STARTTLS on port 465 for upgrades.
const smtpSecurityMigration = 2350

// smtpSecurityUpgradeDB installs the complete pre-change release, before
// smtpSecurityMigration. It returns a plain pool for migrations, a pool on the core
// schema, and the full migration list to finish the upgrade with.
func smtpSecurityUpgradeDB(t *testing.T) (plain, pool *sql.DB, ms []db.Migration, dsn string) {
	t.Helper()
	adminDSN := testDSN(t)
	dsn = testkit.AppRole(t, adminDSN)
	var err error
	plain, err = db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	ms, err = migrations()
	if err != nil {
		t.Fatal(err)
	}
	var before []db.Migration
	for _, m := range ms {
		if m.Version < smtpSecurityMigration {
			before = append(before, m)
		}
	}
	if len(before) == len(ms) {
		t.Fatalf("no migration %d to upgrade to", smtpSecurityMigration)
	}
	ctx := context.Background()
	if !slices.ContainsFunc(before, func(m db.Migration) bool { return m.Version == 2320 }) {
		t.Fatal("baseline must include current main through migration 2320")
	}
	pool, err = db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var app string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&app); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplySealed(ctx, plain, app, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatal(err)
	}
	return plain, pool, ms, dsn
}

// TestPGMigration2350KeepsSTARTTLSOn465: before mail.smtp_security, every send used
// STARTTLS, on port 465 too. An install upgraded with port 465 saved keeps STARTTLS
// instead of switching to implicit TLS under auto. Other ports, an install with no
// port, a value already saved and a fresh install keep what they had.
func TestPGMigration2350KeepsSTARTTLSOn465(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		port     string
		saved    string // a mail.smtp_security row present before the upgrade
		want     string // the saved row after the upgrade; "" is no row
		implicit bool   // what the send does after the upgrade
	}{
		{name: "port 465", port: "465", want: domain.MailSecuritySTARTTLS},
		{name: "port 465 with a leading zero", port: "0465", want: domain.MailSecuritySTARTTLS},
		{name: "port 587", port: "587"},
		{name: "port 25", port: "25"},
		{name: "no port", port: ""},
		{name: "port 4650", port: "4650"},
		{name: "port 465 with a saved value", port: "465", saved: domain.MailSecurityImplicitTLS, want: domain.MailSecurityImplicitTLS, implicit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, pool, ms, dsn := smtpSecurityUpgradeDB(t)
			// The install was seeded before the setting existed, so it has no row for it.
			if err := db.ApplyReference(ctx, pool, "postgres"); err != nil {
				t.Fatal(err)
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := pool.ExecContext(ctx, q, args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			exec(`DELETE FROM settings WHERE key = 'mail.smtp_security'`)
			exec(`UPDATE settings SET value = $1, updated_at = updated_at + 1 WHERE key = 'mail.smtp_port'`, tc.port)
			if tc.saved != "" {
				exec(`INSERT INTO settings (id, created_at, updated_at, created_by, key, value) VALUES ('saved', 1, 2, 'admin', 'mail.smtp_security', $1)`, tc.saved)
			}
			applied, err := MigrateSealedVersions(ctx, dsn, testkit.AdminURL(t))
			if err != nil {
				t.Fatal(err)
			}
			var want []int
			for _, m := range ms {
				if m.Version >= smtpSecurityMigration {
					want = append(want, m.Version)
				}
			}
			slices.Sort(want)
			if !slices.Equal(applied, want) {
				t.Fatalf("upgrade applied %v, expected %v", applied, want)
			}
			var got string
			err = pool.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'mail.smtp_security'`).Scan(&got)
			if errors.Is(err, sql.ErrNoRows) {
				got = ""
			} else if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("mail.smtp_security after the upgrade = %q, want %q", got, tc.want)
			}
			var audited int
			if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE entity = 'setting' AND entity_id = 'mail.smtp_security' AND source = 'system' AND new_value = 'starttls'`).Scan(&audited); err != nil {
				t.Fatal(err)
			}
			if wantAudit := tc.want == domain.MailSecuritySTARTTLS; (audited == 1) != wantAudit || audited > 1 {
				t.Fatalf("audit rows for migration %d = %d", smtpSecurityMigration, audited)
			}
			// The send reads the setting through the registry, as system mail does.
			reg, err := settings.New(db.SettingsStore{DB: pool, Dialect: "postgres"}, core30NopAudit{})
			if err != nil {
				t.Fatal(err)
			}
			security, err := reg.Get(ctx, "mail.smtp_security")
			if err != nil {
				t.Fatal(err)
			}
			implicit, err := smtpsend.ImplicitTLS(security, tc.port)
			if err != nil {
				t.Fatal(err)
			}
			if implicit != tc.implicit {
				t.Fatalf("implicit TLS after the upgrade = %v with %q on port %q, want %v", implicit, security, tc.port, tc.implicit)
			}
		})
	}

	// A fresh install runs every migration on an empty settings table, then the
	// reference seed saves auto. Migration 2350 adds nothing there.
	t.Run("fresh install", func(t *testing.T) {
		_, pool, _, dsn := smtpSecurityUpgradeDB(t)
		if _, err := MigrateSealedVersions(ctx, dsn, testkit.AdminURL(t)); err != nil {
			t.Fatal(err)
		}
		if err := db.ApplyReference(ctx, pool, "postgres"); err != nil {
			t.Fatal(err)
		}
		var got string
		var n int
		if err := pool.QueryRowContext(ctx, `SELECT MIN(value), COUNT(*) FROM settings WHERE key = 'mail.smtp_security'`).Scan(&got, &n); err != nil {
			t.Fatal(err)
		}
		if n != 1 || got != domain.MailSecurityAuto {
			t.Fatalf("fresh install mail.smtp_security rows = %d, value %q, want one auto", n, got)
		}
	})
}

// An existing installation already has migration 2350 before autopay ships.
func TestPGAutopayUpgradeExistingSchema(t *testing.T) {
	ctx := context.Background()
	plain, pool, ms, dsn := smtpSecurityUpgradeDB(t)
	var app string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&app); err != nil {
		t.Fatal(err)
	}
	var before []db.Migration
	var want []int
	for _, m := range ms {
		if m.Version < 2360 {
			before = append(before, m)
		} else {
			want = append(want, m.Version)
		}
	}
	if _, err := db.ApplySealed(ctx, plain, app, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatal(err)
	}
	if err := db.ApplyReference(ctx, pool, "postgres"); err != nil {
		t.Fatal(err)
	}
	got, err := MigrateSealedVersions(ctx, dsn, testkit.AdminURL(t))
	slices.Sort(want)
	if err != nil || len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("autopay upgrade applied %v, expected %v: %v", got, want, err)
	}
	got, err = MigrateSealedVersions(ctx, dsn, testkit.AdminURL(t))
	if err != nil || len(got) != 0 {
		t.Fatalf("second upgrade applied %v: %v", got, err)
	}
}
