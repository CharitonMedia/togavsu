//go:build integration

package supervisor

import (
	"context"
	"os"
	"strings"
	"testing"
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
