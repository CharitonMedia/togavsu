package doctender

import (
	"context"
	"strings"
	"testing"
)

// TestSettingsSetAsideOnUpgrade: migrations 2001 and 2002 set aside the values a firm saved
// for the settings whose meaning changed, and their Down steps put the values back.
func TestSettingsSetAsideOnUpgrade(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	steps := func(name string) (up, down string) {
		b, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.SplitN(string(b), "-- +goose Down", 2)
		return strings.TrimPrefix(parts[0], "-- +goose Up"), parts[1]
	}
	run := func(q string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	saved := map[string]string{
		"doctender.review_confidence": "0.85",
		"doctender.max_attempts":      "6",
		"doctender.retry_schedule":    `["0s","1m0s","5m0s","30m0s","2h0m0s","36h0m0s"]`,
	}
	run(`DELETE FROM settings WHERE key LIKE 'doctender.%'`)
	for k, v := range saved {
		if _, err := pool.ExecContext(ctx, `INSERT INTO settings (id, created_at, updated_at, created_by, key, value) VALUES ($1, 0, 0, 'test', $1, $2)`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	value := func(k string) (string, bool) {
		var v string
		err := pool.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = $1`, k).Scan(&v)
		return v, err == nil
	}
	up1, down1 := steps("2001_reset_review_confidence.sql")
	up2, down2 := steps("2002_reset_retry_settings.sql")
	run(up1)
	run(up2)
	for k, v := range saved {
		if _, ok := value(k); ok {
			t.Fatalf("%s is still read after the upgrade", k)
		}
		aside := k + ".before_2001"
		if k != "doctender.review_confidence" {
			aside = k + ".before_2002"
		}
		if got, ok := value(aside); !ok || got != v {
			t.Fatalf("%s = %q, %v; want %q", aside, got, ok, v)
		}
	}
	// An admin sets a new value; going back down keeps the firm's original one.
	run(`INSERT INTO settings (id, created_at, updated_at, created_by, key, value) VALUES ('new', 0, 0, 'test', 'doctender.max_attempts', '4')`)
	run(down2)
	run(down1)
	for k, v := range saved {
		if got, ok := value(k); !ok || got != v {
			t.Fatalf("after Down %s = %q, %v; want %q", k, got, ok, v)
		}
	}
	var n int
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key LIKE 'doctender.%'`).Scan(&n); err != nil || n != len(saved) {
		t.Fatalf("settings rows after Down: %d, %v", n, err)
	}
}
