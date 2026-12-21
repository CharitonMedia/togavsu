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

func TestPGDecisionModelUpgradeKeepsExistingRoute(t *testing.T) {
	const key = "doctender.laya_url"
	const legacy = "http://laya:8000"
	const version = 2450
	ctx := context.Background()
	for _, tc := range []struct {
		name, want  string
		setup, kept bool
		editAfter   bool
		saved       *string
	}{
		{name: "fresh install"},
		{name: "previous implicit default", setup: true, kept: true, want: legacy},
		{name: "administrator edits after upgrade", setup: true, kept: true, editAfter: true, want: legacy},
		{name: "previous stored default", setup: true, saved: ptrDecisionURL(legacy), want: legacy},
		{name: "previously turned off", setup: true, saved: ptrDecisionURL("")},
		{name: "previous compatible service", setup: true, saved: ptrDecisionURL("http://laya-decision:9000"), want: "http://laya-decision:9000"},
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
				// Model the already-written setup settings without creating a real secret.
				exec(`UPDATE settings SET value = 'synthetic' WHERE key IN ('firm.name', 'backups.passphrase')`)
				if tc.saved == nil {
					exec(`DELETE FROM settings WHERE key = 'doctender.laya_url'`)
				} else {
					exec(`UPDATE settings SET value = $1 WHERE key = 'doctender.laya_url'`, *tc.saved)
				}
			}
			applied, err := MigrateSealedVersions(ctx, dsn, testkit.AdminURL(t))
			if err != nil || !slices.Contains(applied, version) {
				t.Fatalf("applied %v: %v", applied, err)
			}
			if err := db.ApplyReference(ctx, pool, "postgres"); err != nil {
				t.Fatal(err)
			}
			reg, err := settings.New(db.SettingsStore{DB: pool, Dialect: "postgres"}, core30NopAudit{})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := reg.Get(ctx, key); err != nil || got != tc.want {
				t.Fatalf("decision model address = %q, want %q: %v", got, tc.want, err)
			}
			var n int
			if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM audit_log
WHERE entity = 'setting' AND entity_id = $1 AND source = 'system' AND old_value = $2 AND new_value = $2`,
				audit.SettingEntityID(key), legacy).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if (n == 1) != tc.kept || n > 1 {
				t.Fatalf("upgrade audit rows = %d, kept = %t", n, tc.kept)
			}
			if tc.kept {
				for _, q := range []string{
					"SELECT id, created_at FROM settings WHERE key = $1",
					"SELECT id, created_at FROM audit_log WHERE entity = 'setting' AND source = 'system' AND field = $1 AND old_value = new_value",
				} {
					var raw string
					var micros int64
					if err := pool.QueryRowContext(ctx, q, key).Scan(&raw, &micros); err != nil {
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
				const replacement = "http://laya-replacement:8000"
				if tc.editAfter {
					exec("UPDATE settings SET value = $1, updated_at = updated_at + 1 WHERE key = $2", replacement, key)
				}
				if err := RevertSealed(ctx, dsn, testkit.AdminURL(t), []int{version}, nil); err != nil {
					t.Fatal(err)
				}
				var retained string
				if err := pool.QueryRowContext(ctx, "SELECT coalesce(max(value), '') FROM settings WHERE key = $1", key).Scan(&retained); err != nil {
					t.Fatal(err)
				}
				if tc.editAfter && retained != replacement || !tc.editAfter && retained != "" {
					t.Fatalf("after rollback, retained address = %q, edited = %t", retained, tc.editAfter)
				}
				if err := pool.QueryRowContext(ctx, "SELECT count(*) FROM audit_log WHERE entity = 'setting' AND entity_id = $1 AND source = 'system'",
					audit.SettingEntityID(key)).Scan(&n); err != nil || n != 1 {
					t.Fatalf("after rollback, migration audit rows = %d: %v", n, err)
				}
			}
		})
	}
}

func ptrDecisionURL(s string) *string { return &s }
