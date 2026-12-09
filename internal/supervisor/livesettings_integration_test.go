//go:build integration

package supervisor

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestDatabaseSettingsReadsSettingsTable(t *testing.T) {
	url := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TOGAVSU_TEST_DATABASE_URL is required")
	}
	ctx := context.Background()
	apply := ApplyCommand(os.Getenv("TOGAVSU_PSQL"), url)
	seed := `
DROP SCHEMA IF EXISTS tz_settings_check CASCADE;
CREATE SCHEMA tz_settings_check;
CREATE TABLE tz_settings_check.settings (key text PRIMARY KEY, value text NOT NULL);
INSERT INTO tz_settings_check.settings VALUES
  ('firm.time_zone', 'America/Chicago'), ('backups.nightly_time', '00:30'),
  ('updates.paused', 'true'), ('firm.name', 'Not read');
`
	if err := apply(ctx, strings.NewReader(seed)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = apply(context.Background(), strings.NewReader("DROP SCHEMA IF EXISTS tz_settings_check CASCADE;"))
	})
	got, err := databaseSettings(os.Getenv("TOGAVSU_PSQL"), url, "tz_settings_check.settings")(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"firm.time_zone": "America/Chicago", "backups.nightly_time": "00:30", "updates.paused": "true"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %q, want %q", k, got[k], v)
		}
	}
	if _, err := databaseSettings("", url, "tz_settings_check.missing")(ctx); err == nil {
		t.Fatal("a missing table read as empty settings")
	}
}

func TestDatabaseSeederSavesInstallValuesOnce(t *testing.T) {
	url := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TOGAVSU_TEST_DATABASE_URL is required")
	}
	ctx := context.Background()
	psql := os.Getenv("TOGAVSU_PSQL")
	apply := ApplyCommand(psql, url)
	seed := `
DROP SCHEMA IF EXISTS tz_seed_check CASCADE;
CREATE SCHEMA tz_seed_check;
CREATE TABLE tz_seed_check.settings (id text PRIMARY KEY, created_at bigint NOT NULL, updated_at bigint NOT NULL,
  created_by text NOT NULL, key text NOT NULL, value text NOT NULL);
CREATE TABLE tz_seed_check.audit_log (id text PRIMARY KEY, created_at bigint NOT NULL, updated_at bigint NOT NULL,
  created_by text NOT NULL, actor_id text NOT NULL, role text NOT NULL, source text NOT NULL, entity text NOT NULL,
  entity_id text NOT NULL, field text NOT NULL, old_value text NOT NULL, new_value text NOT NULL, reason text NOT NULL);
INSERT INTO tz_seed_check.settings VALUES
  ('saved', 0, 5, 'admin', 'backups.nightly_time', '00:30'),
  ('ref-paused', 7, 7, '` + string(domain.SystemUserID) + `', 'updates.paused', 'false'),
  ('ref-window', 7, 9, '` + string(domain.SystemUserID) + `', 'updates.window_start', '02:00');
`
	if err := apply(ctx, strings.NewReader(seed)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = apply(context.Background(), strings.NewReader("DROP SCHEMA IF EXISTS tz_seed_check CASCADE;"))
	})
	read := databaseSettings(psql, url, "tz_seed_check.settings")
	save := databaseSeeder(psql, url, "tz_seed_check.settings")
	// updates.paused has the untouched row the core writes at install, so the install
	// value replaces it. updates.window_start's row was saved since, so it stays.
	values := map[string]string{"updates.paused": "true", "backups.nightly_time": "05:00", "firm.time_zone": "America/Chicago", "updates.window_start": "03:00"}
	if err := save(ctx, values); err != nil {
		t.Fatal(err)
	}
	got, err := read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"updates.paused": "true", "backups.nightly_time": "00:30", "firm.time_zone": "America/Chicago", "updates.window_start": "02:00", keyInstallSaved: "true"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %q, want %q (all %v)", k, got[k], v, got)
		}
	}
	// Each saved value has an audit row with the system user as actor.
	audit, err := psqlLines(ctx, seedPsql(psql), url, "SELECT entity_id || '|' || old_value || '|' || new_value || '|' || actor_id || '|' || source FROM tz_seed_check.audit_log ORDER BY entity_id")
	if err != nil {
		t.Fatal(err)
	}
	sys := string(domain.SystemUserID)
	wantAudit := []string{"firm.time_zone||America/Chicago|" + sys + "|system", "updates.paused|false|true|" + sys + "|system"}
	if strings.Join(audit, ";") != strings.Join(wantAudit, ";") {
		t.Fatalf("audit rows = %v, want %v", audit, wantAudit)
	}
	// The admin turns pause off, which deletes the row. A second save adds nothing.
	if err := apply(ctx, strings.NewReader("DELETE FROM tz_seed_check.settings WHERE key = 'updates.paused';")); err != nil {
		t.Fatal(err)
	}
	if err := save(ctx, values); err != nil {
		t.Fatal(err)
	}
	if got, err = read(ctx); err != nil || got["updates.paused"] != "" {
		t.Fatalf("second save: %v %v", got, err)
	}
	// An empty table, before the core's reference seed, gets nothing, not even the mark.
	if err := apply(ctx, strings.NewReader("DELETE FROM tz_seed_check.settings;")); err != nil {
		t.Fatal(err)
	}
	if err := save(ctx, values); err != nil {
		t.Fatal(err)
	}
	if got, err = read(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty table: %v %v", got, err)
	}
}

func seedPsql(bin string) string {
	if bin == "" {
		return "psql"
	}
	return bin
}
