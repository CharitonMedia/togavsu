package core

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestPGPortableMigrationsUpgradeAfterDecisionModel(t *testing.T) {
	ctx := context.Background()
	plain, pool, migrations, dsn := smtpSecurityUpgradeDB(t)
	mainMigrations := slices.DeleteFunc(slices.Clone(migrations), func(m db.Migration) bool {
		switch m.Version {
		case 2441, 2450, 2451, 2461, 2470, 2471:
			return true
		default:
			return false
		}
	})
	var role string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	spec := db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: mainMigrations}
	if _, err := db.ApplySealed(ctx, plain, role, spec); err != nil {
		t.Fatal(err)
	}
	applied, err := MigrateSealedVersions(ctx, dsn, testkit.AdminURL(t))
	want := []int{2441, 2450, 2451, 2461, 2470, 2471}
	if err != nil || !slices.Equal(applied, want) {
		t.Fatalf("portable upgrade after main applied %v, want %v: %v", applied, want, err)
	}
}

func TestPGDecisionModelUpgradeKeepsExistingRoute(t *testing.T) {
	const key = "doctender.laya_url"
	const marker = "doctender._legacy_laya_default"
	const legacy = "http://laya:8000"
	const compatible = "http://laya-decision:9000"
	const replacement = "http://laya-replacement:8000"
	const version = 2460
	ctx := context.Background()
	for _, tc := range []struct {
		name, want string
		setup      bool
		oldReset   bool
		newEdit    bool
		oldWrite   bool
		saved      *string
	}{
		{name: "fresh install"},
		{name: "previous implicit default", setup: true, want: legacy},
		{name: "previous stored default", setup: true, saved: ptrDecisionURL(legacy), want: legacy},
		{name: "previously turned off", setup: true, saved: ptrDecisionURL("")},
		{name: "previous compatible service", setup: true, saved: ptrDecisionURL(compatible), want: compatible},
		{name: "old core resets after a failed replacement", setup: true, oldReset: true, saved: ptrDecisionURL(compatible), want: compatible},
		{name: "administrator edits after upgrade", setup: true, newEdit: true, want: legacy},
		{name: "uncommitted old-core write during upgrade", setup: true, oldWrite: true, want: compatible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain, pool, ms, dsn := smtpSecurityUpgradeDB(t)
			before := slices.DeleteFunc(slices.Clone(ms), func(m db.Migration) bool { return m.Version >= version })
			var role string
			if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ApplySealed(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
				t.Fatal(err)
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := pool.ExecContext(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup {
				if err := db.ApplyReference(ctx, pool, "postgres"); err != nil {
					t.Fatal(err)
				}
				exec("UPDATE settings SET value = 'synthetic' WHERE key IN ('firm.name', 'backups.passphrase')")
				if tc.saved == nil {
					exec("DELETE FROM settings WHERE key = $1", key)
				} else {
					exec("UPDATE settings SET value = $1 WHERE key = $2", *tc.saved, key)
				}
			}

			adminDSN := testkit.AdminURL(t)
			if tc.oldWrite {
				// The old core has inserted the override but has not audited it.
				// Do not release its unique-key reservation until migration
				// completes: touching that row would deadlock a real live save.
				tx, err := pool.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }()
				id, err := domain.NewID()
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now().UnixMicro()
				if _, err := tx.ExecContext(ctx, `INSERT INTO settings (id, created_at, updated_at, created_by, key, value)
VALUES ($1, $2, $2, $3, $4, $5)`, id, now, domain.SystemUserID, key, compatible); err != nil {
					t.Fatal(err)
				}
				migrateCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
				defer cancel()
				applied, err := MigrateSealedVersions(migrateCtx, dsn, adminDSN)
				if err != nil || !slices.Contains(applied, version) {
					t.Fatalf("migration competed with a pending old-core save: applied %v, err %v", applied, err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			} else {
				applied, err := MigrateSealedVersions(ctx, dsn, adminDSN)
				if err != nil || !slices.Contains(applied, version) {
					t.Fatalf("applied %v: %v", applied, err)
				}
			}
			if err := db.ApplyReference(ctx, pool, "postgres"); err != nil {
				t.Fatal(err)
			}
			store := db.SettingsStore{DB: pool, Dialect: "postgres"}
			reg, err := settings.New(store, core30NopAudit{})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := reg.Get(ctx, key); err != nil || got != tc.want {
				t.Fatalf("decision model address = %q, want %q: %v", got, tc.want, err)
			}
			if _, marked, err := store.Get(ctx, marker); err != nil || marked != tc.setup {
				t.Fatalf("legacy marker present = %t, configured install = %t: %v", marked, tc.setup, err)
			}
			if !tc.setup {
				return
			}
			if tc.saved == nil && !tc.oldWrite {
				if _, stored, err := store.Get(ctx, key); err != nil || stored {
					t.Fatalf("migration materialized an implicit address: present = %t: %v", stored, err)
				}
			}
			for _, q := range []string{
				"SELECT id, created_at FROM settings WHERE key = $1",
				"SELECT id, created_at FROM audit_log WHERE entity = 'setting' AND source = 'system' AND field = $1 AND new_value = 'true'",
			} {
				var raw string
				var micros int64
				if err := pool.QueryRowContext(ctx, q, marker).Scan(&raw, &micros); err != nil {
					t.Fatal(err)
				}
				id, err := domain.ParseID(raw)
				if err != nil {
					t.Fatalf("migration created a non-UUIDv7 record ID: %q", raw)
				}
				stamp, err := id.Time()
				if err != nil || !stamp.Equal(time.UnixMicro(micros).Truncate(time.Millisecond)) {
					t.Fatalf("record ID timestamp %v does not match created_at %d: %v", stamp, micros, err)
				}
			}

			admin := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
			wantStored, stored := tc.want, tc.saved != nil || tc.oldWrite
			if tc.oldReset {
				// An old-core Reset deletes its override. The failed replacement
				// already started, so the supervisor retains 2460 for the retry.
				exec("DELETE FROM settings WHERE key = $1", key)
				retry, err := MigrateSealedVersions(ctx, dsn, adminDSN)
				if err != nil || slices.Contains(retry, version) {
					t.Fatalf("retry reapplied migration %d: %v, %v", version, retry, err)
				}
				if got, err := reg.Get(ctx, key); err != nil || got != legacy {
					t.Fatalf("decision address after old-core reset and retry = %q: %v", got, err)
				}
				change, err := reg.Reset(ctx, key, admin)
				if err != nil || change.Old != legacy || change.New != "" {
					t.Fatalf("new-core opt-out does not audit legacy to off: %+v, %v", change, err)
				}
				wantStored, stored = "", true
			}
			if tc.newEdit {
				if _, err := reg.Set(ctx, key, replacement, admin); err != nil {
					t.Fatal(err)
				}
				wantStored, stored = replacement, true
			}
			if err := RevertSealed(ctx, dsn, adminDSN, []int{version}, nil); err != nil {
				t.Fatal(err)
			}
			if got, ok, err := store.Get(ctx, key); err != nil || ok != stored || (ok && got != wantStored) {
				t.Fatalf("rollback address = %q, present=%t; want %q, present=%t: %v", got, ok, wantStored, stored, err)
			}
			if _, marked, err := store.Get(ctx, marker); err != nil || marked {
				t.Fatalf("rollback kept the marker: %t, %v", marked, err)
			}
			var n int
			if err := pool.QueryRowContext(ctx, "SELECT count(*) FROM audit_log WHERE entity = 'setting' AND entity_id = $1 AND source = 'system'",
				audit.SettingEntityID(marker)).Scan(&n); err != nil || n != 1 {
				t.Fatalf("rollback migration audit rows = %d: %v", n, err)
			}
		})
	}
}

func ptrDecisionURL(s string) *string { return &s }
